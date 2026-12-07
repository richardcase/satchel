package channel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richardcase/satchel/internal/discover"
	"github.com/richardcase/satchel/internal/gitx"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/source"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/store"
	"github.com/richardcase/satchel/internal/target"
	"github.com/richardcase/satchel/internal/testrepo"
)

var (
	claudeT   = target.Target{Name: "claude", ProjectDir: ".claude/skills"}
	codexT    = target.Target{Name: "codex", ProjectDir: ".codex/skills"}
	openclawT = target.Target{Name: "openclaw", ProjectDir: ".openclaw/skills"}
)

func oneGroup(t *testing.T, skills ...discover.Skill) group {
	t.Helper()
	groups, err := groupSkills(skills, "repo")
	if err != nil {
		t.Fatalf("groupSkills: %v", err)
	}
	if len(groups) != 1 {
		t.Fatalf("groupSkills gave %d groups, want 1", len(groups))
	}
	return groups[0]
}

func TestGroupSkillsGathersCopiesSharingAName(t *testing.T) {
	groups, err := groupSkills([]discover.Skill{
		skill(".openclaw/skills/ponytail", "ponytail", ""),
		skill("skills/other", "other", ""),
		skill("skills/ponytail", "ponytail", ""),
	}, "repo")
	if err != nil {
		t.Fatalf("groupSkills: %v", err)
	}
	if got := strings.Join(names(groups), ","); got != "ponytail,other" {
		t.Fatalf("groups = %s, want ponytail,other", got)
	}
	if len(groups[0].copies) != 2 {
		t.Errorf("ponytail has %d copies, want 2", len(groups[0].copies))
	}
}

func TestCopyForChoosesEachAgentsCopy(t *testing.T) {
	g := oneGroup(t,
		skill(".claude/skills/x", "x", ""),
		skill(".openclaw/skills/x", "x", ""),
		skill("skills/x", "x", ""),
	)
	for _, tc := range []struct {
		name string
		t    target.Target
		want string
	}{
		{name: "an agent with its own copy gets it", t: claudeT, want: ".claude/skills/x"},
		{name: "an agent without one gets the skills/ copy", t: codexT, want: "skills/x"},
		{name: "an agent with no project dir gets the skills/ copy", t: target.Target{Name: "bare"}, want: "skills/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ok := g.copyFor(tc.t)
			if !ok || s.Rel != tc.want {
				t.Errorf("copyFor(%s) = %q, %v; want %q", tc.t.Name, s.Rel, ok, tc.want)
			}
		})
	}
}

func TestCopyForFallsBackToTheSoleNonAgentCopy(t *testing.T) {
	g := oneGroup(t, skill(".claude/skills/x", "x", ""), skill("x", "x", ""))
	if s, ok := g.copyFor(codexT); !ok || s.Rel != "x" {
		t.Errorf("copyFor(codex) = %q, %v; want the copy outside every hidden directory", s.Rel, ok)
	}
}

func TestCopyForUsesASoleCopyForEveryAgent(t *testing.T) {
	g := oneGroup(t, skill(".claude/skills/x", "x", ""))
	if s, ok := g.copyFor(codexT); !ok || s.Rel != ".claude/skills/x" {
		t.Errorf("copyFor(codex) = %q, %v; a skill with one copy installs it everywhere, as it always has", s.Rel, ok)
	}
}

func TestAssignRefusesAGroupWithNoCopyForATarget(t *testing.T) {
	g := oneGroup(t, skill(".claude/skills/x", "x", ""), skill(".openclaw/skills/x", "x", ""))

	if _, err := g.assign([]target.Target{claudeT, openclawT}); err != nil {
		t.Errorf("assign to the two agents with copies: %v", err)
	}
	_, err := g.assign([]target.Target{claudeT, codexT})
	if err == nil {
		t.Fatal("assign gave codex a copy that is not meant for it; want an error")
	}
	for _, want := range []string{"codex", ".claude/skills/x", ".openclaw/skills/x", "--skill <path>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to mention %q", err, want)
		}
	}
}

func TestAssignRefusesTwoDefaultCopies(t *testing.T) {
	g := oneGroup(t, skill("skills/a", "x", ""), skill("skills/b", "x", ""))
	if _, err := g.assign([]target.Target{claudeT}); err == nil {
		t.Error("assign chose between two copies in skills/ by guessing; want an error")
	}
}

func TestAssignPrefersTheDefaultAsThePrimaryCopy(t *testing.T) {
	g := oneGroup(t, skill(".claude/skills/x", "x", ""), skill("skills/x", "x", ""))
	p, err := g.assign([]target.Target{claudeT, codexT})
	if err != nil {
		t.Fatal(err)
	}
	if p.primary.Rel != "skills/x" {
		t.Errorf("primary = %q, want skills/x", p.primary.Rel)
	}
	if p, _ = g.assign([]target.Target{claudeT}); p.primary.Rel != ".claude/skills/x" {
		t.Errorf("primary for claude alone = %q, want the copy every link uses", p.primary.Rel)
	}
}

func TestGroupSkillsStillRejectsPathEscapingNames(t *testing.T) {
	if _, err := groupSkills([]discover.Skill{skill("skills/a", "../escape", "")}, "repo"); err == nil {
		t.Error("groupSkills accepted a name that escapes the skills directory")
	}
}

func TestSkillByPathPinsOneCopyForEveryAgent(t *testing.T) {
	all, err := groupSkills([]discover.Skill{
		skill(".openclaw/skills/ponytail", "ponytail", ""),
		skill("skills/ponytail", "ponytail", ""),
	}, "repo")
	if err != nil {
		t.Fatal(err)
	}
	picks, err := narrow(all, Request{Skills: []string{".openclaw/skills/ponytail"}, Targets: []target.Target{claudeT, codexT}})
	if err != nil {
		t.Fatalf("narrow: %v", err)
	}
	for _, tg := range []target.Target{claudeT, codexT} {
		if got := picks[0].skillFor(tg).Rel; got != ".openclaw/skills/ponytail" {
			t.Errorf("%s gets %q, want the copy --skill named", tg.Name, got)
		}
	}
	if picks[0].grouped {
		t.Error("a copy named by path must not record a group: there is nothing to choose again")
	}
}

func TestSkillByNameAndByPathForOneSkillIsRefused(t *testing.T) {
	all, err := groupSkills([]discover.Skill{
		skill(".claude/skills/x", "x", ""),
		skill("skills/x", "x", ""),
	}, "repo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pickSkills(all, []string{"x", ".claude/skills/x"}); err == nil {
		t.Error("pickSkills accepted one name asked for two ways; it can be linked only once")
	}
}

func TestAmbiguousListingShowsOneRowPerGroup(t *testing.T) {
	all, err := groupSkills([]discover.Skill{
		skill(".openclaw/skills/ponytail", "ponytail", ""),
		skill("skills/other", "other", ""),
		skill("skills/ponytail", "ponytail", ""),
	}, "repo")
	if err != nil {
		t.Fatal(err)
	}
	got := brief(all)
	if len(got) != 2 {
		t.Fatalf("brief = %+v, want one row per name", got)
	}
	for _, c := range got {
		if c.Name == "ponytail" && c.Subpath != "skills/ponytail" {
			t.Errorf("ponytail listed at %q, want its default copy", c.Subpath)
		}
	}
}

// ponytailFiles is the layout that prompted grouping: a canonical copy in
// skills/, and copies written for particular agents.
var ponytailFiles = map[string]string{
	"skills/ponytail/SKILL.md":           "---\nname: ponytail\n---\nDefault.\n",
	".claude/skills/ponytail/SKILL.md":   "---\nname: ponytail\n---\nFor claude.\n",
	".openclaw/skills/ponytail/SKILL.md": "---\nname: ponytail\n---\nFor openclaw.\n",
}

func agentsIn(t *testing.T) (claude, codex target.Target) {
	t.Helper()
	root := t.TempDir()
	claude, codex = claudeT, codexT
	claude.Dir = filepath.Join(root, "claude", "skills")
	codex.Dir = filepath.Join(root, "codex", "skills")
	return claude, codex
}

func linkDests(p plan.Plan) map[string]string {
	out := map[string]string{}
	for _, op := range p.Ops {
		switch o := op.(type) {
		case plan.Link:
			out[o.Target] = o.RevPath
		case plan.Relink:
			out[o.Target] = o.RevPath
		}
	}
	return out
}

func TestInstallLinksEachAgentToItsOwnCopy(t *testing.T) {
	f := newLocalFixture(t, ponytailFiles)
	claude, codex := agentsIn(t)
	req := f.request(f.dir)
	req.Targets = []target.Target{claude, codex}

	cands, warnings, err := f.ch.Prepare(context.Background(), req)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %+v, want ponytail once", cands)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "claude gets .claude/skills/ponytail") {
		t.Errorf("warnings = %q, want a note naming which copy each agent got", warnings)
	}

	p, receipts, _, err := f.ch.Install(req, cands)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	dests := linkDests(p)
	if want := filepath.Join(f.dir, ".claude", "skills", "ponytail"); dests["claude"] != want {
		t.Errorf("claude links to %s, want %s", dests["claude"], want)
	}
	if want := filepath.Join(f.dir, "skills", "ponytail"); dests["codex"] != want {
		t.Errorf("codex links to %s, want %s", dests["codex"], want)
	}

	r := receipts[0]
	if r.Group == nil || r.Group.Name != "ponytail" {
		t.Errorf("group = %+v, want ponytail recorded so an update can choose again", r.Group)
	}
	if r.Subpath != "skills/ponytail" {
		t.Errorf("receipt subpath = %q, want the default copy", r.Subpath)
	}
	for _, l := range r.Links {
		switch l.Target {
		case "codex":
			if l.RevPath != "" {
				t.Errorf("codex link records %q, want no override: it has the receipt's own copy", l.RevPath)
			}
		case "claude":
			if l.Subpath != ".claude/skills/ponytail" {
				t.Errorf("claude link subpath = %q, want .claude/skills/ponytail", l.Subpath)
			}
		}
	}
}

func TestPrepareNoLongerFailsOnSharedNames(t *testing.T) {
	url, _ := testrepo.New(t, ponytailFiles)
	src, err := source.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	c := NewGit(store.New(t.TempDir()), gitx.New())
	_, codex := agentsIn(t)

	cands, _, err := c.Prepare(context.Background(), Request{Source: src, Targets: []target.Target{codex}})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(cands) != 1 || cands[0].Subpath != "skills/ponytail" {
		t.Fatalf("candidates = %+v, want ponytail from skills/", cands)
	}
}

func TestInstallRefusesAgentsSharingADirWithDifferentCopies(t *testing.T) {
	f := newLocalFixture(t, ponytailFiles)
	claude, codex := agentsIn(t)
	codex.Dir = claude.Dir
	req := f.request(f.dir)
	req.Targets = []target.Target{claude, codex}

	cands, _, err := f.ch.Prepare(context.Background(), req)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, _, _, err := f.ch.Install(req, cands); err == nil {
		t.Error("Install put two copies behind one link; want an error")
	}
}

func TestLinkGivesANewAgentItsOwnCopy(t *testing.T) {
	f := newLocalFixture(t, ponytailFiles)
	claude, codex := agentsIn(t)
	req := f.request(f.dir)
	req.Targets = []target.Target{codex}

	cands, _, err := f.ch.Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, receipts, _, err := f.ch.Install(req, cands)
	if err != nil {
		t.Fatal(err)
	}

	p, skipped, err := f.ch.Link(receipts[0], []target.Target{claude})
	if err != nil || len(skipped) != 0 {
		t.Fatalf("Link: %v, skipped %v", err, skipped)
	}
	if want := filepath.Join(f.dir, ".claude", "skills", "ponytail"); linkDests(p)["claude"] != want {
		t.Errorf("claude links to %s, want its own copy %s", linkDests(p)["claude"], want)
	}
}

func TestLinkSkipsAnAgentTheGroupHasNoCopyFor(t *testing.T) {
	f := newLocalFixture(t, map[string]string{
		".claude/skills/x/SKILL.md":   "---\nname: x\n---\n",
		".openclaw/skills/x/SKILL.md": "---\nname: x\n---\n",
	})
	claude, codex := agentsIn(t)
	req := f.request(f.dir)
	req.Targets = []target.Target{claude}

	cands, _, err := f.ch.Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, receipts, _, err := f.ch.Install(req, cands)
	if err != nil {
		t.Fatal(err)
	}

	p, skipped, err := f.ch.Link(receipts[0], []target.Target{codex})
	if err != nil {
		t.Fatalf("Link: %v", err)
	}
	if !p.IsEmpty() || len(skipped) != 1 || !strings.Contains(skipped[0], "codex") {
		t.Errorf("plan %v, skipped %q; want codex skipped with a reason", p.Describe(), skipped)
	}
}

// groupedGitFixture installs the ponytail layout for claude and codex from a
// repository, returning the receipt the install would record.
func groupedGitFixture(t *testing.T, files map[string]string) (c *Git, r *state.Receipt, url string, targets []target.Target) {
	t.Helper()
	url, _ = testrepo.New(t, files)
	src, err := source.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	c = NewGit(store.New(t.TempDir()), gitx.New())
	claude, codex := agentsIn(t)
	targets = []target.Target{claude, codex}
	req := Request{Source: src, Targets: targets}

	cands, _, err := c.Prepare(context.Background(), req)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	_, receipts, _, err := c.Install(req, cands)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	return c, &receipts[0], url, targets
}

func applyRecord(t *testing.T, p plan.Plan) state.Receipt {
	t.Helper()
	for _, op := range p.Ops {
		if rec, ok := op.(plan.Record); ok {
			return rec.Receipt
		}
	}
	t.Fatalf("plan %v records no receipt", p.Describe())
	return state.Receipt{}
}

func TestUpdateRegroupsAgainstTheNewRevision(t *testing.T) {
	c, r, url, targets := groupedGitFixture(t, map[string]string{
		"skills/ponytail/SKILL.md":    "---\nname: ponytail\n---\nDefault.\n",
		".x/skills/ponytail/SKILL.md": "---\nname: ponytail\n---\nOther.\n",
	})
	for _, l := range r.Links {
		if l.RevPath != "" {
			t.Fatalf("fixture: %s has its own copy before claude's exists", l.Target)
		}
	}

	testrepo.Commit(t, testrepo.Dir(url), map[string]string{
		".claude/skills/ponytail/SKILL.md": "---\nname: ponytail\n---\nFor claude.\n",
	})
	verdicts, p, err := c.Update(context.Background(), []*state.Receipt{r}, UpdateOptions{Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	if verdicts[0].Status != StatusUpdated {
		t.Fatalf("verdict = %+v, want updated", verdicts[0])
	}
	if !strings.Contains(verdicts[0].Note, "claude now gets .claude/skills/ponytail") {
		t.Errorf("note = %q, want it to say claude moved to its own copy", verdicts[0].Note)
	}
	if got := linkDests(p)["claude"]; !strings.HasSuffix(got, filepath.Join(".claude", "skills", "ponytail")) {
		t.Errorf("claude relinks to %s, want its new copy", got)
	}
	if got := linkDests(p)["codex"]; !strings.HasSuffix(got, filepath.Join("skills", "ponytail")) || strings.Contains(got, ".claude") {
		t.Errorf("codex relinks to %s, want the default copy", got)
	}
}

func TestUpdateFallsBackWhenAnAgentCopyDisappears(t *testing.T) {
	c, r, url, targets := groupedGitFixture(t, ponytailFiles)
	if err := os.RemoveAll(filepath.Join(testrepo.Dir(url), ".claude")); err != nil {
		t.Fatal(err)
	}
	testrepo.Commit(t, testrepo.Dir(url), map[string]string{"skills/ponytail/SKILL.md": "---\nname: ponytail\n---\nDefault v2.\n"})

	_, p, err := c.Update(context.Background(), []*state.Receipt{r}, UpdateOptions{Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	updated := applyRecord(t, p)
	for _, l := range updated.Links {
		if l.RevPath != "" {
			t.Errorf("%s still has its own copy %s after it was deleted upstream", l.Target, l.Subpath)
		}
	}
}

func TestUpdateOfAnUngroupedReceiptIgnoresNewDuplicates(t *testing.T) {
	url, _ := testrepo.New(t, map[string]string{"skills/x/SKILL.md": "---\nname: x\n---\n"})
	src, err := source.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	c := NewGit(store.New(t.TempDir()), gitx.New())
	claude, _ := agentsIn(t)
	req := Request{Source: src, Targets: []target.Target{claude}}
	cands, _, err := c.Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, receipts, _, err := c.Install(req, cands)
	if err != nil {
		t.Fatal(err)
	}
	if receipts[0].Group != nil {
		t.Fatal("a skill with one copy recorded a group")
	}

	testrepo.Commit(t, testrepo.Dir(url), map[string]string{".claude/skills/x/SKILL.md": "---\nname: x\n---\n"})
	_, p, err := c.Update(context.Background(), []*state.Receipt{&receipts[0]}, UpdateOptions{Targets: []target.Target{claude}})
	if err != nil {
		t.Fatal(err)
	}
	if got := linkDests(p)["claude"]; strings.Contains(got, ".claude") {
		t.Errorf("claude relinked to %s; a receipt without a group keeps its subpath", got)
	}
}

func TestRollbackRestoresPerAgentCopies(t *testing.T) {
	c, r, url, targets := groupedGitFixture(t, ponytailFiles)
	testrepo.Commit(t, testrepo.Dir(url), map[string]string{"skills/ponytail/SKILL.md": "---\nname: ponytail\n---\nDefault v2.\n"})

	_, p, err := c.Update(context.Background(), []*state.Receipt{r}, UpdateOptions{Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	updated := applyRecord(t, p)

	rp, _, err := c.Rollback(context.Background(), updated, RollbackOptions{Targets: targets})
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	back := applyRecord(t, rp)
	if back.Resolved != r.Resolved {
		t.Errorf("rolled back to %s, want %s", back.Resolved, r.Resolved)
	}
	for _, l := range back.Links {
		if l.Target == "claude" && l.Subpath != ".claude/skills/ponytail" {
			t.Errorf("claude rolled back onto %q, want its own copy", l.Subpath)
		}
	}
}

func TestInspectReportsDirtyWhenAnyCopyWasEdited(t *testing.T) {
	_, r, _, _ := groupedGitFixture(t, ponytailFiles)
	var claudeCopy string
	for _, l := range r.Links {
		if l.Target == "claude" {
			claudeCopy = r.CopyFor(l).RevPath
		}
	}
	if claudeCopy == "" || claudeCopy == r.RevPath {
		t.Fatalf("fixture: claude has no copy of its own")
	}
	if err := os.Chmod(claudeCopy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeCopy, "extra.md"), []byte("edited"), 0o644); err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skip("revision directory is read-only")
		}
		t.Fatal(err)
	}

	dirty, _, err := inspect(r)
	if err != nil {
		t.Fatal(err)
	}
	if !dirty {
		t.Error("inspect missed an edit to an agent's own copy")
	}
}
