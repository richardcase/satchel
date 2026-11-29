package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/richardcase/satchel/internal/channel"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/source"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/target"
	"github.com/spf13/cobra"
)

// linkOpts carries installOpts for the path form plus --tag for bulk linking
// of already-installed skills.
type linkOpts struct {
	installOpts
	tags []string
}

// newLinkCmd serves two argument forms the design pairs on one line.
//
// `link <path>` is install restricted to a local path. The two spellings exist
// because "install" describes what the user wants and "link" describes what
// actually happens: nothing is fetched, nothing is copied, and the skill stays
// where they are editing it.
//
// `link <name>... -a <agent>`, `link --all -a <agent>`, `link --tag <tag> -a <agent>`,
// and bare interactive `link` are the inverse of `remove -a`: they add links to
// skills that are already installed, for an agent that was not on the machine
// when they were.
func newLinkCmd() *cobra.Command {
	var o linkOpts

	cmd := &cobra.Command{
		Use:   "link [<name>...|<path>]",
		Short: "Link installed skills into another agent, or link a local skill you are working on",
		Long: "Given the name(s) of installed skills — or --all / --tag — add links to them\n" +
			"for the agents named with -a (or picked interactively in a terminal). This is\n" +
			"the inverse of `satchel remove -a <agent>`, and the way to reach an agent that\n" +
			"was not on this machine at install time.\n\n" +
			"With no arguments in a terminal, `satchel link` lets you tick which installed\n" +
			"skills to link and then which agents to link them into.\n\n" +
			"Given a path, register a skill from a directory on this machine, linked in\n" +
			"place. Nothing is copied into the store, so edits to the directory are live in\n" +
			"every agent immediately — which is what makes this the way to develop a skill.\n" +
			"`satchel install ./path` does exactly the same thing.\n\n" +
			"With a single argument, which form you meant is decided by looking the argument\n" +
			"up in the receipts.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			switch len(args) {
			case 0:
				if err := rejectPathOnlyFlags(o.installOpts); err != nil {
					return err
				}
				if o.all || len(o.tags) > 0 {
					return runLinkAll(cmd, o)
				}
				return runLinkInteractive(cmd, o)

			case 1:
				miss, err := lookup(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if miss == nil {
					return runLinkName(cmd, args[0], o)
				}

				src, perr := source.Parse(args[0])
				if perr != nil {
					// A bare word is the common typo here — it is neither a
					// receipt's name nor anything source.Parse recognises — so the
					// near-misses matter more in this message than in any other.
					return fmt.Errorf("%q is %s\nit is not a path to a directory on this machine either: `satchel install %s` fetches something new",
						args[0], miss.Hint(), args[0])
				}
				if src.Channel != source.ChannelLocal {
					return fmt.Errorf("link takes a path to a directory on this machine, and %q is a %s source: install it with `satchel install %s`",
						args[0], src.Channel, args[0])
				}
				if len(o.tags) > 0 {
					return fmt.Errorf("--tag filters installed skills, not a local directory")
				}
				return runInstall(cmd, args[0], o.installOpts)

			default:
				if err := rejectInstalledNameFlags(o); err != nil {
					return err
				}
				return runLinkBatch(cmd, args, o.agents, o.dryRun)
			}
		},
	}

	cmd.Flags().StringSliceVarP(&o.agents, "agent", "a", nil, "agents to link into (default: prompt if a terminal is attached, else every agent found)")
	cmd.Flags().StringArrayVar(&o.skills, "skill", nil, "skill to link from a directory, by name or path; repeat for several")
	cmd.Flags().BoolVar(&o.all, "all", false, "link every installed skill, or every skill found in a directory")
	cmd.Flags().StringSliceVar(&o.tags, "tag", nil, "only link installed skills carrying any of these tags (repeatable)")
	cmd.Flags().StringVar(&o.as, "as", "", "link under this name instead of the one in SKILL.md (path form only)")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", false, "show what would change without changing it")
	return cmd
}

// lookup reports whether arg names a skill in the receipts, returning nil when
// it does and the miss — carrying any near-misses — when it does not.
//
// It opens and closes state on its own rather than handing back a live handle:
// state.Open blocks on an exclusive flock, which is held per open file
// description, so a second Open in this process would wait on the first
// forever. The path form takes its own handle a moment later, and the name form
// looks the receipt up again under the handle it keeps — that second lookup is
// the one that decides, so nothing rests on what this saw.
func lookup(ctx context.Context, arg string) (*state.NotInstalledError, error) {
	e, err := newEnv()
	if err != nil {
		return nil, err
	}
	h, err := e.openState(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()

	if _, ok := h.DB.Receipts[arg]; ok {
		return nil, nil
	}
	return &state.NotInstalledError{Name: arg, Suggestions: h.DB.NearMisses(arg)}, nil
}

// snapshotReceipts reads the current receipts list and releases the lock before
// any interactive prompt runs, so the state flock is never held while waiting
// for terminal input and callers can safely re-open state afterwards.
func snapshotReceipts(ctx context.Context, e *env) ([]*state.Receipt, error) {
	h, err := e.openState(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()

	list := h.DB.List()
	out := make([]*state.Receipt, len(list))
	for i, r := range list {
		cp := *r
		out[i] = &cp
	}
	return out, nil
}

// resolveLinkTargets resolves -a for linking installed skills. When -a is
// omitted and a terminal is attached, it shows the annotated link-agent picker
// (marking agents that already hold the chosen receipts) with no flock held.
func resolveLinkTargets(ctx context.Context, e *env, agents, names []string) ([]target.Target, error) {
	if len(agents) > 0 {
		return e.cfg.Select(agents)
	}
	if p := newPicker(); p.Interactive() {
		all, err := snapshotReceipts(ctx, e)
		if err != nil {
			return nil, err
		}
		byName := make(map[string]*state.Receipt, len(all))
		for _, r := range all {
			byName[r.Name] = r
		}
		matched := make([]*state.Receipt, 0, len(names))
		seen := make(map[string]bool, len(names))
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			if r, ok := byName[name]; ok {
				matched = append(matched, r)
			}
		}
		return selectLinkAgents(p, e.cfg, matched, e.channels())
	}
	return e.targets(nil)
}

func runLinkAll(cmd *cobra.Command, o linkOpts) error {
	e, err := newEnv()
	if err != nil {
		return err
	}
	if len(o.agents) > 0 {
		if _, err := e.cfg.Select(o.agents); err != nil {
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

	filtered := filterByTags(all, o.tags)
	if len(filtered) == 0 {
		return fmt.Errorf("no installed skills match tag %s", strings.Join(o.tags, ", "))
	}

	names := make([]string, len(filtered))
	for i, r := range filtered {
		names[i] = r.Name
	}
	return runLinkBatch(cmd, names, o.agents, o.dryRun)
}

func runLinkInteractive(cmd *cobra.Command, o linkOpts) error {
	e, err := newEnv()
	if err != nil {
		return err
	}
	if len(o.agents) > 0 {
		if _, err := e.cfg.Select(o.agents); err != nil {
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

	p := newPicker()
	if !p.Interactive() {
		return fmt.Errorf("link requires a skill name, a path, or --all (or run in a terminal to pick installed skills interactively)")
	}

	names, err := selectInstalledSkills(p, "installed skills to link:", all, e.channels())
	if err != nil {
		return err
	}
	return runLinkBatch(cmd, names, o.agents, o.dryRun)
}

// runLinkName adds a link to a single receipt that already exists. The only
// state change is Receipt.Links, which is the removal contract, so this is
// exactly what a later `remove -a` will undo.
func runLinkName(cmd *cobra.Command, name string, o linkOpts) error {
	if err := rejectInstalledNameFlags(o); err != nil {
		return err
	}

	e, err := newEnv()
	if err != nil {
		return err
	}
	targets, err := resolveLinkTargets(cmd.Context(), e, o.agents, []string{name})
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

	// What counts as "already has it" is the channel's answer, not the
	// receipt's links: claude holds a plugin without a link of ours, so a
	// receipt that records none is not an agent that has nothing. It is only a
	// first approximation, though: Agents reports an agent as having it once it
	// holds at least one of a plugin's links, which is not the same as holding
	// all of them. So the decision of whether there is anything left to do is
	// not made here — every named target is asked for below, and it is Link's
	// answer, not this partition, that decides it.
	_, already := partitionLinked(ch.Agents(*receipt), targets)
	asked := len(targets)

	// Reconciliation is idempotent and skips what already agrees, so asking
	// for every named target rather than only the ones partitionLinked thinks
	// are missing is harmless when they agree — and it is what lets this
	// repair an agent that holds only some of a plugin's links, which
	// partitionLinked would otherwise have written off as already linked.
	p, linkSkips, err := ch.Link(*receipt, targets)
	if err != nil {
		return err
	}
	// An empty plan with nothing skipped is the only case every named target
	// genuinely needed nothing. An empty plan that still has skips is not that
	// case — a name collision can block every link a target was asked for
	// without the plan having anything to show for it — so it falls through to
	// be reported and priced in below like any other skip.
	if p.IsEmpty() && len(linkSkips) == 0 {
		return fmt.Errorf("%s is already linked into %s", name, strings.Join(already, ", "))
	}

	// partitionLinked's already is the first approximation above, and a named
	// agent the plan just repaired must not also be reported as one that
	// needed nothing: that would print "linked into X" and "X already had it"
	// about the same agent in the same breath. The plan is the precise answer,
	// so an agent it actually touched is dropped from already even though
	// partitionLinked thought it already had everything.
	touched := touchedTargets(p)
	if len(touched) > 0 {
		var kept []string
		for _, a := range already {
			if !touched[a] {
				kept = append(kept, a)
			}
		}
		already = kept
	}

	// An agent the user named and that already had it is a request that could
	// not be carried out, and so a partial result. One that merely fell out of
	// the default set is not: every receipt has at least one link, so counting
	// those would make the bare `link <name>` exit 2 every single time.
	if len(o.agents) == 0 {
		already = nil
	}

	newlyLinked := targetsMatching(targets, touched)
	warnings := ch.AgentWarnings(*receipt, newlyLinked)

	if o.dryRun {
		for _, line := range p.Describe() {
			cmd.Println(line)
		}
		for _, w := range warnings {
			cmd.Println(w)
		}
		reportSkipped(cmd, linkSkips)
		reportAlreadyLinked(cmd, name, already)
		return linkExitErr(already, asked, linkSkips)
	}

	ex := &plan.Executor{DB: h.DB, Out: cmd.OutOrStdout(), Run: newRunner()}
	if err := ex.Apply(cmd.Context(), p); err != nil {
		return err
	}
	if err := h.Commit(); err != nil {
		return fmt.Errorf("%w\nthe links were created but the receipt was not updated; re-run this command to repair", err)
	}

	for _, w := range warnings {
		cmd.Println(w)
	}

	// The success line names what the plan actually touched, not every target
	// that was asked for: printing the full requested list here is what caused
	// "linked into claude, codex" to appear next to "already linked into
	// claude" for the very same command, about the very same agent. touched is
	// the same map that trims already above, so the two lines cannot disagree
	// about which agent did which — an agent can lead to at most one of them,
	// except when a repair genuinely touches an agent partitionLinked also
	// thought already had everything (13 of 14 skills, say): that agent
	// correctly lands in the touched line only, having just been dropped from
	// already by the block above.
	if justLinked := targetNames(newlyLinked); len(justLinked) > 0 {
		cmd.Printf("linked %s into %s\n", name, strings.Join(justLinked, ", "))
	}
	reportSkipped(cmd, linkSkips)
	reportAlreadyLinked(cmd, name, already)
	return linkExitErr(already, asked, linkSkips)
}

// linkEntry records the per-skill outcome of a batch link, so reporting and
// exit-code calculation share one pass across real and --dry-run runs.
type linkEntry struct {
	name     string
	linked   []string
	already  []string
	warnings []string
	skips    []string
	err      error
}

// runLinkBatch links several installed skills into the chosen agents under one
// combined plan and one state commit. It is shared by `link <name>...`,
// `link --all`, `link --tag`, interactive `link`, and `browse`.
func runLinkBatch(cmd *cobra.Command, names, agents []string, dryRun bool) error {
	ctx := cmd.Context()

	e, err := newEnv()
	if err != nil {
		return err
	}
	targets, err := resolveLinkTargets(ctx, e, agents, names)
	if err != nil {
		return err
	}

	h, err := e.openState(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()

	reg := e.channels()
	entries := make([]linkEntry, 0, len(names))
	taken := make(map[string]bool, len(names))

	var p plan.Plan
	for _, name := range names {
		if taken[name] {
			continue
		}
		taken[name] = true

		en, ops := linkOne(reg, h.DB, name, targets)
		p.Add(ops.Ops...)
		entries = append(entries, en)
	}

	if dryRun {
		for _, line := range p.Describe() {
			cmd.Println(line)
		}
		reportLinkBatch(cmd, entries, true)
		return linkBatchExit(entries)
	}

	if !p.IsEmpty() {
		ex := &plan.Executor{DB: h.DB, Out: cmd.OutOrStdout(), Run: newRunner()}
		if err := ex.Apply(ctx, p); err != nil {
			return err
		}
		if err := h.Commit(); err != nil {
			return fmt.Errorf("%w\nthe links were created but the receipts were not updated; re-run this command to repair", err)
		}
	}

	reportLinkBatch(cmd, entries, false)
	return linkBatchExit(entries)
}

func linkOne(reg channel.Registry, db *state.DB, name string, targets []target.Target) (linkEntry, plan.Plan) {
	en := linkEntry{name: name}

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

	p, linkSkips, err := ch.Link(*r, targets)
	if err != nil {
		en.err = err
		return en, plan.Plan{}
	}

	en.skips = linkSkips
	if p.IsEmpty() && len(linkSkips) == 0 {
		_, en.already = partitionLinked(ch.Agents(*r), targets)
		return en, plan.Plan{}
	}

	newlyLinked := targetsMatching(targets, touchedTargets(p))
	en.linked = targetNames(newlyLinked)
	en.warnings = ch.AgentWarnings(*r, newlyLinked)
	return en, p
}

func reportLinkBatch(cmd *cobra.Command, entries []linkEntry, dryRun bool) {
	for _, en := range entries {
		for _, w := range en.warnings {
			cmd.Println(w)
		}
		switch {
		case en.err != nil:
			cmd.Printf("skipped %s: %s\n", en.name, reason(en.err))
		case len(en.linked) > 0:
			if !dryRun {
				cmd.Printf("linked %s into %s\n", en.name, strings.Join(en.linked, ", "))
			}
		case len(en.already) > 0:
			cmd.Printf("%s is already linked into %s\n", en.name, strings.Join(en.already, ", "))
		}
		reportSkipped(cmd, en.skips)
	}
}

// linkBatchExit turns a batch report into an exit code. Skills that already
// held the requested agents count as satisfied (exit 0, matching pin and
// update); unknown names, missing revisions and link collisions count as
// skipped/failed.
func linkBatchExit(entries []linkEntry) error {
	var done, failed, linkSkips int
	for _, en := range entries {
		switch {
		case en.err != nil:
			failed++
		case len(en.linked) == 0 && len(en.skips) > 0:
			failed++
			linkSkips += len(en.skips)
		default:
			done++
			linkSkips += len(en.skips)
		}
	}

	switch {
	case failed == 0 && linkSkips == 0:
		return nil
	case done > 0 && failed > 0:
		return partialf("%s linked, %s skipped", count(done, "skill"), count(failed, "skill"))
	case done > 0 && linkSkips > 0:
		return partialf("%s could not be linked", count(linkSkips, "skill"))
	default:
		return fmt.Errorf("nothing was linked: %s skipped, for the reasons above", count(failed, "skill"))
	}
}

// linkExitErr is the exit code both branches of runLinkName carry: the dry
// run is only trustworthy if it is the same pass as the real run rather than
// a different branch, so what it returns has to be computed the one way.
func linkExitErr(already []string, asked int, linkSkips []string) error {
	if err := alreadyLinkedErr(already, asked); err != nil {
		return err
	}
	if len(linkSkips) > 0 {
		return partialf("%s could not be linked", count(len(linkSkips), "skill"))
	}
	return nil
}

// rejectPathOnlyFlags refuses flags that only mean something when link is
// installing from a directory on disk.
func rejectPathOnlyFlags(o installOpts) error {
	switch {
	case o.as != "":
		return fmt.Errorf("--as renames a skill as it is installed, and this one already is: " +
			"a receipt's name is the same in every agent")
	case len(o.skills) > 0:
		return fmt.Errorf("--skill picks skills out of a directory, and this invocation targets installed skills")
	}
	return nil
}

// rejectInstalledNameFlags refuses flags that contradict naming installed
// skills explicitly.
func rejectInstalledNameFlags(o linkOpts) error {
	if err := rejectPathOnlyFlags(o.installOpts); err != nil {
		return err
	}
	switch {
	case o.all:
		return fmt.Errorf("--all selects every installed skill (or every skill in a directory) and cannot be combined with explicit skill names")
	case len(o.tags) > 0:
		return fmt.Errorf("--tag selects installed skills in bulk and cannot be combined with explicit skill names")
	}
	return nil
}

// targetsMatching returns the elements of targets whose names appear in set,
// preserving targets' order.
func targetsMatching(targets []target.Target, set map[string]bool) []target.Target {
	out := make([]target.Target, 0, len(set))
	for _, t := range targets {
		if set[t.Name] {
			out = append(out, t)
		}
	}
	return out
}

// partitionLinked splits the requested targets into the ones to link and the
// ones the channel says already have it, so that the caller can report the
// second group by name. Link skips them too, but only the caller knows what was
// asked for and so which ones are worth mentioning.
func partitionLinked(held []string, targets []target.Target) (add []target.Target, already []string) {
	has := make(map[string]bool, len(held))
	for _, name := range held {
		has[name] = true
	}

	for _, t := range targets {
		if has[t.Name] {
			already = append(already, t.Name)
			continue
		}
		add = append(add, t)
	}
	return add, already
}

func reportAlreadyLinked(cmd *cobra.Command, name string, already []string) {
	for _, a := range already {
		cmd.Printf("%s is already linked into %s\n", name, a)
	}
}

// alreadyLinkedErr makes a partial link exit non-zero, after the agents that
// could be linked have been reported: the work stands, the shell still notices.
// It counts rather than repeating the lines above it, which is the shape a
// partial install already has.
func alreadyLinkedErr(already []string, asked int) error {
	if len(already) == 0 {
		return nil
	}
	return partialf("%d of %d agents named already had it", len(already), asked)
}

// touchedTargets names every target a plan actually changes something for.
func touchedTargets(p plan.Plan) map[string]bool {
	out := make(map[string]bool, len(p.Ops))
	for _, op := range p.Ops {
		switch o := op.(type) {
		case plan.Link:
			out[o.Target] = true
		case plan.Relink:
			out[o.Target] = true
		case plan.Unlink:
			out[o.Target] = true
		}
	}
	return out
}
