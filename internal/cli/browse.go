package cli

import (
	"fmt"
	"strings"

	"github.com/richardcase/satchel/internal/channel"
	"github.com/richardcase/satchel/internal/gitx"
	"github.com/richardcase/satchel/internal/outdated"
	"github.com/richardcase/satchel/internal/prompt"
	"github.com/richardcase/satchel/internal/state"
	"github.com/spf13/cobra"
)

func newBrowseCmd() *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "browse",
		Short: "Pick installed skills to update, remove, or link into agents",
		Long: "List installed skills with their agents and outdated status, tick the ones to\n" +
			"act on, then choose to update, remove, link to additional agents, or remove\n" +
			"from specific agents for the whole batch.\n\n" +
			"There is no non-interactive form: run `satchel update`, `satchel remove`, or\n" +
			"`satchel link` directly when nobody is there to answer the picker.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBrowse(cmd, dryRun)
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what the chosen action would change without changing it")
	return cmd
}

func runBrowse(cmd *cobra.Command, dryRun bool) error {
	e, err := newEnv()
	if err != nil {
		return err
	}
	h, err := e.openState(cmd.Context())
	if err != nil {
		return err
	}

	receipts := h.DB.List()
	if len(receipts) == 0 {
		_ = h.Close()
		cmd.Println("No skills installed.")
		return nil
	}

	p := newPicker()
	if !p.Interactive() {
		_ = h.Close()
		return fmt.Errorf("browse has nobody to ask: run `satchel update`, `satchel remove <name>`, or `satchel link` directly")
	}

	reg := e.channels()
	entries := outdated.Check(cmd.Context(), gitx.New(), newPlugins(), newOCI(), receipts)

	chosenIdx, err := selectBrowseTargets(p, receipts, entries, reg)
	if err != nil {
		_ = h.Close()
		return err
	}

	names := make([]string, 0, len(chosenIdx))
	chosenReceipts := make([]*state.Receipt, 0, len(chosenIdx))
	for _, i := range chosenIdx {
		names = append(names, receipts[i].Name)
		cp := *receipts[i]
		chosenReceipts = append(chosenReceipts, &cp)
	}

	action, err := selectBrowseAction(p)
	if err != nil {
		_ = h.Close()
		return err
	}

	// runUpdate, runRemoveBatch and runLinkBatch each open their own state
	// handle, and Open blocks on an exclusive flock held per open file
	// description — a second Open in this process would wait on the first
	// forever, so this one is released before any action (or agent picker) runs.
	if err := h.Close(); err != nil {
		return err
	}

	switch action {
	case browseActionUpdate:
		return runUpdate(cmd, names, false, dryRun)
	case browseActionRemove:
		return runRemoveBatch(cmd, names, nil, dryRun)
	case browseActionLinkAgents:
		targets, err := selectLinkAgents(p, e.cfg, chosenReceipts, reg)
		if err != nil {
			return err
		}
		return runLinkBatch(cmd, names, targetNames(targets), dryRun)
	case browseActionRemoveAgents:
		targets, err := selectRemoveAgents(p, e.cfg, chosenReceipts, reg)
		if err != nil {
			return err
		}
		return runRemoveBatch(cmd, names, targetNames(targets), dryRun)
	default:
		return fmt.Errorf("unknown browse action %q", action)
	}
}

const (
	browseActionUpdate       = "update"
	browseActionRemove       = "remove"
	browseActionLinkAgents   = "link-agents"
	browseActionRemoveAgents = "remove-agents"
)

// selectBrowseTargets asks which installed skills to act on, returning their
// indices into receipts.
func selectBrowseTargets(p picker, receipts []*state.Receipt, entries []outdated.Entry, reg channel.Registry) ([]int, error) {
	items := make([]prompt.Item, len(receipts))
	for i, r := range receipts {
		items[i] = prompt.Item{Label: browseRow(r, entries[i], reg.Agents(r))}
	}

	return p.Select(prompt.Options{
		Header: []string{"installed skills:"},
		Items:  items,
		Single: false,
		Help:   "↑/↓ move · space toggle · a all · enter continue · q cancel",
	})
}

// browseRow renders one skill's line in the picker: name, channel, version,
// current agents and its outdated status, the same facts `list` and `outdated`
// show separately.
func browseRow(r *state.Receipt, e outdated.Entry, agents []string) string {
	version := shortSha(r.Resolved)
	if version == "" {
		version = "-"
	}
	status := string(e.Status)
	if r.Pinned {
		status += " (pinned)"
	}
	return fmt.Sprintf("%-24s %-8s %-10s %-18s %s", r.Name, r.Channel, version, strings.Join(agents, ","), status)
}

// selectBrowseAction asks what to do with the skills just chosen.
func selectBrowseAction(p picker) (string, error) {
	chosen, err := p.Select(prompt.Options{
		Items: []prompt.Item{
			{Label: "Update selected"},
			{Label: "Remove selected"},
			{Label: "Link to agents"},
			{Label: "Remove from agents"},
		},
		Single: true,
		Help:   "↑/↓ move · enter choose · q cancel",
	})
	if err != nil {
		return "", err
	}
	switch chosen[0] {
	case 0:
		return browseActionUpdate, nil
	case 1:
		return browseActionRemove, nil
	case 2:
		return browseActionLinkAgents, nil
	case 3:
		return browseActionRemoveAgents, nil
	default:
		return "", fmt.Errorf("unexpected action choice %d", chosen[0])
	}
}
