package channel

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/richardcase/satchel/internal/discover"
	"github.com/richardcase/satchel/internal/gitx"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/source"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/store"
	"github.com/richardcase/satchel/internal/target"
)

// Git installs skills from a git repository: a bare mirror in the store, an
// immutable revision directory per sha, and a symlink per agent.
type Git struct {
	linked

	store *store.Store
	git   gitx.Git
}

// NewGit returns the git channel backed by st and g.
func NewGit(st *store.Store, g gitx.Git) *Git { return &Git{store: st, git: g} }

// Ownership reports that the store holds the files and the links undo them.
func (c *Git) Ownership() Ownership { return StoreOwned }

// selection is what a request asked for before any agent is considered: a
// whole group, or with only set, the one copy --skill named by its path. The
// narrowing below works on selections rather than Candidates because --skill
// matches a skill's position in the repository as well as its name, and that
// position is relative to the walk root rather than to the revision.
type selection struct {
	g    group
	only *discover.Skill
}

// Prepare resolves the ref, extracts the revision, and narrows the skills it
// found to the ones the request asked for.
func (c *Git) Prepare(ctx context.Context, req Request) ([]Candidate, []string, error) {
	src := req.Source

	progressf(req.Progress, "fetching %s...\n", src.Redacted())
	sha, err := c.git.Resolve(ctx, src.RepoURL, req.Ref)
	if err != nil {
		return nil, nil, err
	}

	// Populating the content-addressed cache is idempotent and not a
	// user-visible mutation, so it runs even for --dry-run. It is what lets
	// the plan name the skills exactly rather than guess.
	revRoot, err := c.store.Ensure(ctx, c.git, src.Slug(), src.RepoURL, sha)
	if err != nil {
		return nil, nil, err
	}
	revPath, err := store.Join(revRoot, src.Subpath)
	if err != nil {
		return nil, nil, fmt.Errorf("refusing to install: %w", err)
	}

	found, err := discover.Walk(revPath)
	if err != nil {
		return nil, nil, err
	}
	if len(found) == 0 {
		return nil, nil, fmt.Errorf("%s: %w", revPath, discover.ErrNoSkill)
	}
	found = discover.Decorate(revPath, found)

	available, err := groupSkills(found, src.DefaultName())
	if err != nil {
		return nil, nil, err
	}

	chosen, err := narrow(available, req)
	if err != nil {
		var amb *Ambiguous
		if errors.As(err, &amb) {
			// Redacted for the same reason the fetching line is: the header is
			// shown on the terminal and in CI logs, and RepoURL can carry a token.
			amb.Header = fmt.Sprintf("skills in %s @ %s:", src.Redacted(), shortSha(sha))
			amb.Meta = discover.PluginMeta(revPath)
			amb.Available = brief(available)
			amb.Resolved = sha
		}
		return nil, nil, err
	}

	cands, err := toCandidates(chosen, revRoot, src.Subpath, sha, true)
	return cands, append(copyNotes(chosen, req.Targets), agentWarnings(chosen, req.Targets)...), err
}

// narrow reduces the discovered skills to the ones the request asked for, and
// chooses each target's copy of them. Install never guesses which skill was
// meant, so a request it cannot narrow comes back as *Ambiguous with everything
// the caller needs to list. A name it can narrow to but whose copies leave an
// agent without one is a plain error: listing the skills would not help.
func narrow(available []group, req Request) ([]pick, error) {
	var sels []selection
	switch {
	case req.All:
		for _, g := range available {
			sels = append(sels, selection{g: g})
		}

	case len(req.Skills) > 0:
		chosen, err := pickSkills(available, req.Skills)
		if err != nil {
			return nil, &Ambiguous{Reason: err.Error()}
		}
		sels = chosen

	case len(available) == 1:
		sels = []selection{{g: available[0]}}

	default:
		return nil, &Ambiguous{
			Reason: fmt.Sprintf("this repository holds %d skills: pass --skill <name> (repeatable) or --all", len(available)),
		}
	}

	picks := make([]pick, 0, len(sels))
	for _, s := range sels {
		if s.only != nil {
			picks = append(picks, only(s.g.name, *s.only, req.Targets))
			continue
		}
		p, err := s.g.assign(req.Targets)
		if err != nil {
			return nil, err
		}
		picks = append(picks, p)
	}
	return picks, nil
}

// agentWarnings reports which of targets a chosen skill did not declare
// itself compatible with. A skill with no Agents in its frontmatter is
// unrestricted, so it warns about nothing: this is advisory only, and every
// SKILL.md written before the field existed must keep installing silently.
func agentWarnings(picks []pick, targets []target.Target) []string {
	var warnings []string
	for _, p := range picks {
		for _, t := range targets {
			s := p.skillFor(t)
			if len(s.Agents) == 0 || slices.Contains(s.Agents, t.Name) {
				continue
			}
			warnings = append(warnings, fmt.Sprintf(
				"warning: %s declares agents: %s, which does not include %s",
				p.name, strings.Join(s.Agents, ", "), t.Name))
		}
	}
	return warnings
}

// brief renders selections for a listing, which needs no revision path and no
// hash: the point of the listing is to name what could have been asked for.
// Subpath is included even though nothing installs from it, because it is
// also where a skill sits within the repository, which the picker groups by.
// Sorted by name so the list a user picks from doesn't depend on filesystem
// walk order.
//
// A group is one row, shown at its default copy: the copies share a name, and
// a name is what the listing offers to install.
func brief(groups []group) []Candidate {
	out := make([]Candidate, 0, len(groups))
	for _, g := range groups {
		s := g.representative()
		out = append(out, Candidate{Name: g.name, Desc: s.Description, Subpath: s.Rel, Plugin: s.Plugin})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Install links each candidate into each target and records a receipt. The
// whole install is one plan, so a failure part-way leaves nothing behind.
func (c *Git) Install(req Request, chosen []Candidate) (plan.Plan, []state.Receipt, []string, error) {
	var p plan.Plan
	receipts := make([]state.Receipt, 0, len(chosen))
	now := time.Now().UTC()

	for _, s := range chosen {
		receipt := state.Receipt{
			Name:        s.Name,
			Channel:     string(source.ChannelGit),
			Source:      req.Source.RepoURL,
			Slug:        req.Source.Slug(),
			Subpath:     s.Subpath,
			Resolved:    s.Version,
			Pinned:      req.Pin,
			RevPath:     s.Path,
			ContentHash: s.Hash,
			InstalledAt: now,
			UpdatedAt:   now,
		}
		if !req.Pin {
			receipt.Ref = req.Ref
		}

		if err := planLinks(&p, &receipt, req.Targets, s); err != nil {
			return p, nil, nil, err
		}
		p.Add(plan.Record{Receipt: receipt})
		receipts = append(receipts, receipt)
	}
	return p, receipts, nil, nil
}

// resolution is one ls-remote answer, cached so that N skills installed from
// one repository cost one round trip rather than N.
type resolution struct {
	sha string
	err error
}

// Update re-points each receipt at the head of the ref it tracks.
//
// Only a request that cannot be interpreted at all comes back as an error.
// Everything else is a per-receipt verdict, so one unreachable remote or one
// dirty skill never hides the rest.
//
// Update extracts the revisions it plans to link. That is a side effect, but
// not a user-visible one: the store is content-addressed and populating it is
// idempotent, and it is what lets a --dry-run name the exact revision path
// rather than a sha it has not yet fetched.
func (c *Git) Update(ctx context.Context, rs []*state.Receipt, o UpdateOptions) ([]Verdict, plan.Plan, error) {
	seen := map[string]resolution{}
	verdicts := make([]Verdict, 0, len(rs))

	var p plan.Plan
	now := time.Now().UTC()

	for _, r := range rs {
		// An empty ref means the repository's default branch. Install records
		// no ref for a pinned skill, so that is also what a pin resolves
		// against when one is named explicitly.
		ref := r.Ref
		if ref == "" {
			ref = "HEAD"
		}

		v := Verdict{Name: r.Name, Channel: r.Channel, Ref: ref, Current: r.Resolved, Pinned: r.Pinned}

		if r.Pinned && !o.Named {
			v.Status = StatusPinned
			verdicts = append(verdicts, v)
			continue
		}

		// Written before the resolve, cached or not: the line's job is to name
		// what the user is waiting on, and a repository resolved once for
		// several skills still has each of them checked against it.
		progressf(o.Progress, "checking %s...\n", r.Name)

		key := r.Source + "\x00" + ref
		got, ok := seen[key]
		if !ok {
			got.sha, got.err = c.git.Resolve(ctx, r.Source, ref)
			seen[key] = got
		}
		if got.err != nil {
			verdicts = append(verdicts, fail(v, got.err))
			continue
		}

		v.Latest = got.sha
		if got.sha == r.Resolved {
			v.Status = StatusCurrent
			verdicts = append(verdicts, v)
			continue
		}

		dirty, note, err := inspect(r)
		if err != nil {
			verdicts = append(verdicts, fail(v, err))
			continue
		}
		if dirty && !o.Force {
			v.Status = StatusDirty
			verdicts = append(verdicts, v)
			continue
		}
		v.Note = note

		ops, receipt, moved, err := c.relink(ctx, r, got.sha, o.Targets, now)
		if err != nil {
			verdicts = append(verdicts, fail(v, err))
			continue
		}
		v.Note = joinNotes(v.Note, moved)

		p.Add(ops...)
		p.Add(plan.Record{Receipt: receipt})
		v.Status = StatusUpdated
		verdicts = append(verdicts, v)
	}

	return verdicts, p, nil
}

// Settle has nothing to complete: a sha is known before the plan is built, and
// so is every path derived from it.
func (c *Git) Settle(context.Context, []state.Receipt) ([]state.Receipt, error) {
	return nil, nil
}

// inspect reports whether the linked subtree has been edited since it was
// installed. A revision directory carries no .git, so the hash recorded at
// install time is the only way to notice.
//
// Two cases are deliberately not dirty. A receipt with no recorded hash
// predates the field or was written by hand, and refusing to update it would
// leave it stuck for good. A revision directory that has gone missing takes
// the symlink with it, so there are no edits to lose and the update repairs a
// link that is already dangling.
//
// A receipt holding several copies is dirty when any of them was edited.
func inspect(r *state.Receipt) (dirty bool, note string, err error) {
	var missing []string
	for _, c := range r.Copies() {
		if c.ContentHash == "" {
			continue
		}
		hash, err := store.HashDir(c.RevPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, fmt.Sprintf("%s was missing from the store", c.RevPath))
				continue
			}
			return false, "", err
		}
		if hash != c.ContentHash {
			dirty = true
		}
	}
	return dirty, strings.Join(missing, "; "), nil
}

// joinNotes joins the notes that are not empty.
func joinNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, "; ")
}

// relink extracts sha and builds the ops that move one receipt onto it.
func (c *Git) relink(ctx context.Context, r *state.Receipt, sha string, targets []target.Target, now time.Time) ([]plan.Op, state.Receipt, string, error) {
	slug, err := slugFor(r)
	if err != nil {
		return nil, state.Receipt{}, "", err
	}
	revRoot, err := c.store.Ensure(ctx, c.git, slug, r.Source, sha)
	if err != nil {
		return nil, state.Receipt{}, "", err
	}
	return rebind(revRoot, r, targets, sha, shortSha(sha), now)
}

// Rollback swaps the receipt back onto the revision Previous* recorded — the
// same relink Update would have done to reach it, run in reverse. It is a
// toggle: the receipt's current triple becomes the new Previous*, so a
// second Rollback undoes the first.
//
// A skill edited through its symlink is refused unless force, the same check
// Update makes and for the same reason: the edits would be discarded, and the
// edited tree would become PreviousRevPath, which the next gc reclaims.
func (c *Git) Rollback(ctx context.Context, r state.Receipt, o RollbackOptions) (plan.Plan, Verdict, error) {
	v := Verdict{Name: r.Name, Channel: r.Channel, Current: r.Resolved}

	if r.PreviousResolved == "" {
		return plan.Plan{}, v, ErrNothingToRollBackTo
	}

	dirty, note, err := inspect(&r)
	if err != nil {
		return plan.Plan{}, v, err
	}
	if dirty && !o.Force {
		v.Status = StatusDirty
		return plan.Plan{}, v, ErrEditedSinceInstall
	}
	v.Note = note

	ops, receipt, moved, err := c.relink(ctx, &r, r.PreviousResolved, o.Targets, time.Now().UTC())
	if err != nil {
		return plan.Plan{}, v, err
	}
	v.Note = joinNotes(v.Note, moved)

	var p plan.Plan
	p.Add(ops...)
	p.Add(plan.Record{Receipt: receipt})

	v.Latest = r.PreviousResolved
	v.Status = StatusUpdated
	return p, v, nil
}

// slugFor is where in the store this receipt's revisions live. Receipts written
// before the slug was recorded fall back to deriving it from the source, which
// is what install did to produce it in the first place.
func slugFor(r *state.Receipt) (string, error) {
	if r.Slug != "" {
		return r.Slug, nil
	}
	src, err := source.Parse(r.Source)
	if err != nil {
		return "", fmt.Errorf("this receipt records no store location and %q cannot be parsed: %w", r.Source, err)
	}
	return src.Slug(), nil
}

// pickSkills selects the skills the user named, in the order they named them.
// A name matches a group first, then a path within the repository matches one
// copy, so a skill whose frontmatter is missing or shared can still be asked
// for precisely. Asking for the same skill twice installs it once; asking for
// one name two different ways is refused, since it can be linked only once.
func pickSkills(all []group, wanted []string) ([]selection, error) {
	out := make([]selection, 0, len(wanted))
	chosen := make(map[string]int, len(wanted))

	for _, want := range wanted {
		s, ok := matchSkill(all, want)
		if !ok {
			return nil, fmt.Errorf("no skill named %q in this repository", want)
		}
		if i, dup := chosen[s.g.name]; dup {
			if sameSelection(out[i], s) {
				continue
			}
			return nil, fmt.Errorf("--skill %s and --skill %s both name %q: pass one of them", describe(out[i]), want, s.g.name)
		}
		chosen[s.g.name] = len(out)
		out = append(out, s)
	}
	return out, nil
}

func sameSelection(a, b selection) bool {
	if a.only == nil || b.only == nil {
		return a.only == nil && b.only == nil
	}
	return a.only.Rel == b.only.Rel
}

func describe(s selection) string {
	if s.only != nil {
		return s.only.Rel
	}
	return s.g.name
}

// matchSkill resolves one --skill value: by name, then by path.
func matchSkill(all []group, want string) (selection, bool) {
	for _, g := range all {
		if g.name == want {
			return selection{g: g}, true
		}
	}
	for _, g := range all {
		for i := range g.copies {
			if g.copies[i].Rel != want {
				continue
			}
			if len(g.copies) == 1 {
				return selection{g: g}, true
			}
			return selection{g: g, only: &g.copies[i]}, true
		}
	}
	return selection{}, false
}

func fail(v Verdict, err error) Verdict {
	v.Status = StatusError
	v.Error = err.Error()
	return v
}

func subpathOrRoot(subpath string) string {
	if subpath == "" {
		return "its root"
	}
	return subpath
}

func shortSha(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
