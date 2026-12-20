# Contributing to berimbau

This file is for people who change the code. To use it, read [README.md](README.md).

## Tests

The checks live in the `Makefile`. `make all` is what CI runs; the board runs
`make quick`, the same gate without `-race` and with Go's test cache for product
packages. Both need make, Go and python3.

- `make` (= `make all`): the whole gate: gofmt, `go vet` for linux and darwin,
  then the `test`, `rules` and `verify` targets below.
- `make quick`: `make all` without `-race`, and a product package that did not
  change comes from Go's test cache, also one another worktree left there. A test
  that opens files of the repository runs again in a new worktree.
- `make static`: gofmt and `go vet` for linux and darwin.
- `make test`: the product's tests with `-race`, and the runner's Python unit tests.
- `make rules`: the tests of the repo's own rules (`AGENTS.md`).
- `make verify`: every scenario of `scripts/verify`, one line for each that
  passes.
- `make changed`: for use while working, not the gate. It takes the files that
  differ from where the branch left `origin/main` (committed or not), prints the
  packages they belong to and the packages that import those, names the changed
  `.go` files gofmt would change (that fails it), and runs `go test` on the
  packages with Go's test cache: no `-race`, vet, rule tests or verify, and a test
  that reads files outside its package is left to the gate. It fetches nothing.
  Without `make`: `go run ./scripts/changed`.

A failed `make all` or `make quick` ends with a summary of the failing lines of
every part (`scripts/gate-summary`): the parts end in any order, and a check's
feedback keeps only the last 32 KB. `static` runs first and alone, so its output
is already last.

The tests' temporary files go to memory (`/dev/shm/berimbau-tests-<uid>`) when it
has 2 GB free, else to `/tmp`: `scripts/test-tmp` chooses and the Makefile
exports it as `TMPDIR`. They flush many small files, and waiting for a slow disk
failed timing tests at random. `TMPDIR=/tmp make quick` uses the disk.

Two product packages never come from the cache (`UNCACHED_PKGS`): `kit/runner`,
whose tests build `cmd/berimbau` in a subprocess and run the Python runner and
import none of `internal/`, so a cached pass would survive an engine change; and
`internal/store/aimemory`, which runs whatever `ai-memory` is on `PATH`. The rule
packages never do either: they list files and packages with `git` and `go`, and
run scripts, `make` and `git`.

An agent whose allow list has no `make` runs a target (`test`, `rules` or
`verify`) through `go test`:

```sh
go test -count=1 -v -timeout 20m ./scripts -run 'TestMakeTargets/rules' -args -make
```

`.github/workflows/ci.yml` runs on every pull request and on every push to main:

- `gate`: `make all` cut into four parts that run side by side on
  `ubuntu-24.04`, each calling Makefile targets: `check` (`static rules`),
  `test` (`test`), `verify-1` and `verify-2` (`verify VERIFY_SHARD=1/2` and
  `2/2`). Together they are `make all`; `scripts/ci_test.go` holds them to it.
  Darwin is vetted there but the tests do not run on macOS. The test against an
  ai-memory server is skipped, with no `ai-memory` on `PATH`. Each part has its
  own build cache: every run restores main's latest, and only a push to main
  saves one.
- `tests`: needs every `gate` part and is what the board reads. It runs
  `scripts/ci-gate`, which is green only when they all passed, and else prints
  the failing lines of each part's log.
- `release-check`: `scripts/release-check`, on `ubuntu-24.04`.
- `install-check`: `scripts/install-check`, on `ubuntu-24.04`,
  `ubuntu-24.04-arm` and `macos-15`.
  macOS is experimental: nobody on the project has a Mac to check a board on,
  so the `macos-15` job is informational. It may fail without blocking a merge,
  and it is not a required check on main.

`.berimbau/` here is this repository's own board, which differs from the default
(it adds a merge step and `ci-green`); the default lives in
`internal/cli/initfiles/`.

The review and validate steps wait for CI (`.berimbau/checks/ci-green`): the
whole suite runs on GitHub, on the merge with main, not on the board machine.
The repository is public, so the standard runners cost nothing.
A `gate` part or the `tests` job cut short (cancelled or timed out) with no
failed step, and no part failed, is no failure of the change, though `tests`
itself then says failure: the run is run again once for that commit, and a
second cut parks the card for a person without spending an attempt.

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

It builds the binary from the checkout and, with no flag, runs every scenario
with `--runner none`, in temporary directories with their own `HOME`, config,
store and repository, so it also works inside an agent's environment. It uses no
network and no model. A full run (and `--shard`) prints one line per passing
scenario and everything about a failing one; `--verbose` or `--scenario <name>`
prints every command it runs.
`--scenario <name>` runs only that one (repeat it for more), `--keep` leaves the
temporary directory to look at, and `scripts/verify --help` lists and describes
the scenarios.

A new scenario is its function, one line in `SCENARIOS` at the place it runs, and
its paragraph in `HELP` at the same place. The tests need no edit.

An agent whose allow list has no scripts runs it through `go test`:

```sh
go test -count=1 -v ./scripts -args -verify
```

`go run ./scripts/timed [--nice] [--ref <git-ref>] -- <command...>` is the way to
time a command (the shell of an agent refuses `time`). It prints
`timed: exit N, W.W s, C.C s cpu` (wall time, then the CPU time of the command
and the children it waited for) after the command's output and exits with the
command's code. `--ref origin/main` runs the command first in a throwaway worktree of that
ref, so
`go run ./scripts/timed --ref origin/main -- go test -count=1 ./scripts -run TestVerify -args -verify`
gives before and after.

## Two-way doors

`scripts/two-way-door` says whether a change is cheap to revert. It prints each
path a person should see before merge: stored records, `.berimbau/`, `.github/`,
the files `init` copies into projects (and `embed.go`, which says what some of them
are), `AGENTS.md` and the `CLAUDE.md`
that points to it, the gate itself (this script, the `Makefile`, `scripts/ci-gate`, the release and
install checks and the template-trailer check CI runs, and their tests) and the rule tests `AGENTS.md` names plus `scripts/rules_test.go`.
It exits 0 when there is none, and 1 when there is one.

The board's `merge` step merges a two-way door as `.berimbau/auto-merge` on main
allows; it reads that file and the script from main, so a
pull request cannot change the verdict on itself. The file has three keys:
`enabled`; `review_by` (after it every PR parks until a new date is set); and
`stop_on_revert` (a revert of an auto-merge on main stops merging for as long as
that commit is in history and the key is `true`). `berimbau stats --since <duration>`
lists the auto-merges and their reverts from git history of `main`, with the rest of
the board's counts. Fetch first, because a stale local branch can miss a revert.

`.berimbau/agents/merger` and `.berimbau/checks/merged` are also what
`init --auto-merge` writes into other projects (`embed.go`), with the `base=` and
`door=` lines of the merger replaced: keep them free of anything about this repository.

```sh
scripts/two-way-door origin/main HEAD
git fetch origin && berimbau stats --since 7d
```

## Template trailer

A commit that changes this repository's own board (`.berimbau/agents/`,
`.berimbau/checks/` or `.berimbau/board.toml`) says whether the lesson was carried to
the files `init` copies into projects (`internal/cli/initfiles/`). Its message ends
with one trailer line:

- `Template: ported`: the lesson is also in `internal/cli/initfiles/`.
- `Template: n/a <reason>`: only this repository needs it. The reason is required;
  `n/a` alone fails.

The line must be in the last paragraph of the message (the trailer block). Commits
that touch nothing of the board need no line, and neither do commits already on
main: the check reads `<base>..<head>`, the commits after the merge base. A merge
of main into the branch counts only what it changes against its first parent, and the
commits it brings in are not read.

CI runs `scripts/template-trailer` on pull requests only (a push to main has no
base); that job warns only: it is information, not a required check. For each commit
without the line it prints the commit, the touched paths and the line to add. Run it
locally with:

```sh
scripts/template-trailer origin/main HEAD
```

`scripts/release-check` enforces the rule: it runs `scripts/template-trailer --release`
over every non-merge commit (the commits of merged branches included) from the later of
the last tag and fb7b93e, the merge that introduced the rule, to HEAD, and fails when one
touches the board without the line. Run it locally with:

```sh
scripts/template-trailer --release <last-tag> HEAD
```

The builder and fixer agents never edit `.berimbau/`, so they never hit it, and
their commits keep the one trailer their instructions give.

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

To see where the `tests` job's time goes, save `go test -race -count=1 -trimpath -json ./... > t.json`
and sort the `pass` events (the ones with `Elapsed`) by `Elapsed`: those without a `Test` are
packages, the rest tests. Packages run side by side, so a package's seconds
overstate its share.

## Release builds

A plain `go build` reports `dev (commit unknown)` as its version. `make build`
sets the version and the commit, as `berimbau upgrade --from` does:

```sh
make build            # or make build BIN=path
./berimbau version
```

The version comes from git, not from `VERSION`: on a release tag it is `X.Y.Z`,
after it `X.Y.Z-N-gCOMMIT` (`git describe`), which `berimbau help version` orders.
CI's snapshot builds are named the same, so a job that builds fetches the whole
history, for the tags.

## Releases

A release is a VERSION change merged into main. `go run ./scripts/release-next` reads the
commits since the last tag `v<X.Y.Z>`: while the version is 0.x, a `feat` commit raises the
minor version, `fix` commits alone raise the patch, and docs, tests and chores make no
release.

On every push to main, `.github/workflows/release-pr.yml` asks it and keeps the pull
request "release: vX.Y.Z", from the branch `release/next`: it opens it, updates it, or
closes it when no release is due. Its only change is `VERSION`, and its body lists the
`feat` and `fix` commits. The workflow never merges and never tags; merging the pull
request publishes.

- A pull request opened or updated with `GITHUB_TOKEN` starts no other workflow, so
  `ci.yml` does not run on it by itself. Before merging, close and reopen it: the reopen
  is by a person, so `ci.yml` runs on the branch head. A later push to main moves that
  head, so do this right before merging.
- The repository setting "Allow GitHub Actions to create and approve pull requests"
  (Settings, Actions, General) must be on, or `gh pr create` fails.
- By hand it still works: `go run ./scripts/release-next --write` puts the answer in
  `VERSION`; open a pull request with that change.

When the change merges, `.github/workflows/release.yml` runs `scripts/release-check`, tags
the commit and publishes the binaries, `checksums.txt`, `install.sh` and notes grouped by
type. The owner merges that pull request: publishing reaches everyone who installs.
Then, on Linux and macOS, `scripts/install-check --published <tag>` installs the
release with the README's command and no login, checks the version, and takes a card
to done with it; a red result there means people cannot install what was published.
The first release, `0.1.0`, is the VERSION already on main: run the workflow by hand.

### What a release keeps

- A release reads what the releases before it wrote. `testdata/compat/v<X.Y.Z>` freezes a
  release's board and command line, and every later main is tested against it. The release
  pull request runs `scripts/freeze-release` and commits the folder with VERSION, so it holds
  everything main gained since the last release; the branch is rebuilt from main on every
  push, and the folder follows. The folder of a published version (one with a tag) is never
  edited: `TestCompatFixtureIsFrozen` compares each published folder (one with a tag) with the
  folder at its tag, so nothing is added after a release. CI checks out with full history so the
  tags exist, and with `CI` set and no tags the test fails. `scripts/release-check` says to run `scripts/freeze-release <VERSION>` and commit the
  folder when it is missing or stale.
- A command or flag leaves no earlier than two minor releases after it entered
  `internal/cli/deprecation.go`, which keeps it working and names its replacement.
- A board that uses a key an older engine refuses sets `min_engine` to the first version
  that reads it, so that engine says to upgrade instead of failing on the key.
- The people on one store run the same release, and upgrade together.
