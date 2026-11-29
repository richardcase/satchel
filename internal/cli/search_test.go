package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richardcase/satchel/internal/prompt"
	"github.com/richardcase/satchel/internal/registry"
	"github.com/richardcase/satchel/internal/testrepo"
)

// fakeRegistry stands in for the network. h.registry defaults to
// refusingRegistry, so a test that forgets to set it finds out immediately
// rather than silently reaching for the real network.
type fakeRegistry struct {
	entries []registry.Entry
	err     error
	calls   int
}

func (f *fakeRegistry) Fetch(context.Context) ([]registry.Entry, error) {
	f.calls++
	return f.entries, f.err
}

// refusingRegistry is newHarness's default for the registry seam.
type refusingRegistry struct{}

func (refusingRegistry) Fetch(context.Context) ([]registry.Entry, error) {
	return nil, errors.New("this test has not configured a registry (set h.registry)")
}

func acceptDisclaimer(t *testing.T, h *harness) {
	t.Helper()
	if err := writeDisclaimerAcceptance(h.root); err != nil {
		t.Fatalf("seed disclaimer acceptance: %v", err)
	}
}

func TestSearchDisclaimerNonInteractiveRequiresFlag(t *testing.T) {
	h := newHarness(t)
	reg := &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}
	h.registry = reg

	stdout, stderr, err := h.runSplit(t, "search", "alpha")
	if err == nil {
		t.Fatalf("search without disclaimer acceptance: want error, got nil (stdout=%q)", stdout)
	}
	if !strings.Contains(err.Error(), "--accept-disclaimer") {
		t.Errorf("error = %v, want --accept-disclaimer remedy", err)
	}
	if !strings.Contains(stderr, "in no way responsible") {
		t.Errorf("stderr missing disclaimer text:\n%s", stderr)
	}
	if reg.calls != 0 {
		t.Errorf("registry Fetch called %d times, want 0 before disclaimer is accepted", reg.calls)
	}
}

func TestSearchDisclaimerAcceptFlagPersistsAcrossRuns(t *testing.T) {
	h := newHarness(t)
	h.registry = &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}

	out, err := h.run(t, "search", "alpha", "--accept-disclaimer")
	if err != nil {
		t.Fatalf("first search: %v\n%s", err, out)
	}
	if !strings.Contains(out, "alpha") {
		t.Errorf("first search missing match:\n%s", out)
	}

	// Second run without --accept-disclaimer succeeds because acceptance was persisted.
	out, err = h.run(t, "search", "alpha")
	if err != nil {
		t.Fatalf("second search should remember disclaimer acceptance: %v\n%s", err, out)
	}
	if !strings.Contains(out, "alpha") {
		t.Errorf("second search missing match:\n%s", out)
	}
}

func TestSearchDisclaimerInteractiveAgreeAndDecline(t *testing.T) {
	t.Run("decline aborts before fetch", func(t *testing.T) {
		h := newHarness(t)
		reg := &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}
		h.registry = reg
		h.picker.on = true
		h.picker.choose = picks(1) // "Decline and exit"

		if _, err := h.run(t, "search", "alpha"); err == nil {
			t.Fatal("search after declining disclaimer: want error, got nil")
		}
		if reg.calls != 0 {
			t.Errorf("registry Fetch called %d times, want 0 after decline", reg.calls)
		}
		if _, err := os.Stat(searchDisclaimerPath(h.root)); !os.IsNotExist(err) {
			t.Errorf("disclaimer file should not be written on decline")
		}
	})

	t.Run("agree persists and skips future prompts", func(t *testing.T) {
		h := newHarness(t)
		h.registry = &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}
		prompts := 0
		h.picker.on = true
		h.picker.choose = func(opts prompt.Options) ([]int, error) {
			prompts++
			if !strings.Contains(strings.Join(opts.Header, " "), "in no way responsible") {
				t.Errorf("picker header missing disclaimer: %v", opts.Header)
			}
			return []int{0}, nil
		}

		out, err := h.run(t, "search", "alpha")
		if err != nil {
			t.Fatalf("first search: %v\n%s", err, out)
		}
		if _, err := h.run(t, "search", "alpha"); err != nil {
			t.Fatalf("second search: %v", err)
		}
		if prompts != 1 {
			t.Errorf("prompted %d times, want 1", prompts)
		}
	})
}

func TestSearchPrintsMatchingEntries(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{entries: []registry.Entry{
		{Name: "frontend-design", Source: "anthropics/skills/frontend-design", Description: "Generates distinctive frontend interfaces", Stars: 14200, Curated: true},
		{Name: "terraform-style-guide", Source: "hashicorp/skills/terraform-style-guide", Description: "Terraform HCL style conventions", Stars: 500},
	}}

	out, err := h.run(t, "search", "frontend")
	if err != nil {
		t.Fatalf("search: %v\n%s", err, out)
	}
	if !strings.Contains(out, "frontend-design") || !strings.Contains(out, "14.2k") {
		t.Errorf("output missing match or stars:\n%s", out)
	}
	if strings.Contains(out, "terraform-style-guide") {
		t.Errorf("output should not include a non-match:\n%s", out)
	}
}

func TestSearchMatchesByDescriptionTagFiltersAndRanks(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{entries: []registry.Entry{
		{Name: "discovered-high", Source: "community/high", Description: "Reviews pull requests", Tags: []string{"code-review"}, Stars: 9000, Curated: false},
		{Name: "curated-low", Source: "org/curated", Description: "Reviews pull requests", Tags: []string{"code-review"}, Agents: []string{"claude"}, Stars: 100, Curated: true},
		{Name: "codex-only", Source: "org/codex-only", Description: "Reviews pull requests", Tags: []string{"code-review"}, Agents: []string{"codex"}, Stars: 500, Curated: true},
	}}

	// Curated ranks before non-curated even with fewer stars; --agent claude
	// keeps claude + unrestricted (discovered-high) and excludes codex-only.
	out, err := h.run(t, "search", "--tag", "code-review", "--agent", "claude", "--json")
	if err != nil {
		t.Fatalf("search: %v\n%s", err, out)
	}
	var got []registry.Entry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, out)
	}
	if len(got) != 2 {
		t.Fatalf("got %d entries (%+v), want 2", len(got), got)
	}
	if got[0].Name != "curated-low" || got[1].Name != "discovered-high" {
		t.Errorf("ranking = [%s, %s], want [curated-low, discovered-high]", got[0].Name, got[1].Name)
	}

	// --curated drops non-curated entries.
	out, err = h.run(t, "search", "--curated", "--agent", "claude", "--json")
	if err != nil {
		t.Fatalf("search --curated: %v\n%s", err, out)
	}
	got = nil
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if len(got) != 1 || got[0].Name != "curated-low" {
		t.Errorf("--curated = %+v, want only curated-low", got)
	}
}

func TestSearchRegistryFlagOverridesEnvAndRejectsUnsafeSchemes(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}

	t.Setenv("SATCHEL_REGISTRY_URL", "https://env.example.com/v1/index.json")

	custom := "https://custom.example.com/v1/index.json"
	if _, err := h.run(t, "search", "alpha", "--registry", custom); err != nil {
		t.Fatalf("search --registry: %v", err)
	}
	if h.registryURL != custom {
		t.Errorf("resolved URL = %q, want %q", h.registryURL, custom)
	}

	if _, err := h.run(t, "search", "alpha", "--registry", "file:///etc/passwd"); err == nil {
		t.Fatal("search --registry file://: want error, got nil")
	}
}

func TestSearchReportsNoMatches(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}

	out, err := h.run(t, "search", "nonexistent")
	if err != nil {
		t.Fatalf("search: %v\n%s", err, out)
	}
	if !strings.Contains(out, "No skills found") {
		t.Errorf("output = %q, want a no-matches message", out)
	}
}

func TestSearchJSON(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{entries: []registry.Entry{
		{Name: "alpha", Source: "owner/alpha", Description: "A skill"},
	}}

	out, err := h.run(t, "search", "alpha", "--json")
	if err != nil {
		t.Fatalf("search: %v\n%s", err, out)
	}

	var got []registry.Entry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode JSON output: %v\n%s", err, out)
	}
	if len(got) != 1 || got[0].Name != "alpha" {
		t.Errorf("decoded = %+v, want one entry named alpha", got)
	}
}

func TestSearchInstallInteractiveAndDryRun(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	repoURL, _ := testrepo.New(t, map[string]string{
		"SKILL.md": "---\nname: picked-skill\ndescription: Picked from search\n---\nBody\n",
	})
	h.registry = &fakeRegistry{entries: []registry.Entry{
		{Name: "picked-skill", Source: repoURL, Description: "Picked from search", Stars: 50, Curated: true},
	}}

	// Picker step 1: select the skill (index 0); step 2: select claude agent (index 0).
	step := 0
	h.picker.on = true
	h.picker.choose = func(prompt.Options) ([]int, error) {
		step++
		return []int{0}, nil
	}

	// Dry-run changes nothing.
	out, err := h.run(t, "search", "picked", "--install", "--dry-run")
	if err != nil {
		t.Fatalf("search --install --dry-run: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(h.claude, "picked-skill")); !os.IsNotExist(err) {
		t.Errorf("dry-run should not have created symlink")
	}

	// Real install links into claude.
	step = 0
	out, err = h.run(t, "search", "picked", "--install")
	if err != nil {
		t.Fatalf("search --install: %v\n%s", err, out)
	}
	if _, err := os.Readlink(filepath.Join(h.claude, "picked-skill")); err != nil {
		t.Errorf("installed skill symlink missing: %v", err)
	}
}

func TestSearchInstallFlagValidation(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{entries: []registry.Entry{{Name: "alpha", Source: "owner/alpha", Description: "A skill"}}}

	if _, err := h.run(t, "search", "alpha", "--dry-run"); err == nil {
		t.Fatal("search --dry-run without --install: want error, got nil")
	}
	if _, err := h.run(t, "search", "alpha", "--install", "--json"); err == nil {
		t.Fatal("search --install --json: want mutual exclusion error, got nil")
	}
	// Non-interactive --install errors cleanly.
	if _, err := h.run(t, "search", "alpha", "--install"); err == nil {
		t.Fatal("non-interactive search --install: want error, got nil")
	}
}

func TestSearchPropagatesRegistryError(t *testing.T) {
	h := newHarness(t)
	acceptDisclaimer(t, h)
	h.registry = &fakeRegistry{err: errors.New("network unreachable")}

	_, err := h.run(t, "search", "anything")
	if err == nil {
		t.Fatal("search: want an error, got nil")
	}
}
