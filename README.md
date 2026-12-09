# berimbau

berimbau sets the rhythm of a board of cards. A card is a piece of work that
walks the steps of a board (plan, build, review...): agents run each step in
headless sessions, checks decide when the work may move on, and people decide
at the gates the board asks for. Everything that happens is an event in a
store, so any card can be explained afterwards with `berimbau report`.

It is one Go binary for Linux, macOS and WSL. The board lives in your repo
under `.berimbau/`, as code.

## Install

```sh
curl -fsSL https://github.com/gmbarragam/berimbau/releases/latest/download/install.sh | sh
```

This downloads the release binary for your system (linux or darwin, amd64 or
arm64), checks its sha256 against the release's `checksums.txt` and refuses to
install on a mismatch, then puts `berimbau` in `~/.local/bin`. Set
`BERIMBAU_BIN_DIR` to install somewhere else. It prints the next step,
`berimbau help start`. (`BERIMBAU_RELEASE_URL` points it at another release
directory.)

### Upgrade

```sh
berimbau upgrade                      # the latest release, no checkout needed
berimbau upgrade --from <checkout>    # build a clean, up-to-date main checkout
```

Without a checkout, `berimbau upgrade` fetches the latest release, checks its
sha256 against `checksums.txt` and replaces the binary, so a machine installed
with `install.sh` needs no Go; `BERIMBAU_RELEASE_URL` overrides the release
directory. With `--from <checkout>` it builds that checkout next to the
installed binary and renames it in place; the first checkout is remembered, and
later runs without `--from` use it. A running `serve` or `tick --watch` keeps
the old version until you restart it.

### From source

Go is needed only for this: building from source, or `upgrade --from`.

```sh
go build -o berimbau ./cmd/berimbau   # Go 1.27 or newer
```

That build reports `berimbau dev (commit unknown)`. A release build sets the
version (the `VERSION` file) and the commit:

```sh
go build -ldflags "-X berimbau/internal/engine.Version=$(cat VERSION) -X berimbau/internal/engine.Commit=$(git rev-parse HEAD)" -o berimbau ./cmd/berimbau
berimbau version
```

Put the binary on your `PATH`.

### Dependencies

The engine needs only `git`. The rest depends on what you use:

| dependency | needed by |
|---|---|
| `git` | required: the board, cards and branches |
| `python3` 3.9+ and the `claude` CLI | the Claude runner kit, the default agents of `berimbau init`; `berimbau init --runner none` needs neither |
| `gh`, logged in | the github template only |
| systemd user services | `berimbau service`; macOS has no service yet (launchd), run boards with `berimbau serve` in a terminal |
| an ai-memory server | only a board that several people or machines share (`[store] kind = "ai-memory"`); the default store is local files |

## Five minutes, no model cost

In any git repository:

```sh
berimbau init --runner none            # a board whose agents only echo
git add .berimbau .gitignore && git commit -m "add berimbau board"
berimbau update --yes                  # make the committed board active
berimbau new "first card" --take       # create a card, run it here
berimbau tick --watch                  # plan, build, review, done
berimbau report <card>                 # what happened, from the events
```

Your identity comes from `gh api user` on first use, or add
`identity = "github:you"` to `~/.config/berimbau/config.toml`.

`init` writes one of two templates, picked by platform, and says which and why.
`local` (plan → build → review ⇄ fix) needs only git: you merge the branch
`card/<id8>` when the card is done. `github` (plan → build → PR → review ⇄ fix →
validate), picked for a GitHub repository, ends with a green pull request that
you merge; commit and push the board for it. `--platform local|github` forces
either, and `berimbau help init` has the checks.

For real agents, run `berimbau init` (Claude runner) instead and edit the
agent files in `.berimbau/agents/`. To keep boards running, use
`berimbau service install` (Linux, a systemd user unit that survives reboot) or
`berimbau serve` (every registered board, in a terminal). `berimbau tick --watch
--forever` is the manual way for one board. All of them pick up new work and
your answers without a restart.

## Learn more

Everything is in the binary:

```sh
berimbau help            # overview, commands, topics
berimbau help start      # from zero to a first card
berimbau help flow       # board.toml: steps, gates, checks, limits
berimbau help cards      # every status and hold, and what to do next
berimbau help agents     # agent files, the agent and check contract
berimbau help config     # config.toml and the store choices
berimbau <command> --help
```

`berimbau status --all` / `inbox --all` read the boards `init` registered in
`~/.config/berimbau/boards.toml`.

The machine's `wip` is the capacity of the whole machine, shared by all boards; `max_wip` in `boards.toml` caps one board. A project listed twice through a symlink counts as one board; the first entry wins.

`berimbau serve` ticks every registered board in turn, forever, and skips a board
that fails. `berimbau service install` runs it as a systemd user unit: it runs
every registered board, survives reboot, and installs the PATH of the shell that
installed it, so agents find go, gh, git and claude.

`berimbau flow --json` prints your board as data: its steps and every way a card
moves between them. `berimbau graph` draws it as Mermaid, dot or terminal text,
and `--card <card>` marks where that card has been.

The design is in `docs/v1-brief.md` (what and why) and
`docs/v1-engine-core.md` (the engine's invariants; formats and behaviour are in
the code). The names of commands, flags and TOML keys are listed in
[`docs/vocabulary.md`](docs/vocabulary.md).

`kit/tclock/` is an optional read-only widget that shows the board on the `tclock`
terminal clock.

## State

Version 1 is in use on a real project: more than 30 cards driven end to end
(plan, build, pull request, review, validate) with the Claude runner kit. What
is known to be missing:

- `tick --watch` runs in your terminal. `berimbau service install` keeps
  boards running on Linux (`berimbau serve` under `systemctl --user`); launchd
  is not supported, so on macOS use `serve` in a terminal.
- The ai-memory store works but was not measured under load, and it reads the
  whole board on each pass.
- The notifier pass still scans every card.
- Claude Code itself sometimes refuses a command an agent is allowed to run;
  the agent then ends with `needs_human`, and `berimbau approve` or
  `berimbau reject` moves it on (see `berimbau help cards`).

## License

MIT, see [LICENSE](LICENSE).

## Tests

One command runs every check: gofmt, `go vet` for linux and darwin,
`go test -race` and `scripts/verify`. It is the one the board runs.

```sh
BERIMBAU_WORKSPACE=$PWD sh .berimbau/checks/tests
```

`.github/workflows/ci.yml` runs it on every pull request and on every push to
main, on a clean Linux runner, so darwin is vetted there but not tested. The
test against an ai-memory server is skipped there, with no `ai-memory` on `PATH`.
The validate step waits for it (`.berimbau/checks/ci-green`), and each run spends
GitHub Actions minutes.

The tests ignore the caller's `BERIMBAU_*` variables, so they give the same result
in a shell, inside an agent and inside a check. This runs the whole suite under the
variables of a real run to prove it:

```sh
go test -count=1 -v ./internal/testenv -args -hermetic
```

Every change also shows itself with the real binary:

```sh
scripts/verify
```

It builds berimbau from the checkout and, with no flag, runs all six scenarios
(`local`, `github`, `store-switch`, `serve`, `capacity`, `neighbour`) with `--runner none`, in temporary directories with their own `HOME`,
config, store and repository, so it also works inside an agent's environment. It
uses no network and no model, and prints every command it runs. The whole run
takes about a minute, most of it `capacity`. `--scenario
local|github|store-switch|serve|capacity|neighbour` runs only those named (`capacity` shows two boards sharing the machine's `wip`; `serve` ticks two boards with `serve --once` and runs `service
install|status|uninstall` against a fake `systemctl`),
`--keep` leaves the temporary directory to look at, and `--help` describes
each. An agent whose allow list has no scripts runs it through `go test`:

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

`scripts/two-way-door` says whether a change is cheap to revert. It prints each
path a person should see before merge: stored records, `.berimbau/`, `.github/`,
the files `init` copies into projects, the brief and `CLAUDE.md`, the gate itself
(this script, `trial-report`, the release and install checks CI runs, and their tests) and the rule tests `CLAUDE.md` names.
It exits 0 when there is none, and 1 when there is one. During the rung 6 trial
(`docs/v1-brief.md` §10), the board's `merge` step runs main's copy of it, so a
pull request cannot change the verdict on itself. `scripts/trial-report`
lists the trial's auto-merges and their reverts from git history, and exits 0
while the stop rule holds and 1 once it is broken; run it on `origin/main` after
a fetch, because a stale local branch can miss a revert.

```sh
scripts/two-way-door origin/main HEAD
git fetch origin && scripts/trial-report origin/main
```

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
