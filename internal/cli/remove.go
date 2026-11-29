package cli

import (
	"fmt"
	"strings"

	"github.com/richardcase/satchel/internal/channel"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/state"
	"github.com/spf13/cobra"
)

func newRemoveCmd() *cobra.Command {
	var (
		agents []string
		all    bool
		tags   []string
		dryRun bool
	)

	cmd := &cobra.Command{
		Use:     "remove [<name>...]",
		Aliases: []string{"uninstall", "rm"},
		Short:   "Remove installed skills",
		Long: "Remove one or more skills — or every skill matching --all / --tag — from every\n" +
			"agent, or from just the agents named with -a.\n\n" +
			"Removing from some agents keeps the receipt; removing the last link forgets it.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			switch {
			case len(args) == 0 && !all && len(tags) == 0:
				return fmt.Errorf("remove requires a skill name, --all, or --tag")
			case len(args) > 0 && all:
				return fmt.Errorf("--all selects every installed skill and cannot be combined with explicit skill names")
			case len(args) > 0 && len(tags) > 0:
				return fmt.Errorf("--tag selects installed skills in bulk and cannot be combined with explicit skill names")
			case len(args) == 0:
				return runRemoveAll(cmd, agents, tags, dryRun)
			case len(args) == 1:
				return runRemove(cmd, args[0], agents, dryRun)
			default:
				return runRemoveBatch(cmd, args, agents, dryRun)
			}
		},
	}

	cmd.Flags().StringSliceVarP(&agents, "agent", "a", nil, "remove from these agents only")
	cmd.Flags().BoolVar(&all, "all", false, "remove every installed skill (or every skill from the agents named with -a)")
	cmd.Flags().StringSliceVar(&tags, "tag", nil, "only remove skills carrying any of these tags (repeatable)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would change without changing it")
	return cmd
}

func runRemoveAll(cmd *cobra.Command, agents, tags []string, dryRun bool) error {
	e, err := newEnv()
	if err != nil {
		return err
	}
	if len(agents) > 0 {
		if _, err := e.cfg.Select(agents); err != nil {
			return err
		}
	}

	all, err := snapshotReceipts(cmd.Context(), e)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		cmd.Println("No skills installed.")
		return nil
	}

	filtered := filterByTags(all, tags)
	if len(filtered) == 0 {
		return fmt.Errorf("no installed skills match tag %s", strings.Join(tags, ", "))
	}

	names := make([]string, len(filtered))
	for i, r := range filtered {
		names[i] = r.Name
	}
	return runRemoveBatch(cmd, names, agents, dryRun)
}

// runRemove removes a single explicitly named skill, preserving the exact
// error behaviour for a name that is not linked into the requested agents.
func runRemove(cmd *cobra.Command, name string, agents []string, dryRun bool) error {
	e, err := newEnv()
	if err != nil {
		return err
	}
	h, err := e.openState(cmd.Context())
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()

	receipt, ok := h.DB.Receipts[name]
	if !ok {
		return h.DB.NotInstalled(name)
	}
	ch, err := e.channels().ForReceipt(receipt)
	if err != nil {
		return err
	}

	drop := map[string]bool{}
	if len(agents) > 0 {
		selected, err := e.cfg.Select(agents)
		if err != nil {
			return err
		}
		for _, t := range selected {
			drop[t.Name] = true
		}
	}

	p, err := ch.Remove(*receipt, drop)
	if err != nil {
		return err
	}
	if p.IsEmpty() {
		return fmt.Errorf("%q is not linked into %v", name, agents)
	}

	if dryRun {
		for _, line := range p.Describe() {
			cmd.Println(line)
		}
		return nil
	}

	ex := &plan.Executor{DB: h.DB, Out: cmd.OutOrStdout(), Run: newRunner()}
	if err := ex.Apply(cmd.Context(), p); err != nil {
		return err
	}
	if err := h.Commit(); err != nil {
		return fmt.Errorf("%w\nthe links were removed but the receipt was not updated; re-run this command to repair", err)
	}

	cmd.Printf("removed %s\n", name)
	hintReclaimable(cmd, e, h.DB)
	return nil
}

// removeEntry records the per-skill outcome of a batch removal.
type removeEntry struct {
	name      string
	removed   bool
	notLinked bool
	err       error
}

// runRemoveBatch removes several skills under one combined plan and one state
// commit. It is shared by `remove <name>...`, `remove --all`, `remove --tag`,
// and `browse`.
func runRemoveBatch(cmd *cobra.Command, names, agents []string, dryRun bool) error {
	ctx := cmd.Context()

	e, err := newEnv()
	if err != nil {
		return err
	}

	drop := map[string]bool{}
	var selectedNames []string
	if len(agents) > 0 {
		selected, err := e.cfg.Select(agents)
		if err != nil {
			return err
		}
		for _, t := range selected {
			drop[t.Name] = true
			selectedNames = append(selectedNames, t.Name)
		}
	}

	h, err := e.openState(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()

	reg := e.channels()
	entries := make([]removeEntry, 0, len(names))
	taken := make(map[string]bool, len(names))

	var p plan.Plan
	for _, name := range names {
		if taken[name] {
			continue
		}
		taken[name] = true

		en, ops := removeOne(reg, h.DB, name, drop)
		p.Add(ops.Ops...)
		entries = append(entries, en)
	}

	if dryRun {
		for _, line := range p.Describe() {
			cmd.Println(line)
		}
		reportRemoveBatch(cmd, entries, selectedNames, true)
		return removeBatchExit(entries)
	}

	if !p.IsEmpty() {
		ex := &plan.Executor{DB: h.DB, Out: cmd.OutOrStdout(), Run: newRunner()}
		if err := ex.Apply(ctx, p); err != nil {
			return err
		}
		if err := h.Commit(); err != nil {
			return fmt.Errorf("%w\nthe links were removed but the receipts were not updated; re-run this command to repair", err)
		}
	}

	reportRemoveBatch(cmd, entries, selectedNames, false)
	if !p.IsEmpty() {
		hintReclaimable(cmd, e, h.DB)
	}
	return removeBatchExit(entries)
}

func removeOne(reg channel.Registry, db *state.DB, name string, drop map[string]bool) (removeEntry, plan.Plan) {
	en := removeEntry{name: name}

	r, ok := db.Receipts[name]
	if !ok {
		en.err = db.NotInstalled(name)
		return en, plan.Plan{}
	}
	ch, err := reg.ForReceipt(r)
	if err != nil {
		en.err = err
		return en, plan.Plan{}
	}

	p, err := ch.Remove(*r, drop)
	if err != nil {
		en.err = err
		return en, plan.Plan{}
	}
	if p.IsEmpty() {
		en.notLinked = true
		return en, plan.Plan{}
	}

	en.removed = true
	return en, p
}

func reportRemoveBatch(cmd *cobra.Command, entries []removeEntry, agents []string, dryRun bool) {
	agentList := strings.Join(agents, ", ")
	for _, en := range entries {
		switch {
		case en.err != nil:
			cmd.Printf("skipped %s: %s\n", en.name, reason(en.err))
		case en.notLinked:
			cmd.Printf("%s is not linked into %s\n", en.name, agentList)
		case en.removed && !dryRun:
			cmd.Printf("removed %s\n", en.name)
		}
	}
}

func removeBatchExit(entries []removeEntry) error {
	var done, failed int
	for _, en := range entries {
		if en.err != nil {
			failed++
			continue
		}
		done++
	}

	switch {
	case failed == 0:
		return nil
	case done > 0:
		return partialf("%s removed, %s skipped", count(done, "skill"), count(failed, "skill"))
	default:
		return fmt.Errorf("nothing was removed: %s skipped, for the reasons above", count(failed, "skill"))
	}
}
