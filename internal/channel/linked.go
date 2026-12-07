package channel

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/richardcase/satchel/internal/discover"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/store"
	"github.com/richardcase/satchel/internal/target"
)

// linked supplies the removal contract for every channel whose skills reach an
// agent through a symlink satchel created. The links a receipt records are
// the complete account of what to undo, which is what lets remove be exact
// rather than inferring anything from the filesystem.
//
// Both the git and local channels embed it: they differ in where the files come
// from, not in how they reach an agent or how they stop reaching it. The plugin
// channel does not, because its removal contract is two things at once — the
// agent's uninstall command for the agent that installed it, and links for
// everyone else — and because one plugin receipt holds many links per agent
// rather than one.
type linked struct{}

// Remove unlinks the receipt from the agents in drop, and forgets it when that
// was the last of them. An empty drop means every agent.
//
// An empty plan means nothing in drop was linked; the caller reports that,
// because it is the one that knows what the user typed.
func (linked) Remove(r state.Receipt, drop map[string]bool) (plan.Plan, error) {
	var p plan.Plan
	var keep []state.Link

	for _, l := range r.Links {
		if len(drop) > 0 && !drop[l.Target] {
			keep = append(keep, l)
			continue
		}
		p.Add(plan.Unlink{Target: l.Target, LinkPath: l.Path})
	}
	if p.IsEmpty() {
		return p, nil
	}

	if len(keep) == 0 {
		p.Add(plan.Forget{Name: r.Name})
	} else {
		updated := r
		updated.Links = keep
		updated.UpdatedAt = time.Now().UTC()
		p.Add(plan.Record{Receipt: updated})
	}
	return p, nil
}

// Link adds the receipt to the agents in add, and is Remove read backwards: the
// same links that are the removal contract are what this appends to.
//
// A channel that embeds linked has one skill at known paths, so the wider
// reconciliation contract collapses to addition here: there is never a link to
// re-point or take away.
//
// A receipt recording a group gives each new agent the copy meant for it, the
// same choice install would have made; an agent the group has no copy for is
// skipped with the reason rather than failing the others.
//
// An empty plan means every target already had it, which the caller reports for
// the same reason it reports an empty Remove — it is the one that knows what the
// user typed.
func (linked) Link(r state.Receipt, add []target.Target) (plan.Plan, []string, error) {
	var p plan.Plan

	var g group
	if r.Group != nil {
		revRoot, err := revisionRoot(&r)
		if err != nil {
			return p, nil, err
		}
		if g, err = loadGroup(revRoot, &r); err != nil {
			return p, nil, fmt.Errorf("refusing to link %s: %w", r.Name, err)
		}
	}

	// Links is a set keyed by the path a link sits at: Unlink treats a missing
	// link as success, so two entries naming one path would plan two unlinks of
	// it and swallow the second. A receipt for a single skill has one path per
	// agent, which is why this reads as one link per target.
	held := make(map[string]bool, len(r.Links))
	for _, l := range r.Links {
		held[l.Path] = true
	}

	// The receipt is the caller's, and Links shares its backing array with it.
	updated := r
	updated.Links = make([]state.Link, len(r.Links), len(r.Links)+len(add))
	copy(updated.Links, r.Links)

	var skipped []string
	for _, t := range add {
		linkPath, err := linkPathFor(t, r.Name)
		if err != nil {
			return plan.Plan{}, nil, err
		}
		if held[linkPath] {
			continue
		}

		link := state.Link{Target: t.Name, Path: linkPath}
		if r.Group != nil {
			s, ok := g.copyFor(t)
			if !ok {
				skipped = append(skipped, fmt.Sprintf("%s: %s: none of %s is meant for it, and there is no default copy", t.Name, r.Name, g.rels()))
				continue
			}
			if s.Dir != r.RevPath {
				// A receipt with no hash does not track edits, so neither
				// does any copy of it.
				var hash string
				if r.ContentHash != "" {
					if hash, err = store.HashDir(s.Dir); err != nil {
						return plan.Plan{}, nil, err
					}
				}
				link.Subpath, link.RevPath, link.ContentHash = path.Join(r.Group.Root, s.Rel), s.Dir, hash
			}
		}

		// target.Link would create the symlink whether or not anything is on
		// the other end of it, and a dangling entry in a skills directory is
		// worse than a refusal: the agent finds it, fails to load it, and says
		// nothing useful.
		dest := r.CopyFor(link).RevPath
		if fi, err := os.Stat(dest); err != nil || !fi.IsDir() {
			return plan.Plan{}, nil, fmt.Errorf("refusing to link %s: %s is not a directory, so every new link would dangle", r.Name, dest)
		}

		p.Add(plan.Link{Target: t.Name, LinkPath: linkPath, RevPath: dest})
		updated.Links = append(updated.Links, link)
		held[linkPath] = true
	}
	if p.IsEmpty() {
		return p, skipped, nil
	}

	updated.UpdatedAt = time.Now().UTC()
	p.Add(plan.Record{Receipt: updated})
	return p, skipped, nil
}

// planLinks adds to p a link from every target to the copy of cand meant for
// it, and records each on receipt. Two targets sharing a skills directory
// share the one link in it, so they must agree on which copy it points at.
func planLinks(p *plan.Plan, receipt *state.Receipt, targets []target.Target, cand Candidate) error {
	receipt.Group = cand.Group
	at := map[string]string{}
	for _, t := range targets {
		linkPath, err := linkPathFor(t, cand.Name)
		if err != nil {
			return err
		}
		link := state.Link{Target: t.Name, Path: linkPath}
		if c, ok := cand.Copies[t.Name]; ok {
			link.Subpath, link.RevPath, link.ContentHash = c.Subpath, c.RevPath, c.ContentHash
		}
		dest := receipt.CopyFor(link).RevPath
		if prev, ok := at[linkPath]; ok && prev != dest {
			return fmt.Errorf("refusing to install %s: agents sharing %s would need different copies of it (%s and %s): narrow the agents with -a",
				cand.Name, filepath.Dir(linkPath), prev, dest)
		}
		at[linkPath] = dest
		p.Add(plan.Link{Target: t.Name, LinkPath: linkPath, RevPath: dest})
		receipt.Links = append(receipt.Links, link)
	}
	return nil
}

// linkPathFor is where a skill's symlink goes in one agent's skills directory.
//
// A skill's name arrives from a third party's SKILL.md and becomes a path, so
// it is checked every time it is joined rather than trusted because it was
// checked once at install.
func linkPathFor(t target.Target, name string) (string, error) {
	linkPath := filepath.Join(t.Dir, name)
	if filepath.Dir(linkPath) != filepath.Clean(t.Dir) {
		return "", fmt.Errorf("refusing to link %q: it would resolve outside %s", name, t.Dir)
	}
	return linkPath, nil
}

// Rollback refuses: this channel's files are the user's own, with no
// revision history satchel can swap back to. Git and OCI, which embed
// linked too, override this with the real thing.
func (linked) Rollback(context.Context, state.Receipt, RollbackOptions) (plan.Plan, Verdict, error) {
	return plan.Plan{}, Verdict{}, ErrRollbackUnsupported
}

// Agents reads the links, which are the record of where this skill was put.
func (linked) Agents(r state.Receipt) []string {
	names := make([]string, 0, len(r.Links))
	for _, l := range r.Links {
		names = append(names, l.Target)
	}
	return names
}

// AgentWarnings reads the receipt's SKILL.md and reports which of targets it
// did not declare compatibility with. Advisory only: a missing or unreadable
// SKILL.md produces no warnings.
//
// Each target is checked against the copy it is linked to, or the receipt's
// own copy when it is not linked yet.
func (linked) AgentWarnings(r state.Receipt, targets []target.Target) []string {
	if len(targets) == 0 || r.RevPath == "" {
		return nil
	}
	primary, err := discover.Root(r.RevPath)
	if err != nil {
		return nil
	}
	p := pick{name: r.Name, primary: primary, byTarget: map[string]discover.Skill{}}
	for _, l := range r.Links {
		if l.RevPath == "" {
			continue
		}
		if s, err := discover.Root(l.RevPath); err == nil {
			p.byTarget[l.Target] = s
		}
	}
	return agentWarnings([]pick{p}, targets)
}
