package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/richardcase/satchel/internal/prompt"
	"github.com/richardcase/satchel/internal/registry"
	"github.com/spf13/cobra"
)

const searchDisclaimerVersion = 1

var searchDisclaimerLines = []string{
	"Third-party skills disclaimer:",
	"Skills listed in search results are published by third parties.",
	"satchel is in no way responsible for these skills or any damage, data loss,",
	"or unintended behaviour they may cause. It is up to you to review and",
	"evaluate every skill before installing or using it.",
}

type disclaimerRecord struct {
	Version    int       `json:"version"`
	AcceptedAt time.Time `json:"accepted_at"`
}

type searchOpts struct {
	registryURL      string
	agent            string
	tags             []string
	curated          bool
	asJSON           bool
	install          bool
	dryRun           bool
	acceptDisclaimer bool
}

func newSearchCmd() *cobra.Command {
	var o searchOpts

	cmd := &cobra.Command{
		Use:   "search [query]",
		Short: "Find skills in the registry by name, description, source, or tag",
		Long: "Search a skill catalogue (by default satchel-registry) for skills matching\n" +
			"an optional query and filters, printing a source for each match that can be\n" +
			"passed straight to `satchel install` — or pass --install to pick and install\n" +
			"interactively.\n\n" +
			"Point at a custom catalogue with --registry <url>, SATCHEL_REGISTRY_URL, or\n" +
			"[registry] url in config.toml (see docs/registry-api.md for the v1 API spec).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var query string
			if len(args) == 1 {
				query = args[0]
			}
			return runSearch(cmd, query, o)
		},
	}

	cmd.Flags().StringVar(&o.registryURL, "registry", "", "override the skill catalogue URL for this search")
	cmd.Flags().StringVar(&o.agent, "agent", "", "only show skills compatible with this agent")
	cmd.Flags().StringSliceVar(&o.tags, "tag", nil, "only show skills carrying any of these tags (repeatable)")
	cmd.Flags().BoolVar(&o.curated, "curated", false, "only show skills from curated repositories")
	cmd.Flags().BoolVar(&o.asJSON, "json", false, "emit the matches as JSON")
	cmd.Flags().BoolVar(&o.install, "install", false, "pick matching skills interactively and install them")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", false, "show what --install would change without changing it")
	cmd.Flags().BoolVar(&o.acceptDisclaimer, "accept-disclaimer", false, "acknowledge the third-party skills disclaimer without prompting")
	cmd.MarkFlagsMutuallyExclusive("json", "install")
	return cmd
}

func runSearch(cmd *cobra.Command, query string, o searchOpts) error {
	if o.dryRun && !o.install {
		return fmt.Errorf("--dry-run only applies when --install is set")
	}

	e, err := newEnv()
	if err != nil {
		return err
	}

	if err := ensureSearchDisclaimer(cmd, e.store.Root, o.acceptDisclaimer); err != nil {
		return err
	}

	reg, err := e.registry(o.registryURL)
	if err != nil {
		return fmt.Errorf("search: %w", err)
	}

	entries, err := reg.Fetch(cmd.Context())
	if err != nil {
		return fmt.Errorf("search: %w (check connectivity, or override the catalogue with --registry or SATCHEL_REGISTRY_URL)", err)
	}
	matches := filterAndRank(entries, query, o)

	out := cmd.OutOrStdout()

	if o.asJSON {
		if matches == nil {
			matches = []registry.Entry{}
		}
		blob, err := json.MarshalIndent(matches, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(blob))
		return err
	}

	if len(matches) == 0 {
		if query != "" {
			_, err := fmt.Fprintf(out, "No skills found matching %q.\n", query)
			return err
		}
		_, err := fmt.Fprintln(out, "No skills found matching the given filters.")
		return err
	}

	if o.install {
		return runSearchInstall(cmd, e, matches, o.dryRun)
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tSOURCE\tSTARS\tDESCRIPTION")
	for _, r := range matches {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Name, r.Source, formatStars(r.Stars), truncateDesc(r.Description, 80))
	}
	return w.Flush()
}

func searchDisclaimerPath(storeRoot string) string {
	return filepath.Join(storeRoot, "search-disclaimer.json")
}

func disclaimerAccepted(storeRoot string) bool {
	blob, err := os.ReadFile(searchDisclaimerPath(storeRoot))
	if err != nil {
		return false
	}
	var rec disclaimerRecord
	if err := json.Unmarshal(blob, &rec); err != nil {
		return false
	}
	return rec.Version == searchDisclaimerVersion
}

func writeDisclaimerAcceptance(storeRoot string) error {
	p := searchDisclaimerPath(storeRoot)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("create store directory: %w", err)
	}
	blob, err := json.MarshalIndent(disclaimerRecord{
		Version:    searchDisclaimerVersion,
		AcceptedAt: time.Now().UTC().Truncate(time.Second),
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode disclaimer record: %w", err)
	}
	if err := os.WriteFile(p, append(blob, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", p, err)
	}
	return nil
}

// ensureSearchDisclaimer gates search behind a one-time acknowledgement that
// third-party skills are unaudited by satchel and used at the user's own risk.
func ensureSearchDisclaimer(cmd *cobra.Command, storeRoot string, acceptFlag bool) error {
	if disclaimerAccepted(storeRoot) {
		return nil
	}
	if acceptFlag {
		return writeDisclaimerAcceptance(storeRoot)
	}

	p := newPicker()
	if !p.Interactive() {
		for _, line := range searchDisclaimerLines {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), line)
		}
		return fmt.Errorf("search disclaimer not accepted: run interactively to agree, or pass --accept-disclaimer to acknowledge that third-party skills are used at your own risk")
	}

	chosen, err := p.Select(prompt.Options{
		Header: searchDisclaimerLines,
		Items: []prompt.Item{
			{Label: "I understand and agree"},
			{Label: "Decline and exit"},
		},
		Single: true,
		Help:   "↑/↓ move · enter choose · q cancel",
	})
	if err != nil || len(chosen) == 0 || chosen[0] != 0 {
		return fmt.Errorf("search disclaimer declined")
	}
	return writeDisclaimerAcceptance(storeRoot)
}

func runSearchInstall(cmd *cobra.Command, e *env, matches []registry.Entry, dryRun bool) error {
	p := newPicker()
	if !p.Interactive() {
		return fmt.Errorf("search --install has nobody to ask: run `satchel install <source>` directly")
	}

	items := make([]prompt.Item, len(matches))
	for i, r := range matches {
		items[i] = prompt.Item{
			Label: fmt.Sprintf("%-24s %-6s %-36s %s", r.Name, formatStars(r.Stars), r.Source, truncateDesc(r.Description, 60)),
		}
	}

	chosenIdx, err := p.Select(prompt.Options{
		Header: []string{"select skills to install:"},
		Items:  items,
		Single: false,
		Help:   "↑/↓ move · space toggle · a all · enter install · q cancel",
	})
	if err != nil {
		return err
	}

	// Ask which target agents to link into once for the whole batch rather than
	// prompting separately for every selected skill.
	targets, err := e.resolveTargets(nil)
	if err != nil {
		return err
	}
	agentNames := targetNames(targets)

	var errs []error
	succeeded := 0
	for _, idx := range chosenIdx {
		entry := matches[idx]
		if err := runInstall(cmd, entry.Source, installOpts{
			agents: agentNames,
			dryRun: dryRun,
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s (%s): %w", entry.Name, entry.Source, err))
			continue
		}
		succeeded++
	}

	if len(errs) == 0 {
		return nil
	}
	if succeeded > 0 {
		return partialf("installed %d of %d selected skills; failed: %v", succeeded, len(chosenIdx), errors.Join(errs...))
	}
	return errors.Join(errs...)
}

// filterAndRank filters entries by the active query and flags, then orders the
// results deterministically by match strength, curated status, stars, and name.
func filterAndRank(entries []registry.Entry, query string, o searchOpts) []registry.Entry {
	q := strings.ToLower(strings.TrimSpace(query))
	agent := strings.ToLower(strings.TrimSpace(o.agent))
	wantTags := make([]string, 0, len(o.tags))
	for _, t := range o.tags {
		if clean := strings.ToLower(strings.TrimSpace(t)); clean != "" {
			wantTags = append(wantTags, clean)
		}
	}

	var out []registry.Entry
	for _, e := range entries {
		if o.curated && !e.Curated {
			continue
		}
		if agent != "" && !compatibleWithAgent(e.Agents, agent) {
			continue
		}
		if len(wantTags) > 0 && !entryHasAnyTag(e.Tags, wantTags) {
			continue
		}
		if q != "" && !matchesQuery(e, q) {
			continue
		}
		out = append(out, e)
	}

	slices.SortFunc(out, func(a, b registry.Entry) int {
		if q != "" {
			sa, sb := queryScore(a, q), queryScore(b, q)
			if sa != sb {
				return sb - sa
			}
		}
		if a.Curated != b.Curated {
			if a.Curated {
				return -1
			}
			return 1
		}
		if a.Stars != b.Stars {
			return b.Stars - a.Stars
		}
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.Source), strings.ToLower(b.Source))
	})
	return out
}

func matchesQuery(e registry.Entry, q string) bool {
	return strings.Contains(strings.ToLower(e.Name), q) ||
		strings.Contains(strings.ToLower(e.Source), q) ||
		strings.Contains(strings.ToLower(e.Description), q) ||
		matchesAnyTag(e.Tags, q)
}

func queryScore(e registry.Entry, q string) int {
	name := strings.ToLower(e.Name)
	switch {
	case name == q:
		return 4
	case strings.HasPrefix(name, q):
		return 3
	case strings.Contains(name, q):
		return 2
	default:
		return 1
	}
}

func compatibleWithAgent(declared []string, agent string) bool {
	if len(declared) == 0 {
		return true
	}
	for _, a := range declared {
		if strings.ToLower(strings.TrimSpace(a)) == agent {
			return true
		}
	}
	return false
}

func entryHasAnyTag(entryTags, want []string) bool {
	for _, et := range entryTags {
		clean := strings.ToLower(strings.TrimSpace(et))
		for _, w := range want {
			if clean == w {
				return true
			}
		}
	}
	return false
}

func matchesAnyTag(tags []string, q string) bool {
	for _, t := range tags {
		if strings.Contains(strings.ToLower(t), q) {
			return true
		}
	}
	return false
}

func formatStars(n int) string {
	if n <= 0 {
		return "-"
	}
	if n >= 1000 {
		s := fmt.Sprintf("%.1fk", float64(n)/1000)
		return strings.ReplaceAll(s, ".0k", "k")
	}
	return fmt.Sprintf("%d", n)
}

func truncateDesc(s string, maxRunes int) string {
	single := strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(single) <= maxRunes {
		return single
	}
	runes := []rune(single)
	return string(runes[:maxRunes-1]) + "…"
}
