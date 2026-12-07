package channel

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/richardcase/satchel/internal/discover"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/store"
	"github.com/richardcase/satchel/internal/target"
)

// group is every skill in a source that resolves to one name. Most groups
// hold one copy. A repository that ships a skill in skills/ and again in
// .claude/skills/ holds a group of two, and each agent is given the copy
// meant for it rather than the install being refused.
type group struct {
	name   string
	copies []discover.Skill
}

// groupSkills gives every discovered skill its link name — the frontmatter
// name, else fallback for a skill that is the walk root, else the skill's own
// directory name — and gathers the skills sharing a name. fallback is the name
// derived from the source, which only makes sense for a skill with no
// directory of its own to be named after.
//
// A shared name is not an error here: whether it can be resolved depends on
// which agents are being installed to, which is narrow's question.
func groupSkills(found []discover.Skill, fallback string) ([]group, error) {
	var groups []group
	index := map[string]int{}
	for _, s := range found {
		name, origin := s.Name, "the SKILL.md in "+s.Rel
		if name == "" {
			if s.Rel == "." {
				name, origin = fallback, "the source"
			} else {
				name, origin = path.Base(s.Rel), "the directory "+s.Rel
			}
		}
		if err := target.ValidateSkillName(name); err != nil {
			return nil, fmt.Errorf("refusing to install: %w (from %s); pass --as <name> to choose one", err, origin)
		}
		i, ok := index[name]
		if !ok {
			i = len(groups)
			index[name] = i
			groups = append(groups, group{name: name})
		}
		groups[i].copies = append(groups[i].copies, s)
	}
	return groups, nil
}

// copyFor is the copy t should be linked to: the only one, else the one in
// t's own project skills directory, else the default. ok is false when no
// copy qualifies or two do equally.
func (g group) copyFor(t target.Target) (discover.Skill, bool) {
	if len(g.copies) == 1 {
		return g.copies[0], true
	}
	if t.ProjectDir != "" {
		dir := path.Clean(filepath.ToSlash(t.ProjectDir))
		if s, n := g.match(func(s discover.Skill) bool { return path.Dir(s.Rel) == dir }); n > 0 {
			return s, n == 1
		}
	}
	return g.fallback()
}

// fallback is the copy an agent with none of its own gets: the one in the
// top-level skills/ folder, or failing that the one copy that is not in a
// hidden directory. A hidden directory is where agent-specific copies live —
// .claude/skills, .openclaw/skills — whether or not satchel knows the agent.
func (g group) fallback() (discover.Skill, bool) {
	if s, n := g.match(func(s discover.Skill) bool { return path.Dir(s.Rel) == "skills" }); n > 0 {
		return s, n == 1
	}
	s, n := g.match(func(s discover.Skill) bool { return !strings.HasPrefix(s.Rel, ".") })
	return s, n == 1
}

func (g group) match(keep func(discover.Skill) bool) (discover.Skill, int) {
	var hit discover.Skill
	n := 0
	for _, s := range g.copies {
		if keep(s) {
			hit = s
			n++
		}
	}
	return hit, n
}

// representative is the copy a listing shows for the group.
func (g group) representative() discover.Skill {
	if s, ok := g.fallback(); ok {
		return s
	}
	return g.copies[0]
}

// rels lists where the copies are, for an error message.
func (g group) rels() string {
	out := make([]string, len(g.copies))
	for i, s := range g.copies {
		out[i] = s.Rel
	}
	return strings.Join(out, ", ")
}

// assign chooses a copy for every target, and the primary copy the receipt
// itself records: the default when some target uses it, else the first
// target's. A target with no copy fails the whole group, naming the remedy.
func (g group) assign(targets []target.Target) (pick, error) {
	p := pick{name: g.name, byTarget: make(map[string]discover.Skill, len(targets)), grouped: len(g.copies) > 1}

	var missing []string
	for _, t := range targets {
		s, ok := g.copyFor(t)
		if !ok {
			missing = append(missing, t.Name)
			continue
		}
		p.byTarget[t.Name] = s
	}
	if len(missing) > 0 {
		return pick{}, fmt.Errorf("%s all resolve to the name %q, and none of them is meant for %s: install one with --skill <path> --as <name>, or narrow the agents with -a",
			g.rels(), g.name, strings.Join(missing, ", "))
	}

	p.primary = g.representative()
	if def, ok := g.fallback(); ok {
		for _, s := range p.byTarget {
			if s.Dir == def.Dir {
				return p, nil
			}
		}
	}
	if len(targets) > 0 {
		p.primary = p.byTarget[targets[0].Name]
	}
	return p, nil
}

// pick is a selection with a copy chosen for each target.
type pick struct {
	name     string
	primary  discover.Skill
	byTarget map[string]discover.Skill
	// grouped is true when the copies were chosen from several, so the
	// receipt must record the group for an update to choose again.
	grouped bool
}

// skillFor is the copy t gets, the primary for a target not assigned one.
func (p pick) skillFor(t target.Target) discover.Skill {
	if s, ok := p.byTarget[t.Name]; ok {
		return s
	}
	return p.primary
}

// only is a pick of one copy for every target: what --skill <path> asks for.
func only(name string, s discover.Skill, targets []target.Target) pick {
	p := pick{name: name, primary: s, byTarget: make(map[string]discover.Skill, len(targets))}
	for _, t := range targets {
		p.byTarget[t.Name] = s
	}
	return p
}

// copyNotes says which copy each agent got, for a group whose agents did not
// all get the same one.
func copyNotes(picks []pick, targets []target.Target) []string {
	var notes []string
	for _, p := range picks {
		if !p.grouped {
			continue
		}
		parts := make([]string, 0, len(targets))
		differ := false
		for _, t := range targets {
			s := p.skillFor(t)
			if s.Dir != p.primary.Dir {
				differ = true
			}
			parts = append(parts, fmt.Sprintf("%s gets %s", t.Name, s.Rel))
		}
		if differ {
			notes = append(notes, fmt.Sprintf("note: %s: %s", p.name, strings.Join(parts, ", ")))
		}
	}
	return notes
}

// toCandidates fills in what Install needs for each pick: the primary copy on
// the candidate itself and every other target's copy in Copies. revRoot is
// what a subpath is relative to; walkRoot, relative to revRoot, is where the
// group was found. hashed is false for a channel that does not track edits.
func toCandidates(picks []pick, revRoot, walkRoot, version string, hashed bool) ([]Candidate, error) {
	copies := map[string]state.Copy{}
	copyOf := func(s discover.Skill) (state.Copy, error) {
		if c, ok := copies[s.Dir]; ok {
			return c, nil
		}
		subpath, err := filepath.Rel(revRoot, s.Dir)
		if err != nil {
			return state.Copy{}, err
		}
		if subpath = filepath.ToSlash(subpath); subpath == "." {
			subpath = ""
		}
		c := state.Copy{Subpath: subpath, RevPath: s.Dir}
		if hashed {
			if c.ContentHash, err = store.HashDir(s.Dir); err != nil {
				return state.Copy{}, err
			}
		}
		copies[s.Dir] = c
		return c, nil
	}

	out := make([]Candidate, 0, len(picks))
	for _, p := range picks {
		primary, err := copyOf(p.primary)
		if err != nil {
			return nil, err
		}
		cand := Candidate{
			Name:    p.name,
			Desc:    p.primary.Description,
			Path:    primary.RevPath,
			Subpath: primary.Subpath,
			Plugin:  p.primary.Plugin,
			Version: version,
			Hash:    primary.ContentHash,
		}
		if p.grouped {
			cand.Group = &state.Group{Root: walkRoot, Name: p.name}
		}
		for t, s := range p.byTarget {
			if s.Dir == p.primary.Dir {
				continue
			}
			c, err := copyOf(s)
			if err != nil {
				return nil, err
			}
			if cand.Copies == nil {
				cand.Copies = map[string]state.Copy{}
			}
			cand.Copies[t] = c
		}
		out = append(out, cand)
	}
	return out, nil
}

// revisionRoot is the directory a receipt's subpaths are relative to: its
// RevPath with its Subpath taken off the end.
func revisionRoot(r *state.Receipt) (string, error) {
	if r.Subpath == "" {
		return r.RevPath, nil
	}
	rel := filepath.FromSlash(r.Subpath)
	if !strings.HasSuffix(r.RevPath, string(filepath.Separator)+rel) {
		return "", fmt.Errorf("%s: revision path %s does not end in its subpath %s", r.Name, r.RevPath, r.Subpath)
	}
	return strings.TrimSuffix(r.RevPath, string(filepath.Separator)+rel), nil
}

// loadGroup finds r's group again in the revision at revRoot.
func loadGroup(revRoot string, r *state.Receipt) (group, error) {
	walkRoot, err := store.Join(revRoot, r.Group.Root)
	if err != nil {
		return group{}, err
	}
	found, err := discover.Walk(walkRoot)
	if err != nil {
		return group{}, err
	}
	groups, err := groupSkills(found, r.Group.Name)
	if err != nil {
		return group{}, err
	}
	for _, g := range groups {
		if g.name == r.Group.Name {
			return g, nil
		}
	}
	return group{}, fmt.Errorf("no skill named %q at %s any more", r.Group.Name, subpathOrRoot(r.Group.Root))
}

// linkTargets is the targets r is linked into, as configured. An agent no
// longer in the config is kept by name alone, so it gets the default copy.
func linkTargets(r *state.Receipt, configured []target.Target) []target.Target {
	byName := make(map[string]target.Target, len(configured))
	for _, t := range configured {
		byName[t.Name] = t
	}
	out := make([]target.Target, 0, len(r.Links))
	seen := map[string]bool{}
	for _, l := range r.Links {
		if seen[l.Target] {
			continue
		}
		seen[l.Target] = true
		t, ok := byName[l.Target]
		if !ok {
			t = target.Target{Name: l.Target}
		}
		out = append(out, t)
	}
	return out
}

// rebind builds the ops and the receipt that move r onto the revision at
// revRoot. A receipt recording a group has each agent's copy chosen again
// against the new revision, since a copy for an agent can appear or vanish
// between revisions; the note says which agents changed copy.
func rebind(revRoot string, r *state.Receipt, targets []target.Target, rev, short string, now time.Time) ([]plan.Op, state.Receipt, string, error) {
	receipt := *r
	receipt.PreviousResolved = r.Resolved
	receipt.PreviousRevPath = r.RevPath
	receipt.PreviousContentHash = r.ContentHash
	receipt.Resolved = rev
	receipt.UpdatedAt = now

	if r.Group == nil {
		revPath, err := store.Join(revRoot, r.Subpath)
		if err != nil {
			return nil, state.Receipt{}, "", err
		}
		// The skill may have been moved or deleted upstream. Saying so is
		// better than re-pointing the symlink at a directory that is not a
		// skill.
		if _, err := discover.Root(revPath); err != nil {
			return nil, state.Receipt{}, "", fmt.Errorf("%s no longer holds a skill at %s: %w", short, subpathOrRoot(r.Subpath), err)
		}
		hash, err := store.HashDir(revPath)
		if err != nil {
			return nil, state.Receipt{}, "", err
		}
		ops := make([]plan.Op, 0, len(r.Links))
		for _, l := range r.Links {
			ops = append(ops, plan.Relink{Target: l.Target, LinkPath: l.Path, RevPath: revPath})
		}
		receipt.RevPath = revPath
		receipt.ContentHash = hash
		return ops, receipt, "", nil
	}

	g, err := loadGroup(revRoot, r)
	if err != nil {
		return nil, state.Receipt{}, "", fmt.Errorf("%s: %w", short, err)
	}
	p, err := g.assign(linkTargets(r, targets))
	if err != nil {
		return nil, state.Receipt{}, "", fmt.Errorf("%s: %w", short, err)
	}
	cands, err := toCandidates([]pick{p}, revRoot, r.Group.Root, rev, true)
	if err != nil {
		return nil, state.Receipt{}, "", err
	}
	cand := cands[0]

	receipt.Subpath = cand.Subpath
	receipt.RevPath = cand.Path
	receipt.ContentHash = cand.Hash
	receipt.Links = make([]state.Link, 0, len(r.Links))
	ops := make([]plan.Op, 0, len(r.Links))
	var moved []string
	for _, l := range r.Links {
		nl := state.Link{Target: l.Target, Path: l.Path}
		if c, ok := cand.Copies[l.Target]; ok {
			nl.Subpath, nl.RevPath, nl.ContentHash = c.Subpath, c.RevPath, c.ContentHash
		}
		receipt.Links = append(receipt.Links, nl)
		cur := receipt.CopyFor(nl)
		ops = append(ops, plan.Relink{Target: l.Target, LinkPath: l.Path, RevPath: cur.RevPath})
		if before := r.CopyFor(l); before.Subpath != cur.Subpath {
			moved = append(moved, fmt.Sprintf("%s now gets %s", l.Target, subpathOrRoot(cur.Subpath)))
		}
	}
	var note string
	if len(moved) > 0 {
		note = strings.Join(moved, ", ")
	}
	return ops, receipt, note, nil
}
