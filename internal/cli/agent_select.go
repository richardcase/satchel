package cli

import (
	"fmt"
	"strings"

	"github.com/richardcase/satchel/internal/channel"
	"github.com/richardcase/satchel/internal/prompt"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/target"
)

// preTicked are the agents a bare invocation ticks by default, when they are
// already present — the same two satchel has always shipped built-in
// support for the longest, kept as the default rather than every agent so
// that the common case is still one keystroke.
var preTicked = map[string]bool{"claude": true, "codex": true}

// selectAgents asks which configured agents to act on, offering every entry
// in cfg.Targets rather than only the present ones: Link creates an agent's
// skills directory on demand, so picking one that isn't there yet still
// works, and hiding it would be the one time this table disagreed with
// itself about what counts as a configured agent.
func selectAgents(p picker, cfg target.Config) ([]target.Target, error) {
	present := make(map[string]bool, len(cfg.Targets))
	for _, t := range cfg.Present() {
		present[t.Name] = true
	}

	width := 0
	for _, t := range cfg.Targets {
		width = max(width, len(t.Name))
	}

	items := make([]prompt.Item, len(cfg.Targets))
	for i, t := range cfg.Targets {
		label := t.Name + strings.Repeat(" ", width-len(t.Name)) + "  " + t.Dir
		items[i] = prompt.Item{Label: label, Selected: preTicked[t.Name] && present[t.Name]}
	}

	chosen, err := p.Select(prompt.Options{
		Header: []string{"agents to install into:"},
		Items:  items,
		Help:   "↑/↓ move · space toggle · a all · enter confirm · q cancel",
	})
	if err != nil {
		return nil, err
	}

	out := make([]target.Target, 0, len(chosen))
	for _, i := range chosen {
		out = append(out, cfg.Targets[i])
	}
	return out, nil
}

// selectInstalledSkills asks which already-installed skills to act on, showing
// each skill's channel and current agents so the user can see at a glance which
// skills are missing an agent.
func selectInstalledSkills(p picker, header string, receipts []*state.Receipt, reg channel.Registry) ([]string, error) {
	nameWidth := 0
	chanWidth := 0
	for _, r := range receipts {
		nameWidth = max(nameWidth, len(r.Name))
		chanWidth = max(chanWidth, len(r.Channel))
	}

	items := make([]prompt.Item, len(receipts))
	for i, r := range receipts {
		agents := strings.Join(reg.Agents(r), ",")
		label := r.Name + strings.Repeat(" ", nameWidth-len(r.Name)) +
			"  " + r.Channel + strings.Repeat(" ", chanWidth-len(r.Channel)) +
			"  " + agents
		items[i] = prompt.Item{Label: label}
	}

	chosen, err := p.Select(prompt.Options{
		Header: []string{header},
		Items:  items,
		Help:   "↑/↓ move · space toggle · a all · enter continue · q cancel",
	})
	if err != nil {
		return nil, err
	}

	out := make([]string, 0, len(chosen))
	for _, i := range chosen {
		out = append(out, receipts[i].Name)
	}
	return out, nil
}

// selectLinkAgents asks which configured agents to link already-installed
// skills into. Unlike selectAgents (which pre-ticks claude and codex for fresh
// installs), every row starts unticked and annotates how many of the chosen
// receipts already live in that agent, so the user only ticks the agents they
// want to add.
func selectLinkAgents(p picker, cfg target.Config, receipts []*state.Receipt, reg channel.Registry) ([]target.Target, error) {
	counts := agentLinkCounts(receipts, reg)

	nameWidth := 0
	dirWidth := 0
	for _, t := range cfg.Targets {
		nameWidth = max(nameWidth, len(t.Name))
		dirWidth = max(dirWidth, len(t.Dir))
	}

	items := make([]prompt.Item, len(cfg.Targets))
	for i, t := range cfg.Targets {
		label := t.Name + strings.Repeat(" ", nameWidth-len(t.Name)) + "  " + t.Dir
		if c := counts[t.Name]; c > 0 && len(receipts) > 0 {
			pad := strings.Repeat(" ", dirWidth-len(t.Dir))
			if c == len(receipts) {
				label += pad + "  (already linked)"
			} else {
				label += fmt.Sprintf("%s  (%d/%d linked)", pad, c, len(receipts))
			}
		}
		items[i] = prompt.Item{Label: label}
	}

	chosen, err := p.Select(prompt.Options{
		Header: []string{"agents to link into:"},
		Items:  items,
		Help:   "↑/↓ move · space toggle · a all · enter confirm · q cancel",
	})
	if err != nil {
		return nil, err
	}

	out := make([]target.Target, 0, len(chosen))
	for _, i := range chosen {
		out = append(out, cfg.Targets[i])
	}
	return out, nil
}

// selectRemoveAgents asks which agents to unlink the chosen skills from,
// offering only configured agents that at least one chosen skill lives in.
func selectRemoveAgents(p picker, cfg target.Config, receipts []*state.Receipt, reg channel.Registry) ([]target.Target, error) {
	counts := agentLinkCounts(receipts, reg)

	var candidates []target.Target
	nameWidth := 0
	dirWidth := 0
	for _, t := range cfg.Targets {
		if counts[t.Name] == 0 {
			continue
		}
		candidates = append(candidates, t)
		nameWidth = max(nameWidth, len(t.Name))
		dirWidth = max(dirWidth, len(t.Dir))
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("none of the selected skills are linked into any configured agent")
	}

	items := make([]prompt.Item, len(candidates))
	for i, t := range candidates {
		label := t.Name + strings.Repeat(" ", nameWidth-len(t.Name)) + "  " + t.Dir
		if len(receipts) > 1 {
			pad := strings.Repeat(" ", dirWidth-len(t.Dir))
			label += fmt.Sprintf("%s  (%d/%d linked)", pad, counts[t.Name], len(receipts))
		}
		items[i] = prompt.Item{Label: label}
	}

	chosen, err := p.Select(prompt.Options{
		Header: []string{"agents to remove from:"},
		Items:  items,
		Help:   "↑/↓ move · space toggle · a all · enter confirm · q cancel",
	})
	if err != nil {
		return nil, err
	}

	out := make([]target.Target, 0, len(chosen))
	for _, i := range chosen {
		out = append(out, candidates[i])
	}
	return out, nil
}

// agentLinkCounts counts, for each agent name, how many of receipts are
// currently live in it. Each receipt is counted at most once per agent.
func agentLinkCounts(receipts []*state.Receipt, reg channel.Registry) map[string]int {
	counts := make(map[string]int)
	for _, r := range receipts {
		seen := make(map[string]bool)
		for _, a := range reg.Agents(r) {
			if seen[a] {
				continue
			}
			seen[a] = true
			counts[a]++
		}
	}
	return counts
}

// targetNames extracts each target's name, preserving order.
func targetNames(ts []target.Target) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name
	}
	return out
}
