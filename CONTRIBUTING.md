# Contributing to berimbau

This file is for people who change the code. To use it, read [README.md](README.md).

## Tests

One command runs every check: gofmt, `go vet` for linux and darwin and
`go test -race` of the whole repo. It is the one the board runs.

```sh
BERIMBAU_WORKSPACE=$PWD sh .berimbau/checks/tests
```

`.github/workflows/ci.yml` runs three jobs on every pull request and on every
push to main:

- `tests`: that same check, on `ubuntu-24.04`. Darwin is vetted there but the
  tests do not run on macOS. The test against an ai-memory server is skipped,
  with no `ai-memory` on `PATH`.
- `release-check`: `scripts/release-check`, on `ubuntu-24.04`.
- `install-check`: `scripts/install-check`, on `ubuntu-24.04` and `macos-15`, so
  the install is tested on darwin.

The validate step waits for CI (`.berimbau/checks/ci-green`), and each run
spends GitHub Actions minutes.

The tests ignore the caller's `BERIMBAU_*` variables, so they give the same result
in a shell, inside an agent and inside a check. This runs the whole suite under the
variables of a real run to prove it:

```sh
go test -count=1 -v ./internal/testenv -args -hermetic
```

## Showing a change with the real binary

Every change also shows itself with the real binary:

```sh
scripts/verify
```

It builds the binary from the checkout and, with no flag, runs every scenario below
with `--runner none`, in temporary directories with their own `HOME`, config,
store and repository, so it also works inside an agent's environment. It uses no
network and no model, and prints every command it runs. `--scenario <name>` runs
only that one (repeat it for more), `--keep` leaves the temporary directory to
look at, and `--help` describes each. The scenarios:

- `agent-setup`: the trial and removal steps of `docs/agent-setup.md` leave no trace.
- `local`: a git-only repository, init picks the local platform, a card walks to done.
- `short-names`: `add` and `ok` on a board with a human gate, and the deprecated `approve` notice.
- `github`: the same walk with a stand-in origin and a fake `gh`, platform github.
- `store-switch`: a done card is gone after `[store] root` changes.
- `serve`: `serve --once` ticks two boards, `service` runs against a fake `systemctl`.
- `capacity`: two boards share the machine's `wip` (about 40 s, the slowest).
- `neighbour`: a board with no identity shows as an error and never touches the others.
- `boards-symlink`: a project listed twice through a symlink counts as one board.
- `watch-wakes`: `tick --watch --forever` wakes within 2 s of a new card.
- `lock-during-check`: `new` is not blocked while a tick waits for a check.
- `workspace-moved`: a card whose workspace was removed is prepared again.
- `install`: `install.sh` and `upgrade` against a local release, including a bad checksum.
- `stats`: `berimbau stats` counts a board's window and names the revert of an auto-merge.
- `back`: `berimbau back` stops a running agent and starts it again with the reason as its feedback.
- `lessons`: `berimbau lessons` groups the reasons of cards sent back and marks the group a check already quotes.
- `harness-chain`: an agent with `harness: claude, pi` moves to pi on a usage limit or a missing claude, and stays on claude after a work failure.
- `agy-harness`: an agent with `harness: agy, claude` is done on agy, also after a command the guard hook denies, and on claude when agy is signed out.
- `board-config`: a command run in a registered board uses that board's config; `BERIMBAU_CONFIG` still wins.

An agent whose allow list has no scripts runs it through `go test`:

```sh
go test -count=1 -v ./scripts -args -verify
```

`go run ./scripts/timed [--nice] [--ref <git-ref>] -- <command...>` is the way to
time a command (the shell of an agent refuses `time`). It prints
`timed: exit N, S.S s` after the command's output and exits with the command's
code. `--ref origin/main` runs the command first in a throwaway worktree of that
ref, so
`go run ./scripts/timed --ref origin/main -- go test -count=1 ./scripts -run TestVerify -args -verify`
gives before and after.

## Two-way doors and the trial

`scripts/two-way-door` says whether a change is cheap to revert. It prints each
path a person should see before merge: stored records, `.berimbau/`, `.github/`,
the files `init` copies into projects, the brief and `CLAUDE.md`, the gate itself
(this script, the release and install checks CI runs, and their tests) and the rule tests `CLAUDE.md` names.
It exits 0 when there is none, and 1 when there is one. During the rung 6 trial
(`docs/v1-brief.md` §3), the board's `merge` step runs main's copy of it, so a
pull request cannot change the verdict on itself. `berimbau stats --since <duration>`
lists the trial's auto-merges and their reverts from git history of `main`, with
the rest of the board's counts; the stop rule holds while it says `reverts: 0`.
Fetch first, because a stale local branch can miss a revert.

```sh
scripts/two-way-door origin/main HEAD
git fetch origin && berimbau stats --since 7d
```

## Measuring tests

`scripts/test-value` measures which tests of one package earn their place. It
applies a fixed set of AST mutants (flipped comparisons, operators and boolean
literals, dropped `if err != nil` returns, zero returns) one at a time and prints,
per test, its kills and its unique kills (mutants only it fails). A test earns
its place by a unique kill or by guarding a named past bug; a test with no unique
kill is a trim candidate; a surviving mutant is a gap. It only measures: it
runs `go test -overlay` on temporary copies, never edits the checkout and
deletes no test. Each mutant runs under a memory cap (`--max-mem`, 1 GiB) and
the TSV rows are written as they finish. Run it niced beside live boards:

```sh
nice -n 19 env GOMAXPROCS=2 go run ./scripts/test-value --sample 30 ./internal/board
```

## Release builds

A plain `go build` reports `dev (commit unknown)` as its version. A release
build sets the version (the `VERSION` file) and the commit:

```sh
go build -ldflags "-X berimbau/internal/engine.Version=$(cat VERSION) -X berimbau/internal/engine.Commit=$(git rev-parse HEAD)" -o berimbau ./cmd/berimbau
berimbau version
```

## Releases

A release is a VERSION change merged into main. `go run ./scripts/release-next` reads the
commits since the last tag `v<X.Y.Z>`: while the version is 0.x, a `feat` commit raises the
minor version, `fix` commits alone raise the patch, and docs, tests and chores make no
release. `--write` puts the answer in `VERSION`; open a pull request with that change.
When it merges, `.github/workflows/release.yml` runs `scripts/release-check`, tags the
commit and publishes the binaries, `checksums.txt`, `install.sh` and notes grouped by
type. The owner merges that pull request: publishing reaches everyone who installs.
Then, on Linux and macOS, `scripts/install-check --published <tag>` installs the
release with the README's command and no login, checks the version, and takes a card
to done with it; a red result there means people cannot install what was published.
The first release, `0.1.0`, is the VERSION already on main: run the workflow by hand.
