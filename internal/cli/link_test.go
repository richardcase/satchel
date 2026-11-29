package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richardcase/satchel/internal/prompt"
	"github.com/richardcase/satchel/internal/testrepo"
)

// installIntoClaudeOnly is the situation the command exists for: a skill
// installed when only one agent was on the machine.
func installIntoClaudeOnly(t *testing.T, h *harness) string {
	t.Helper()

	url, sha := testrepo.New(t, map[string]string{"SKILL.md": skillMD})
	if out, err := h.run(t, "install", url, "-a", "claude"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	return sha
}

// linkTargets reads the agents a receipt records, which is the removal
// contract and so the only thing worth asserting about a link.
func linkTargets(t *testing.T, h *harness, name string) []string {
	t.Helper()

	links, ok := h.receipts(t)[name]["links"].([]any)
	if !ok {
		t.Fatalf("receipt %s has no links", name)
	}
	out := make([]string, 0, len(links))
	for _, l := range links {
		out = append(out, l.(map[string]any)["target"].(string))
	}
	return out
}

func TestLinkAddsAnInstalledSkillToASecondAgent(t *testing.T) {
	h := newHarness(t)
	sha := installIntoClaudeOnly(t, h)

	if _, err := os.Lstat(filepath.Join(h.codex, "demo-skill")); err == nil {
		t.Fatal("codex already has the skill, so this test proves nothing")
	}

	out, err := h.run(t, "link", "demo-skill", "-a", "codex")
	if err != nil {
		t.Fatalf("link: %v\n%s", err, out)
	}
	if !strings.Contains(out, "linked demo-skill into codex") {
		t.Errorf("output = %q, want it to name the skill and the agent", out)
	}

	dest, err := os.Readlink(filepath.Join(h.codex, "demo-skill"))
	if err != nil {
		t.Fatalf("codex link missing: %v", err)
	}
	if !strings.Contains(dest, sha) {
		t.Errorf("codex link target = %q, want the revision the receipt already had", dest)
	}

	// Both agents point at one revision directory: linking adds a link, it does
	// not fetch a second copy.
	claudeDest, err := os.Readlink(filepath.Join(h.claude, "demo-skill"))
	if err != nil {
		t.Fatalf("claude link missing: %v", err)
	}
	if claudeDest != dest {
		t.Errorf("claude points at %q and codex at %q, want one revision", claudeDest, dest)
	}

	if got := linkTargets(t, h, "demo-skill"); len(got) != 2 {
		t.Errorf("links = %v, want claude and codex", got)
	}

	listed, err := h.run(t, "list")
	if err != nil {
		t.Fatalf("list: %v\n%s", err, listed)
	}
	if !strings.Contains(listed, "claude") || !strings.Contains(listed, "codex") {
		t.Errorf("list = %q, want both agents", listed)
	}
}

// The issue asks for link and remove -a to be symmetric. Doing one then the
// other has to leave the receipt exactly where it started.
func TestLinkThenRemoveFromThatAgentIsSymmetric(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)
	before := linkTargets(t, h, "demo-skill")

	if out, err := h.run(t, "link", "demo-skill", "-a", "codex"); err != nil {
		t.Fatalf("link: %v\n%s", err, out)
	}
	if out, err := h.run(t, "remove", "demo-skill", "-a", "codex"); err != nil {
		t.Fatalf("remove: %v\n%s", err, out)
	}

	if got := linkTargets(t, h, "demo-skill"); len(got) != len(before) || got[0] != before[0] {
		t.Errorf("links = %v, want back to %v", got, before)
	}
	if _, err := os.Lstat(filepath.Join(h.codex, "demo-skill")); !os.IsNotExist(err) {
		t.Errorf("codex link still there (%v), want it gone", err)
	}

	// And removing the last link still forgets the receipt, which is the half
	// of the contract linking must not have disturbed.
	if out, err := h.run(t, "remove", "demo-skill", "-a", "claude"); err != nil {
		t.Fatalf("remove: %v\n%s", err, out)
	}
	if _, ok := h.receipts(t)["demo-skill"]; ok {
		t.Error("receipt survived the removal of its last link, want it forgotten")
	}
}

// No -a means every present agent, the same default remove and install use.
//
// It exits 0 even though one of those agents already had the skill: every
// receipt has at least one link, so counting the default set's existing links
// as skipped work would make this form exit 2 every time it was used.
func TestLinkWithNoAgentFansOutToEveryPresentAgent(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	code, out := exitCode(t, "link", "demo-skill")
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitOK, out)
	}
	if got := linkTargets(t, h, "demo-skill"); len(got) != 2 {
		t.Errorf("links = %v, want both present agents", got)
	}
	if _, err := os.Readlink(filepath.Join(h.codex, "demo-skill")); err != nil {
		t.Errorf("codex link missing: %v", err)
	}
	// The success line must name only the agent the plan actually touched.
	// Naming claude too, which already had it, would be a lie no one asked
	// for, since the default set folds an already-satisfied agent in
	// silently rather than reporting it.
	if !strings.Contains(out, "linked demo-skill into codex") {
		t.Errorf("output = %q, want the success line to name only codex", out)
	}
	if strings.Contains(out, "linked demo-skill into claude") ||
		strings.Contains(out, "linked demo-skill into codex, claude") ||
		strings.Contains(out, "linked demo-skill into claude, codex") {
		t.Errorf("output = %q, want claude left out of the success line: it was not touched", out)
	}
}

// Nothing was done and the message says why, which is exit 1 rather than a
// partial result.
func TestLinkIntoAnAgentThatAlreadyHasItDoesNothing(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	code, out := exitCode(t, "link", "demo-skill", "-a", "claude")
	if code != ExitError {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitError, out)
	}
	if !strings.Contains(out, "already linked into claude") {
		t.Errorf("output = %q, want it to say which agent already has it", out)
	}
}

// Half the work is still work: the new link is made, the one that was already
// there is reported, and the code says the difference.
func TestLinkDoesTheRestWhenOneAgentAlreadyHasIt(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	code, out := exitCode(t, "link", "demo-skill", "-a", "claude,codex")
	if code != ExitPartial {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitPartial, out)
	}
	if !strings.Contains(out, "already linked into claude") {
		t.Errorf("output = %q, want the agent that was skipped named", out)
	}
	if _, err := os.Readlink(filepath.Join(h.codex, "demo-skill")); err != nil {
		t.Errorf("codex link missing: %v, want the rest of the work done", err)
	}
	// The two lines must not contradict each other: claude is "already
	// linked" and must not also appear in "linked into", or the output
	// claims to have done work it did not do.
	if !strings.Contains(out, "linked demo-skill into codex") {
		t.Errorf("output = %q, want the success line to name only the agent actually touched", out)
	}
	if strings.Contains(out, "linked demo-skill into claude") ||
		strings.Contains(out, "linked demo-skill into codex, claude") ||
		strings.Contains(out, "linked demo-skill into claude, codex") {
		t.Errorf("output = %q, want claude left out of the success line: it was already linked, not touched", out)
	}
}

func TestLinkDryRunChangesNothing(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	out, err := h.run(t, "link", "demo-skill", "-a", "codex", "--dry-run")
	if err != nil {
		t.Fatalf("link --dry-run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "link") || !strings.Contains(out, "record") {
		t.Errorf("output = %q, want the Link and Record ops", out)
	}
	if _, err := os.Lstat(filepath.Join(h.codex, "demo-skill")); !os.IsNotExist(err) {
		t.Errorf("codex link exists (%v) after a dry run", err)
	}
	if got := linkTargets(t, h, "demo-skill"); len(got) != 1 {
		t.Errorf("links = %v, want the receipt untouched", got)
	}
}

// The argument is classified by asking the receipts, so a name that is neither
// installed nor a path has to name both readings.
func TestLinkReportsAnArgumentThatIsNeitherASkillNorAPath(t *testing.T) {
	h := newHarness(t)

	out, err := h.run(t, "link", "no-such-skill")
	if err == nil {
		t.Fatalf("link: nil error, want a refusal\n%s", out)
	}
	for _, want := range []string{"no-such-skill", "not installed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to mention %q", err, want)
		}
	}
}

// --skill, --all and --as belong to the path form. A receipt's name is the
// same in every agent, so there is nothing for --as to rename.
func TestLinkRejectsPathFormFlagsOnAnInstalledSkill(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	for _, flag := range [][]string{{"--as", "other"}, {"--all"}, {"--skill", "demo-skill"}} {
		t.Run(flag[0], func(t *testing.T) {
			args := append([]string{"link", "demo-skill", "-a", "codex"}, flag...)
			out, err := h.run(t, args...)
			if err == nil {
				t.Fatalf("link %v: nil error, want a refusal\n%s", flag, out)
			}
			if !strings.Contains(err.Error(), flag[0]) {
				t.Errorf("error = %v, want it to name %s", err, flag[0])
			}
		})
	}
}

// The path form is reached by every argument that is not an installed skill,
// so the dispatch must not have moved it. local_test.go covers the behaviour;
// this covers the fork.
func TestLinkStillTakesAPathWhenAnInstalledSkillSharesTheDirectoryName(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	dir := filepath.Join(t.TempDir(), "demo-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	local := "---\nname: local-demo\ndescription: A local demo\n---\n\nBody.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(local), 0o644); err != nil {
		t.Fatal(err)
	}

	// "./…/demo-skill" is a path even though "demo-skill" is an installed name.
	out, err := h.run(t, "link", dir, "-a", "codex")
	if err != nil {
		t.Fatalf("link path: %v\n%s", err, out)
	}
	if _, ok := h.receipts(t)["local-demo"]; !ok {
		t.Errorf("receipts = %v, want the path form to have installed local-demo", h.receipts(t))
	}
}

// A partial result is a note rather than a failure, so it must not be mistaken
// for one by anything that inspects the error.
func TestLinkPartialResultIsAPartialError(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	_, err := h.run(t, "link", "demo-skill", "-a", "claude,codex")
	var partial *PartialError
	if !errors.As(err, &partial) {
		t.Errorf("error is %T (%v), want a PartialError so the run exits %d", err, err, ExitPartial)
	}
}

// addAgent appends a [[target]] entry to the harness's config.toml and returns
// its skills directory. The parent directory is not created unless the caller
// needs the agent to count as "present", matching how `-a gemini` works even
// before ~/.gemini exists.
func addAgent(t *testing.T, h *harness, name string) string {
	t.Helper()
	dir := filepath.Join(h.agents, "."+name, "skills")
	cfgPath := os.Getenv("SATCHEL_CONFIG")
	blob, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := "\n[[target]]\nname = \"" + name + "\"\ndir = \"" + dir + "\"\n"
	if err := os.WriteFile(cfgPath, append(blob, []byte(entry)...), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLinkAllLinksEveryInstalledSkillIntoNewAgents(t *testing.T) {
	h := newHarness(t)
	gemini := addAgent(t, h, "gemini")
	antigravity := addAgent(t, h, "antigravity")

	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\ndescription: A\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\ndescription: B\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude,codex"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude,codex"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	localDir := filepath.Join(t.TempDir(), "local-one")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "SKILL.md"), []byte("---\nname: local-one\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := h.run(t, "link", localDir, "-a", "claude"); err != nil {
		t.Fatalf("link local: %v\n%s", err, out)
	}

	code, out := exitCode(t, "link", "--all", "-a", "gemini,antigravity")
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitOK, out)
	}

	for _, name := range []string{"alpha", "beta", "local-one"} {
		for _, dir := range []string{gemini, antigravity} {
			if _, err := os.Readlink(filepath.Join(dir, name)); err != nil {
				t.Errorf("expected symlink %s in %s: %v", name, dir, err)
			}
		}
		if !strings.Contains(out, "linked "+name+" into gemini, antigravity") {
			t.Errorf("output missing success line for %s:\n%s", name, out)
		}
	}
}

func TestLinkAllIsIdempotentWhenSomeOrAllSkillsAlreadyHaveAgent(t *testing.T) {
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

	// First pass: alpha already has gemini, beta gets it -> exits 0.
	code, out := exitCode(t, "link", "--all", "-a", "gemini")
	if code != ExitOK {
		t.Fatalf("first link --all exit = %d, want %d\n%s", code, ExitOK, out)
	}
	if !strings.Contains(out, "alpha is already linked into gemini") {
		t.Errorf("output = %q, want alpha reported as already linked", out)
	}
	if !strings.Contains(out, "linked beta into gemini") {
		t.Errorf("output = %q, want beta linked into gemini", out)
	}
	if _, err := os.Readlink(filepath.Join(gemini, "beta")); err != nil {
		t.Errorf("beta link missing in gemini: %v", err)
	}

	// Second pass: both already have gemini -> still exits 0.
	code, out = exitCode(t, "link", "--all", "-a", "gemini")
	if code != ExitOK {
		t.Fatalf("second link --all exit = %d, want %d\n%s", code, ExitOK, out)
	}
	if !strings.Contains(out, "alpha is already linked into gemini") || !strings.Contains(out, "beta is already linked into gemini") {
		t.Errorf("second pass output = %q, want both reported already linked", out)
	}
}

func TestLinkMultipleNamedSkillsAndPartialFailure(t *testing.T) {
	h := newHarness(t)
	gemini := addAgent(t, h, "gemini")

	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	// Duplicate name is deduplicated; unknown skill causes partial exit 2.
	code, out := exitCode(t, "link", "alpha", "alpha", "missing-skill", "-a", "gemini")
	if code != ExitPartial {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitPartial, out)
	}
	if _, err := os.Readlink(filepath.Join(gemini, "alpha")); err != nil {
		t.Errorf("alpha should have been linked into gemini: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(gemini, "beta")); !os.IsNotExist(err) {
		t.Errorf("beta was not named and should not be linked")
	}
	if !strings.Contains(out, "skipped missing-skill:") {
		t.Errorf("output = %q, want skipped line for missing-skill", out)
	}
}

func TestLinkByTagFiltersInstalledSkills(t *testing.T) {
	h := newHarness(t)
	gemini := addAgent(t, h, "gemini")

	url, _ := testrepo.New(t, map[string]string{
		"a/SKILL.md": "---\nname: a\ndescription: A\n---\n",
		"b/SKILL.md": "---\nname: b\ndescription: B\n---\n",
	})
	if out, err := h.run(t, "sync", writeManifest(t,
		"version = 1\n\n"+
			"[[skill]]\nname = 'a'\nsource = '"+url+"'\nsubpath = 'a'\nagents = ['claude']\ntags = ['frontend']\n\n"+
			"[[skill]]\nname = 'b'\nsource = '"+url+"'\nsubpath = 'b'\nagents = ['claude']\ntags = ['backend']\n")); err != nil {
		t.Fatalf("sync: %v\n%s", err, out)
	}

	out, err := h.run(t, "link", "--tag", "frontend", "-a", "gemini")
	if err != nil {
		t.Fatalf("link --tag frontend: %v\n%s", err, out)
	}
	if _, err := os.Readlink(filepath.Join(gemini, "a")); err != nil {
		t.Errorf("a should be linked into gemini: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(gemini, "b")); !os.IsNotExist(err) {
		t.Errorf("b does not carry tag frontend and should not be linked")
	}

	// Unmatched tag fails clearly.
	if _, err := h.run(t, "link", "--tag", "nonexistent", "-a", "gemini"); err == nil {
		t.Fatal("link --tag nonexistent succeeded, want an error")
	}

	// Combining --tag with an explicit skill name is rejected.
	if _, err := h.run(t, "link", "a", "--tag", "frontend", "-a", "gemini"); err == nil {
		t.Fatal("link a --tag frontend succeeded, want a refusal")
	}
}

func TestLinkInteractiveWithNoArgsPicksSkillsAndAgents(t *testing.T) {
	h := newHarness(t)
	gemini := addAgent(t, h, "gemini")

	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude,codex"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	var prompts []prompt.Options
	h.picker.on = true
	h.picker.choose = func(opts prompt.Options) ([]int, error) {
		prompts = append(prompts, opts)
		if len(prompts) == 1 {
			return []int{0, 1}, nil // alpha and beta
		}
		return []int{2}, nil // gemini
	}

	out, err := h.run(t, "link")
	if err != nil {
		t.Fatalf("link interactive: %v\n%s", err, out)
	}
	if len(prompts) != 2 {
		t.Fatalf("picker called %d times, want 2 (skills then agents)", len(prompts))
	}
	// Agent picker should annotate claude as (already linked) and codex as (1/2 linked).
	agentItems := prompts[1].Items
	if !strings.Contains(agentItems[0].Label, "(already linked)") {
		t.Errorf("claude item = %q, want (already linked)", agentItems[0].Label)
	}
	if !strings.Contains(agentItems[1].Label, "(1/2 linked)") {
		t.Errorf("codex item = %q, want (1/2 linked)", agentItems[1].Label)
	}
	if _, err := os.Readlink(filepath.Join(gemini, "alpha")); err != nil {
		t.Errorf("alpha not linked into gemini: %v", err)
	}
	if _, err := os.Readlink(filepath.Join(gemini, "beta")); err != nil {
		t.Errorf("beta not linked into gemini: %v", err)
	}
}

func TestLinkWithNoArgsNonInteractiveRefuses(t *testing.T) {
	h := newHarness(t)
	installIntoClaudeOnly(t, h)

	out, err := h.run(t, "link")
	if err == nil {
		t.Fatalf("link with no args non-interactive succeeded\n%s", out)
	}
	if !strings.Contains(err.Error(), "--all") {
		t.Errorf("error = %v, want it to mention --all", err)
	}
}

func TestLinkDryRunBatchChangesNothing(t *testing.T) {
	h := newHarness(t)
	gemini := addAgent(t, h, "gemini")

	urlA, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: alpha\n---\n"})
	urlB, _ := testrepo.New(t, map[string]string{"SKILL.md": "---\nname: beta\n---\n"})
	if out, err := h.run(t, "install", urlA, "-a", "claude"); err != nil {
		t.Fatalf("install alpha: %v\n%s", err, out)
	}
	if out, err := h.run(t, "install", urlB, "-a", "claude"); err != nil {
		t.Fatalf("install beta: %v\n%s", err, out)
	}

	out, err := h.run(t, "link", "--all", "-a", "gemini", "--dry-run")
	if err != nil {
		t.Fatalf("link --all --dry-run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "link") || !strings.Contains(out, "record") {
		t.Errorf("output = %q, want link and record ops", out)
	}
	for _, name := range []string{"alpha", "beta"} {
		if _, err := os.Lstat(filepath.Join(gemini, name)); !os.IsNotExist(err) {
			t.Errorf("%s should not exist after --dry-run", name)
		}
		if got := linkTargets(t, h, name); len(got) != 1 {
			t.Errorf("%s links = %v, want receipt untouched after --dry-run", name, got)
		}
	}
}

func TestLinkEmitsAdvisoryAgentWarningsForUndeclaredAgents(t *testing.T) {
	h := newHarness(t)
	addAgent(t, h, "gemini")

	url, _ := testrepo.New(t, map[string]string{
		"SKILL.md": "---\nname: claude-only\ndescription: Written for claude\nagents: [claude]\n---\n",
	})
	if out, err := h.run(t, "install", url, "-a", "claude"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}

	// Single-skill dry-run prints warning and leaves disk alone.
	dryOut, err := h.run(t, "link", "claude-only", "-a", "gemini", "--dry-run")
	if err != nil {
		t.Fatalf("link --dry-run: %v\n%s", err, dryOut)
	}
	if !strings.Contains(dryOut, "warning: claude-only declares agents: claude, which does not include gemini") {
		t.Errorf("dry-run output = %q, want advisory agent warning", dryOut)
	}

	// Real single-skill link still succeeds and prints warning.
	out, err := h.run(t, "link", "claude-only", "-a", "gemini")
	if err != nil {
		t.Fatalf("link: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warning: claude-only declares agents: claude, which does not include gemini") {
		t.Errorf("output = %q, want advisory agent warning", out)
	}
	if !strings.Contains(out, "linked claude-only into gemini") {
		t.Errorf("output = %q, want skill still linked despite warning", out)
	}

	// Bulk link into codex also emits the warning for codex (and not gemini, which already had it).
	bulkOut, err := h.run(t, "link", "--all", "-a", "codex,gemini")
	if err != nil {
		t.Fatalf("link --all: %v\n%s", err, bulkOut)
	}
	if !strings.Contains(bulkOut, "which does not include codex") {
		t.Errorf("bulk output = %q, want warning for newly linked codex", bulkOut)
	}
	if strings.Contains(bulkOut, "which does not include gemini") {
		t.Errorf("bulk output = %q, must not re-warn for already-linked gemini", bulkOut)
	}
}
