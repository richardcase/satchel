package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richardcase/satchel/internal/testrepo"
)

func TestRemoveAllFromOneAgentKeepsOtherAgentsAndReceipts(t *testing.T) {
	h := newHarness(t)
	gemini := addAgent(t, h, "gemini")

	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude,gemini"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	// alpha has gemini, beta does not -> unlinks alpha from gemini, reports beta
	// is not linked into gemini, and exits 0.
	code, out := exitCode(t, "remove", "--all", "-a", "gemini")
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitOK, out)
	}
	if !strings.Contains(out, "removed alpha") {
		t.Errorf("output = %q, want removed alpha", out)
	}
	if !strings.Contains(out, "beta is not linked into gemini") {
		t.Errorf("output = %q, want beta reported as not linked into gemini", out)
	}
	if _, err := os.Lstat(filepath.Join(gemini, "alpha")); !os.IsNotExist(err) {
		t.Errorf("alpha link in gemini should be gone")
	}
	if _, err := os.Readlink(filepath.Join(h.claude, "alpha")); err != nil {
		t.Errorf("alpha link in claude should remain: %v", err)
	}
	if got := linkTargets(t, h, "alpha"); len(got) != 1 || got[0] != "claude" {
		t.Errorf("alpha links = %v, want [claude]", got)
	}
}

func TestRemoveAllWithoutAgentRemovesEverything(t *testing.T) {
	h := newHarness(t)
	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude,codex"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude,codex"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	out, err := h.run(t, "remove", "--all")
	if err != nil {
		t.Fatalf("remove --all: %v\n%s", err, out)
	}
	if got := h.receipts(t); len(got) != 0 {
		t.Errorf("receipts = %v, want all forgotten", got)
	}
	for _, name := range []string{"alpha", "beta"} {
		for _, dir := range []string{h.claude, h.codex} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Errorf("%s in %s should be removed", name, dir)
			}
		}
	}
}

func TestRemoveByTagFiltersInstalledSkills(t *testing.T) {
	h := newHarness(t)
	url, _ := testrepo.New(t, map[string]string{
		"a/SKILL.md": "---\nname: a\ndescription: A\n---\n",
		"b/SKILL.md": "---\nname: b\ndescription: B\n---\n",
	})
	if out, err := h.run(t, "sync", writeManifest(t,
		"version = 1\n\n"+
			"[[skill]]\nname = 'a'\nsource = '"+url+"'\nsubpath = 'a'\nagents = ['claude', 'codex']\ntags = ['frontend']\n\n"+
			"[[skill]]\nname = 'b'\nsource = '"+url+"'\nsubpath = 'b'\nagents = ['claude', 'codex']\ntags = ['backend']\n")); err != nil {
		t.Fatalf("sync: %v\n%s", err, out)
	}

	out, err := h.run(t, "remove", "--tag", "frontend", "-a", "codex")
	if err != nil {
		t.Fatalf("remove --tag frontend -a codex: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(h.codex, "a")); !os.IsNotExist(err) {
		t.Errorf("a should be removed from codex")
	}
	if _, err := os.Readlink(filepath.Join(h.codex, "b")); err != nil {
		t.Errorf("b should still be linked into codex: %v", err)
	}

	// Unmatched tag refuses cleanly.
	if _, err := h.run(t, "remove", "--tag", "nope", "-a", "codex"); err == nil {
		t.Fatal("remove --tag nope succeeded, want error")
	}
	// Combining --tag or --all with explicit names refuses.
	if _, err := h.run(t, "remove", "a", "--tag", "frontend"); err == nil {
		t.Fatal("remove a --tag frontend succeeded, want refusal")
	}
	if _, err := h.run(t, "remove", "a", "--all"); err == nil {
		t.Fatal("remove a --all succeeded, want refusal")
	}
}

func TestRemoveMultipleNamedSkillsAndPartialFailure(t *testing.T) {
	h := newHarness(t)
	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude,codex"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude,codex"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	code, out := exitCode(t, "remove", "alpha", "alpha", "no-such-skill", "-a", "codex")
	if code != ExitPartial {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitPartial, out)
	}
	if _, err := os.Lstat(filepath.Join(h.codex, "alpha")); !os.IsNotExist(err) {
		t.Errorf("alpha should be removed from codex")
	}
	if _, err := os.Readlink(filepath.Join(h.codex, "beta")); err != nil {
		t.Errorf("beta was not named and should remain in codex: %v", err)
	}
	if !strings.Contains(out, "skipped no-such-skill:") {
		t.Errorf("output = %q, want skipped line for no-such-skill", out)
	}
}

func TestRemoveAllDryRunChangesNothing(t *testing.T) {
	h := newHarness(t)
	url, _ := testrepo.New(t, map[string]string{"SKILL.md": skillMD})
	if out, err := h.run(t, "install", url, "-a", "claude,codex"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}

	out, err := h.run(t, "remove", "--all", "-a", "codex", "--dry-run")
	if err != nil {
		t.Fatalf("remove --all --dry-run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "unlink") || !strings.Contains(out, "record") {
		t.Errorf("output = %q, want unlink and record ops", out)
	}
	if _, err := os.Readlink(filepath.Join(h.codex, "demo-skill")); err != nil {
		t.Errorf("dry-run removed codex link: %v", err)
	}
}

func TestRemoveWithNoArgsAndNoFlagsRefuses(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	out, err := h.run(t, "remove")
	if err == nil {
		t.Fatalf("remove with no args succeeded\n%s", out)
	}
	if !strings.Contains(err.Error(), "--all") {
		t.Errorf("error = %v, want it to mention --all", err)
	}
}
