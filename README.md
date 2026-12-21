# berimbau

Berimbau sets the rhythm of a board of cards. A card is a piece of work that
walks the steps of a board (plan, build, review...): agents run each step in
headless sessions, checks decide when the work may move on, and people decide
at the gates the board asks for. Everything that happens is an event in a
store, so any card can be explained afterwards with `berimbau report`.

It is one Go binary for Linux and WSL. macOS is experimental: CI installs it
there, but nobody has run a board on a Mac. The board lives in your repo
under `.berimbau/`, as code.

## Features

- Boards as code: `.berimbau/board.toml` holds the flow, steps, gates and checks.
- Agents per step in headless sessions: the runner kit in `kit/runner` runs each agent on the first harness of its `harness` list that this machine has (claude, pi with a local model, or Antigravity's agy, which is preview; `auto_take` leaves free a card none of them can run on this machine), or `berimbau init --runner none` for agents that only echo.
- Checks that stop a card and hand the reason back as feedback: `.berimbau/checks/`.
- Gates and decisions: `berimbau ok`, `back`, `move`, `stop`, `cancel` and `inbox`.
- Let one card's agents edit named files under `.berimbau/`: `berimbau allow <card> <path>...`.
- Correct a running agent without stopping its run: `berimbau steer [<card>] <message>`.
- Desktop notifications when a card waits for you: `berimbau init` offers them where `notify-send` or `osascript` is on PATH (`berimbau help config`).
- One service per machine for every registered board, with a shared `wip`: `berimbau serve` and `berimbau service install` (Linux only).
- `berimbau boards` lists the boards of this machine; `boards pause` / `resume` stops and restarts new runs on one, and `boards remove` forgets one. `boards scan <dir>` finds the projects under a directory and `boards add` registers one that already has a board.
- A panel of every board on this machine: `berimbau` with no arguments, on a terminal, lists what waits for you first and approves (`o`), sends back (`b`), adds (`a`) and opens a PR (`p`) with one key; elsewhere it prints every board's status.
- Events as the record: `berimbau report`, `card`, `status`, `stats`, `lessons`, `flow --json` and `graph`.
- A file store by default, an ai-memory store for a shared board (preview): `[store]` in `config.toml`.
- Upgrades from a release: `upgrade` (see Install).

Preview: it works in tests; it has not been run by a team or with real agy work yet.

## Install

Install, then run `init` in your project:

```sh
curl -fsSL https://github.com/gmbarragam/berimbau/releases/latest/download/install.sh | sh
cd <your project> && berimbau init
```

`init` asks a few questions, where Enter takes the default, and ends with a
committed board, an active flow, a running service (Linux and WSL) and a free
trial card.

Or ask a coding agent to set it up. Paste this:

```text
Install Berimbau in this project following https://github.com/gmbarragam/berimbau/blob/main/docs/agent-setup.md
```

The agent detects the machine, installs, asks a few questions, runs a trial card that spends no tokens, removes it, then does the real setup.
Once installed, `berimbau help search <words>` answers questions offline.

`install.sh` downloads the release binary for your system (linux or darwin, amd64 or
arm64), checks its sha256 against the release's `checksums.txt`, refuses to
install on a mismatch and puts `berimbau` in `~/.local/bin`. Set
`BERIMBAU_BIN_DIR` to install somewhere else.

On a terminal (also through `curl | sh`) it then asks: install the service (Linux
with `systemctl`), and set up the git repository you are in, or, outside one,
which directory to scan for projects (`berimbau boards scan -i`). Enter takes the
default, which for the directory is to skip. It asks nothing without a terminal,
or with `BERIMBAU_SERVICE` or `BERIMBAU_SETUP` set (even empty).

On Debian, Ubuntu, Fedora and other distributions with `apt` or `dnf`, the
release also has packages, which put `berimbau` in `/usr/bin` and pull in `git`
(`arm64` for ARM machines):

```sh
curl -fsSLO https://github.com/gmbarragam/berimbau/releases/latest/download/berimbau_linux_amd64.deb
sudo apt install ./berimbau_linux_amd64.deb      # or: sudo dnf install ./berimbau_linux_amd64.rpm
```

A package asks and runs nothing: after installing it only prints `berimbau
service install`, `berimbau init` and `berimbau boards scan -i <dir>`, to run as
yourself and not as root.

A package is upgraded the same way, with a newer package: `berimbau upgrade`
refuses to replace a binary a package manager owns.

On macOS, [Homebrew](https://brew.sh) installs it and runs it in the background, now and at login:

```sh
brew install gmbarragam/tap/berimbau
brew services start berimbau
```

Upgrade it with `brew upgrade berimbau`, then `brew services restart berimbau`.

To upgrade an `install.sh` install, no checkout needed:

```sh
berimbau upgrade
```

`berimbau upgrade` restarts an active service (the one `berimbau service
install` wrote) so that it runs the new version.

When a newer release is out, `status`, `inbox` and `card` in a terminal say so once a day, with the
command that installs it. `update_check = false` in `config.toml` turns this off (`berimbau help
upgrade` says what is asked for and kept).

To build from source (Go 1.27 or newer; `berimbau upgrade --from <checkout>`
builds a checkout the same way):

```sh
go build -o berimbau ./cmd/berimbau
```

That build calls itself `dev`; `make build` gives it the version of its commit
(`berimbau help version`). Put the binary on your `PATH`.

### Dependencies

The engine needs only `git`. The rest depends on what you use:

| dependency | needed by |
|---|---|
| `git` | required: the board, cards and branches |
| `python3` 3.9+ and the `claude` CLI | the Claude runner kit, the default agents of `berimbau init`; `berimbau init --runner none` needs neither |
| the `pi` CLI and `.berimbau/pi/` (its agent dir, with `models.json` for a local model) | agents with `harness: pi`; their guard runs inside pi, on pi's own Node |
| the `agy` CLI, signed in, and `python3` 3.9+ | agents with `harness: agy` (preview); their guard is a hook that runs on `python3` |
| `gh`, logged in | the github template only |
| systemd user services | `berimbau service`; it does not write a launchd unit: on macOS use `brew services start berimbau`, or `berimbau serve` in a terminal |
| an ai-memory server ([ai-memory](https://github.com/akitaonrails/ai-memory), tested with 3.7.5) | only a board that several people or machines share, which is preview (`[store] kind = "ai-memory"`); the default store is local files; move a board you started alone with `berimbau copy-store` (`berimbau help config`) |
| [ai-jail](https://github.com/akitaonrails/ai-jail) on `PATH`, tested with 3.8.0, and `bwrap` on Linux | only agents with `sandbox: ai-jail`, which is experimental (`berimbau help agents`, SANDBOX) |

## First card in five minutes

In any git repository with a commit:

```sh
berimbau init                          # asks; Enter on every question
berimbau add "first card"              # create a card, run it here
berimbau status                        # where it is
```

The same by hand. With any flag `init` asks nothing and only writes the board:

```sh
berimbau init --runner none            # a board whose agents only echo
git add .berimbau .gitignore && git commit -m "add the board"
berimbau update --yes                  # make the committed board active
berimbau service install               # once per machine; macOS: berimbau serve
berimbau add "first card"              # create a card, run it here
berimbau status                        # where it is; done ones: status --done
berimbau report <card>                 # what happened, from the events
```

The service is once per machine: it runs every registered board, and `init`
registers the project. It needs systemd user services. On macOS, with
Homebrew, it is `brew services start berimbau`. Otherwise, and without those
services (some WSL setups), run `berimbau serve` in a terminal instead; it
blocks, so run `add` in another terminal.

Your identity comes from `gh api user` on first use. When gh gives no login,
`init` writes `identity = "local:<user>"` to `~/.config/berimbau/config.toml`;
change it by editing the line.

`init` picks a template by platform and says which and why. `local` (plan →
build → review ⇄ fix) needs only git: you merge the branch `card/<id8>` when
the card is done. `github` (plan → build → PR → review ⇄ fix → validate), for a
GitHub repository, ends with a green pull request that you merge.
`init --auto-merge` (GitHub only, off until you turn it on) adds a step that
merges the changes that are cheap to revert (`berimbau help flow`).
`--platform local|github` forces either.

For real agents, use the Claude runner (`berimbau init --runner claude`) and edit the agent files
in `.berimbau/agents/`. The board `init` writes is a starting point you edit;
see `berimbau help flow`.

The service is the normal way to keep boards running: `berimbau service
install` (Linux and WSL) writes a systemd user unit that survives reboot. On
WSL it also needs `sudo loginctl enable-linger $USER` once: without it the unit
stops with your last terminal and does not start after a reboot. On macOS, run `brew services start berimbau` if Homebrew installed it, or `berimbau serve`, which runs every registered board in a terminal.
To watch one board in the foreground, or to try things out without installing a
service, use `berimbau tick --watch` (with `--forever` it stays when nothing is
left to do). `serve`, the service and a `--forever` watch pick up new work and
your answers without a restart.

## One board over several repositories

When a project is a main repository and independent parts, run `init` in the main
one (the hub, which holds the board) and name the others:

```sh
berimbau init --repo core=git@host:x/core.git --repo-test core="make test"
berimbau add --repo core "Add a retry to the client"
```

Each card's worktree, commits, tests and pull request checks are in its own
repository; `status` shows which. Auto-merge covers the hub only. The format of
`[repos]`, adding a repository later and the files an existing board must replace:
`berimbau help config`.

## Costs and safety

- Agents spend tokens on your Claude account; `--runner none` spends none.
  On a Claude plan they count against its usage limits. The dollar figures in
  `max_budget_usd` and in a run's usage are API-price estimates: on a plan they
  cap a run's size, not a bill.
- A run that a plan's usage limit refuses uses no attempt. When the refusal says
  when the limit resets, the card waits on that machine and runs again by itself.
  Otherwise it waits as `awaiting_human`: after the reset, run the step again with
  `berimbau back <card> "the usage limit reset"`; `ok` would skip it.
- Agents run commands on your machine, within the allow lists in `.berimbau/agents/*.md`.
- Nothing runs until a card is taken.
- `BERIMBAU_TRACE=<dir>` turns on a local recorder of berimbau's own time (names and
  numbers only, never text from a board; `docs/trace.md`). Off by default.

## Learn more

```sh
berimbau help            # overview, commands, topics
berimbau help setup      # for a coding agent: install and set up a project
berimbau help start      # from zero to a first card
berimbau help flow       # board.toml: steps, gates, checks, limits
berimbau help cards      # every status and hold, and what to do next
berimbau help agents     # agent files, the agent and check contract
berimbau help config     # config.toml, boards.toml, wip and the store choices
berimbau help plugins    # for a program that drives berimbau: its seams and warnings
berimbau <command> --help
```

The names of commands, flags and TOML keys are in
[`docs/vocabulary.md`](docs/vocabulary.md). To work on the code, see
[CONTRIBUTING.md](CONTRIBUTING.md).

## Limits today

Version 1 is in use on a real project: more than 30 cards driven end to end
(plan, build, pull request, review, validate) with the Claude runner kit. What
is known to be missing:

- `berimbau service install` keeps boards running on Linux and WSL (`berimbau
  serve` under `systemctl --user`); on macOS Homebrew's service does the
  same. Without either, use `serve` in a terminal. `tick --watch` runs
  one board, in your terminal.
- The ai-memory store works but was not measured under load, and it reads the
  whole board on each pass.
- The notifier pass still scans every card.
- Claude Code itself sometimes refuses a command an agent is allowed to run;
  the agent then ends with `needs_human`, and `berimbau ok` or
  `berimbau back` moves it on (see `berimbau help cards`).

## Remove one project from berimbau

Inside the project, stop its running cards first (`berimbau stop <id>`), then:

```sh
berimbau boards remove .
```

That drops the project from this machine's `boards.toml`; `berimbau boards` and
`serve` stop naming it. It deletes nothing in the project. Then delete by hand:

- `.berimbau/` (`rm -rf .berimbau`);
- the lines `init` added to `.gitignore` (its output names them; delete the
  file if init created it);
- the `card/*` branches (`git branch --list "card/*"`, then `git branch -D
  <branch>`) and their worktrees (`git worktree list`, then
  `git worktree remove <path>`).

The order matters: remove the board from `boards.toml` first, so that `serve`
never finds it missing.

## Back up a board, or move it to another machine

The board's steps, agents and checks are in git. Its cards and history are not:
`berimbau backup` writes them to one file, and `berimbau restore` reads it in a
clone of the project on the other machine.

```sh
berimbau backup ~/shop.berimbau      # here
berimbau restore ~/shop.berimbau     # there, inside the clone
```

The file has no code, branches, keys or logs of runs, and `backup` names the
unfinished cards whose work is on no remote. The restored board starts paused.

## Uninstall

```sh
berimbau uninstall
```

It lists what it will remove, asks once (`--yes` skips the question), and removes
the service, the machine state (the launch lock and the card worktrees,
`~/.local/state/berimbau`) and the binary. It refuses while a card runs or a card
worktree holds work no remote has. It keeps the config (`~/.config/berimbau`:
delete it by hand) and every project's `.berimbau/`. A package install is removed
with `sudo apt remove berimbau` or `sudo dnf remove berimbau`.

To take one project off first, see
[Remove one project from berimbau](#remove-one-project-from-berimbau).

## License

MIT, see [LICENSE](LICENSE).

Built with two projects by Fabio Akita: the shared store is [ai-memory](https://github.com/akitaonrails/ai-memory) (MIT), and the optional sandbox is [ai-jail](https://github.com/akitaonrails/ai-jail) (GPL-3.0). Both run as separate programs, and neither ships with berimbau.
