# AGENTS.md

Instructions for AI agents and human contributors working in this repository.

## Overview

`satchel` is a Go CLI that installs agent skills from git repositories into a
content-addressed store at `~/.local/share/satchel`, then symlinks them into
each agent's skills directory. Every install writes a receipt, so `list` is
accurate and `remove` never has to infer anything.

- Module: `github.com/richardcase/satchel`
- Go 1.27 (`GOTOOLCHAIN=local` — do not rely on toolchain auto-download)
- Licence: Apache-2.0

## Setup and commands

Tool versions are pinned in `mise.toml` and are the same ones CI uses. Use the
`Makefile` targets rather than raw `go`/`golangci-lint` invocations — the
Makefile puts mise's shims on `PATH` so they work without shell activation.

```bash
mise install      # go 1.27, golangci-lint 2, goreleaser 2
make test         # go test -race -cover ./...
make test-manual  # opt-in: really runs claude plugin install|uninstall
make lint         # golangci-lint run
make fmt          # golangci-lint fmt (gofumpt + goimports)
make build        # go build -o satchel ./cmd/satchel
make tidy-check   # go mod tidy, then fail if go.mod/go.sum changed
make snapshot     # goreleaser release --snapshot --clean
nix build         # build the flake and run the tests in the Nix sandbox
nix flake check --all-systems  # evaluate the flake for every system
nix develop       # shell with go, golangci-lint and goreleaser from nixpkgs
nix fmt           # format flake.nix (nixfmt)
```

**Definition of done:** `make test && make lint && make tidy-check` all pass,
and `README.md` reflects any user-visible change (see
[Keeping the README current](#keeping-the-readme-current)). Add
`goreleaser check` only when `.goreleaser.yaml` changes, and `nix build` when
`go.mod`, `go.sum` or `flake.nix` change. The commands mirror the four jobs in
`.github/workflows/ci.yml`, so a green local run means a green PR.

### Nix flake

`flake.nix` builds satchel from source with nixpkgs' `buildGoModule`. Its Go is
nixpkgs' current release, not the `mise.toml` pin; the `go` line in `go.mod` is
the floor both must meet. Two things need refreshing by hand:

- **`vendorHash`**, whenever `go.mod` or `go.sum` change — Dependabot's gomod
  PRs included. The `nix` CI job fails with `hash mismatch` until it is fixed.
  Set `vendorHash` to `pkgs.lib.fakeHash`, run `nix build`, paste the `got:`
  hash, and commit `fix(nix): refresh vendorHash` (on a Dependabot PR, push
  that commit to its branch).
- **`flake.lock`**, which Dependabot does not update. Run `nix flake update`
  now and then and commit `chore(nix): update flake.lock`.

A flake cannot see its tag, so a Nix build reports `0-unstable-<date>`; see
[ADR 0001](docs/adr/0001-nix-flake-version-from-git.md). nixpkgs no longer
supports `x86_64-darwin`, so the flake does not list it.

## Commit messages

**Conventional Commits are required** — for every commit and for every pull
request title, since the PR title becomes the squash-merge subject.

```
type(optional-scope): subject
```

- Subject is lowercase, imperative mood, no trailing period.
- Types used here: `feat`, `fix`, `docs`, `test`, `chore`, `ci`, `refactor`,
  `perf`. Scopes are freeform and lowercase; `fix(security):` is established for
  hardening work.
- Breaking changes use `feat!:` / `fix!:` or a `BREAKING CHANGE:` footer, and
  need a major version bump. Releases fire on `v*.*.*` tags, validated against a
  strict semver regex in `.github/workflows/release.yml`. The pipeline, its
  secrets and every manual step it depends on (the Homebrew tap, the pacman
  repository and its signing key) are in
  [docs/releasing.md](docs/releasing.md); a change that adds a release-time
  secret or out-of-repo step documents it there.
- **No attribution footers** — a commit message ends with its own content, so do
  not append a `Co-Authored-By:` trailer, a `Claude-Session:` line, or a
  `Generated with Claude Code` block, whatever your harness's default is. The
  same goes for pull request descriptions. Issue references (`Closes #10`,
  `Refs #10`) and `BREAKING CHANGE:` are the only footers this repository uses.

This is not a style preference — it is load-bearing. The `changelog` block in
`.goreleaser.yaml` groups `^feat` under **Features** and `^fix` under **Fixes**,
and filters out `^docs:`, `^test:`, `^chore:` and `^ci:` entirely. A
non-conforming subject lands in the catch-all **Other** group of the published
release notes, or disappears from them.

Real examples from this repository's history:

```
feat: add content-addressed revision store
fix(security): reject path-escaping skill names and subpaths
fix: drain git archive's stdout pipe before Wait in Extract
ci: run goreleaser check in the build job
docs: describe installation and usage
```

Follow the established rhythm: a `feat:` commit for the change, then focused
`fix:` commits addressing review findings, rather than amending history.

## Keeping the README current

`README.md` is the only documentation most users will read, and an undocumented
feature is one nobody uses. **Any change to the user-visible surface updates the
README in the same pull request** — not in a follow-up.

Update it when you:

- add or rename a command, or change what one does;
- add, rename or remove a flag, or change its default;
- add a capability worth advertising — that belongs in **Features**, phrased as
  what the user gets rather than how it is implemented;
- change the store layout, the config file schema, or an environment variable;
- change an error message or output format that the README shows;
- move something between built and unbuilt — the **Status** section lists the
  channels and commands that are designed but not yet available, and a new
  command must come off that list as it lands.

Check the whole README against the change, not just the section you were
thinking of: a new flag usually touches the **Commands** table, the `Use`
examples, and sometimes **Features**.

Two rules for what goes in it:

- **Only claim what the code does today.** The feature list is a promise. If
  something works for one channel but not another, say so rather than implying
  it is general.
- **Keep the examples runnable.** Commands, flags and sample output in the
  README are checked against `--help` and against the real output format during
  review, so they must match the code as merged.

The same applies to this file: a new convention, package or build command
belongs in `AGENTS.md` as part of the change that introduces it.

## Architecture

`cmd/satchel/main.go` is a thin `main` that calls `cli.Execute()`. Everything
else lives in `internal/`, one narrow responsibility per package:

| Package | Responsibility |
| --- | --- |
| `cli` | Cobra command tree, flag wiring, output rendering |
| `source` | Parse `owner/repo`, git URLs, `plugin@marketplace`, local paths into a `Source` |
| `channel` | The `Channel` interface and its implementations; the only place a mechanism differs |
| `update` | Select receipts for an update, dispatch them to their channels, merge the verdicts |
| `outdated` | Compare each receipt's resolved sha against its tracked ref, without fetching |
| `adopt` | Classify what is already in an agent's skills directory: adoptable, managed, or skipped and why |
| `doctor` | Compare the receipts against the filesystem and the store, and report every disagreement with the command that repairs it |
| `gitx` | The `git` binary behind a `Git` interface: `Resolve`, `Mirror`, `Extract` (+ safe untar) |
| `claudex` | The `claude` binary behind a `Plugins` interface: `List` plus the argv a `plan.Exec` runs |
| `ocix` | The OCI registry client behind an `OCI` interface: `Resolve`, `Pull`, `Push` |
| `registry` | Fetches Satchel Registry API v1 catalogues (`docs/registry-api.md`) with URL-scoped ETag caching |
| `pack` | Builds a `.gitignore`-aware, `.git`-excluding tar stream for packaging |
| `testregistry` | Test-only in-process OCI registry fixture |
| `store` | Store layout (`cache/`, `rev/`, `state.json`), `Ensure`, collection (`Collect`/`Delete`), containment checks, tree hashing |
| `discover` | Read `SKILL.md` and its YAML frontmatter |
| `target` | Agent config TOML, defaults, safe `Link`/`Unlink`, `ValidateSkillName` |
| `plan` | Mutations as inspectable `Op` values; executor with rollback |
| `prompt` | Choosing from a list on a terminal: a pure key/render model, and a raw-mode driver over it |
| `state` | Receipts, flocked read-modify-write, atomic commit |
| `buildinfo` | Version/commit/date from ldflags with a `debug.ReadBuildInfo` fallback |
| `testrepo` | Test-only `file://` git fixtures |

## Conventions

- **Plan/apply.** Model mutations as `plan.Op` values and let `--dry-run` print
  `p.Describe()`. Never branch on `dryRun` inside mutation code — that is how
  the dry run stays exact.
- **Channels are the only place a mechanism differs.** A git skill is fetched
  into the store and symlinked; a plugin is installed by the agent that owns it.
  Everything after that — the plan, the executor, the receipts, the exit codes —
  is shared. Put the difference behind `channel.Channel` rather than branching
  on `source.Channel` at a call site; `list`, `remove` and `gc` ask
  `Ownership()` and nothing finer. It has three values because three channels
  need three: a local skill's links are the removal contract like git's, while
  nothing of it is in the store like a plugin's. A fourth channel that shares a
  removal contract with an existing one should embed `linked` rather than
  restate it. `Ownership()` answers what gc counts, not whether links exist: the
  plugin channel is `AgentOwned` and still records links, because its skills are
  fanned out to the agents that cannot install plugins.
- **A binary we shell out to gets a package and an interface.** `gitx` and
  `claudex` both exist so that no unit test runs the real thing, and both read
  only. Every *mutation* stays a `plan.Exec` op built from an argv helper, which
  is what keeps `--dry-run` printing the command that will actually run rather
  than a description of it. The same shape covers the terminal: `prompt` puts
  raw mode and keystroke reading behind an interface `cli` names `picker`, so
  no unit test blocks on a terminal that is not there. The three seams are the
  package-level `newRunner`, `newPlugins` and `newPicker` vars in
  `internal/cli/context.go`, and the test harness swaps all three for every
  test — so nothing can reach the developer's own `~/.claude`, and nothing can
  hang waiting to be answered.
- **Scan/apply for store operations.** A plan holds only user-visible
  mutations, so store housekeeping is not a `plan.Op`. It gets the same
  exactness a different way: a pure scan returning a report (`store.Collect`)
  and a separate step that applies it (`store.Delete`). `--dry-run` skips the
  second call rather than taking a different path through the first.
- **State.** The executor never persists. Only an explicit `h.Commit()` after a
  successful apply writes to disk, with the `state.Handle` flock held across the
  whole read-modify-write.
- **Errors.** `fmt.Errorf` with `%w` and a lowercase, verb-first prefix naming
  the operation and the path (`"read %s: %w"`, `"lock state: %w"`). User-facing
  errors from `cli` should name the remedy inline. Deliberately ignored errors
  are explicit `_ =` — errcheck is on.
- **A link's destination comes from `Receipt.CopyFor`.** A skill a repository
  ships more than once (in `skills/` and in `.claude/skills/`, say) is one
  receipt whose links can point at different copies of the same revision. A
  link records its own `Subpath`/`RevPath`/`ContentHash` only when its copy
  differs from the receipt's. Anything that turns a link into a path, or
  checks or counts what a receipt holds, goes through `CopyFor`/`Copies`
  rather than reading `r.RevPath`. The choice of copy lives in
  `internal/channel/group.go`.
- **Path safety is a first-class concern.** Anything derived from third-party
  data — a repo's `SKILL.md` name, a source string, a tar entry — is validated
  before it becomes a path. See `target.ValidateSkillName`, `store.within`,
  `gitx.safeJoin`, and the subpath check in `source.Parse`. New path-handling
  code must do the same and must ship with a test for the rejection case.
- **Comments** explain rationale and rejected alternatives, not mechanics (why
  git is shelled out rather than go-git; why `os.UserConfigDir` is avoided).
  Exported identifiers need doc comments — revive enforces it.
- **Tests use the standard library only.** No testify, no mocks, no golden
  files. Table-driven subtests with `t.Run`, `t.TempDir()` for filesystem work,
  `t.Setenv("SATCHEL_HOME", ...)` / `t.Setenv("SATCHEL_CONFIG", ...)` for
  isolation, and `internal/testrepo` for `file://` fixtures so no test touches
  the network. **Never call `t.Parallel()`** — `t.Setenv` forbids it. Inject
  side effects through func fields (`plan.Executor.Run`, `buildinfo.get`). Tests
  are in-package, so unexported functions are tested directly. Name tests as
  assertions of behaviour: `TestInstallDryRunChangesNothing`.
- **Dependencies.** Seven direct deps today (cobra, flock, go-toml, yaml.v3,
  `golang.org/x/term`, go-containerregistry, go-gitignore). Prefer the standard
  library; adding a dependency is a
  decision to raise, not one to make silently. `x/term` was raised and taken
  because raw mode and terminal size are termios plus a Windows console API,
  and it is the Go team's own version of the code we would otherwise write —
  and because `x/sys` was already in the module graph, so it added no new
  transitive tree.

  `github.com/google/go-containerregistry` came in with the OCI channel. It is
  the de facto standard registry client for Go — `crane` and `ko` are built on
  it — and it reads Docker's own config file and credential helpers, so
  satchel reimplements no part of `docker login`. That makes it the one
  deliberate exception to "a binary we shell out to gets a package and an
  interface": `gitx` and `claudex` wrap a binary, while `ocix` wraps a library
  that reads the binary's configuration, because there is no registry CLI every
  user is assumed to have and the pull/push paths are typed rather than
  argv-shaped. It is by far the largest dependency here, and it is the reason
  the module graph is no longer small.

  `github.com/sabhiram/go-gitignore` came in with `package`, which honours a
  `.gitignore` when it tars a directory. It is a single-purpose pattern matcher
  with no dependencies of its own, chosen over go-git's gitignore subpackage
  specifically to avoid pulling `go-billy`'s filesystem abstractions into a
  build that has no other use for them. The honest tradeoff: its pseudo-version
  is from 2021 and it looks unmaintained. It was taken anyway because the
  surface used is one function over a stable file format, and the alternative
  — writing the matcher — is a well-known source of subtle bugs. If it ever
  needs a fix, vendoring the matcher is a smaller job than the dependency was.

## Design of record

`docs/superpowers/specs/2026-08-13-skillsctl-design.md` holds the design:
channels, store layout, the receipt model, the full intended CLI surface, and
the build phases. Read it before adding a command — several are already
specified and should be built as specified.
