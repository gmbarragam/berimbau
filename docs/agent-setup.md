# Set up berimbau in a project: a guide for coding agents

You are a coding agent and a person asked you to install berimbau and set it up
in their project. This page is all you need. Follow the steps in order. Ask the
person only for the decisions that are theirs; each step says when. Once
berimbau is installed, `berimbau help setup` prints this page.

berimbau moves "cards" (pieces of work) across the steps of a board (plan,
build, review). Agents run each step in headless sessions, checks decide when
the work may move on, and the board lives in the project under `.berimbau/`.

A person setting it up without an agent needs none of this page: install
(step 2), then run this in the project, in a terminal.

```sh
cd <project> && berimbau init
```

It asks a few questions, where Enter takes the default, and ends with a
committed board, an active flow, a running service (Linux and WSL) and a free
trial card. You have no terminal, so you follow the steps below, which give
`init` flags: with any flag it asks nothing.

## 0. Rules

- Never read, print or copy a harness's credential files (Claude, pi, agy, gh).
- Never delete or overwrite a `.berimbau/` that was there before you came.
- Ask before anything outward-facing: a `git push`, a system package install, a
  service.
- No tokens are spent without the person's consent (step 6).
- If `.berimbau/board.toml` already exists, skip the trial (step 4) and
  `berimbau init`: init refuses over an existing `.berimbau/`, here or in a
  directory above. Do steps 1 to 3, then go to step 6, and run
  `berimbau update --yes` only if the person wants this checkout on the
  committed board. `serve` and the service tick only the boards listed in
  `boards.toml`; init adds that entry, so a board set up elsewhere may need one
  (`berimbau help config`).

## 1. Detect

Run these from the project's directory and note the answers.

```sh
uname -s
uname -m
git --version
git rev-parse --is-inside-work-tree
python3 --version
claude --version
pi --version
ls .berimbau
agy --version
agy login --status
gh auth status
```

- `uname -s` is `Linux` or `Darwin` (WSL is Linux). `uname -m` is `x86_64` or
  `amd64`, or `aarch64` or `arm64`. Anything else is unsupported: stop and say
  so. On `Darwin`, tell the person macOS is experimental: CI installs it
  there, but nobody has run a board on a Mac.
- `git --version` must work. If the directory is not in a git repository, ask
  before you run `git init`. A repository with no commit yet needs a first one:
  ask the person to make it.
- `python3 --version` must be 3.9 or newer for agents that run a model. Without
  it only `--runner none` works.
- From `claude --version`, `pi --version` or `agy --version`, exit 127 means
  that harness is not installed. It is not an error to stop on.
- `claude --version` and `pi --version` prove a harness is installed, not that
  it is logged in. Ask the person whether it is, and say that a first run that
  fails for login uses an attempt and, once the attempts are used up, parks the
  card for them.
- `.berimbau/pi/` is pi's agent directory for this board. It exists only on a
  board set up before, or once step 5 creates it.
- `agy --version` proves agy is installed; `agy login --status` exits 0 when it
  is signed in and 1 when it is not. The person signs in with
  `agy login --no-browser`.
- `gh auth status` matters only for the github template, and for your identity.

berimbau's runner runs agents on `claude`, `pi` or `agy`. With none of the
three, offer `--runner none`: a board whose agents only echo.

## 2. Install

A version that starts with `dev`, such as `dev (commit unknown)`, is a dev
build: a build from source or a prerelease. Do not compare it with the latest
release, and do not run `berimbau upgrade` or `install.sh` over it unless the
person asks. The same holds for a version such as `0.1.0-142-gd64431a12345`: a
build of main after that release, maybe newer than the latest one.

If `berimbau version` already works with any other version, compare it with the
latest release. This prints a URL that ends in the latest tag:

```sh
curl -fsSL -o /dev/null -w '%{url_effective}\n' https://github.com/gmbarragam/berimbau/releases/latest
```

When the installed version is older, run `berimbau upgrade`; when it is the
same, skip the download. `upgrade` has no check-only flag: it downloads the
latest release, and changes nothing when that one is already running. With a
checkout remembered in `upgrade-from` it builds that checkout instead. See
below for a package-manager install and for an active service.

When `berimbau version` does not work, install it:

```sh
curl -fsSL https://github.com/gmbarragam/berimbau/releases/latest/download/install.sh | BERIMBAU_SETUP= sh
```

It downloads the release for this system, checks its sha256 and puts
`berimbau` in `~/.local/bin`, or in `BERIMBAU_BIN_DIR` when that is set. A
person at a terminal is then asked about the service and about setting up or
scanning projects. With `BERIMBAU_SETUP` set, as above, nothing is asked and it
ends with the version and the line `Next: cd <your project> && berimbau init`,
which is for a person at a terminal: you go on with the steps here. Then check:

```sh
berimbau version
```

If the installer said the directory is not on your PATH, give the person the
line for their shell profile, for example
`export PATH="$HOME/.local/bin:$PATH"`, and use the full path meanwhile, for
example `~/.local/bin/berimbau version`.

For a mirror or an offline install, set `BERIMBAU_RELEASE_URL` to the base URL
that serves `berimbau_<os>_<arch>.tar.gz`, `checksums.txt` and `install.sh`:

```sh
curl -fsSL <url>/install.sh | BERIMBAU_SETUP= BERIMBAU_RELEASE_URL=<url> sh
```

`<url>` is `https://` or `http://`, or, with curl only, `file://` followed by
the directory that holds the three files (wget does not read `file://`).

Failures:

- No curl: with wget, `wget -qO- <the same URL> | BERIMBAU_SETUP= sh`.
  With neither, ask the person to install one.
- `install: could not download`: no network, or no release for this system.
  Report it.
- `install: checksum mismatch`: stop and report it. Do not bypass the check.
- `install: unsupported`: this OS or CPU has no release. Stop.

A berimbau that a package manager installed (`/usr/bin/berimbau`, or one under
Homebrew) is upgraded with that manager, not with `berimbau upgrade`, which refuses it.
`berimbau upgrade` restarts an active service (the one `berimbau service
install` wrote) so that it runs the new version: when there is one, ask the
person before you upgrade.

`berimbau upgrade --from <checkout>` builds from source. If it fails because
`go` is not found, put go on PATH, or use `install.sh` instead.

## 3. Ask the person

Ask these together, each with its choices and a default.

1. Platform. Default: the choice of `berimbau init` itself. It picks `github`
   when the `origin` remote is on github.com and `gh repo view` works (a card
   ends with a green pull request), else `local` (a card ends with a branch
   `card/<id8>` to merge). Say which one that would be here, and why. To force
   one: `--platform local` or `--platform github`.
2. Harness, among `claude`, `pi` and `agy` as found in step 1. Default: claude.
   If the person picks one step 1 did not find (`claude --version`,
   `pi --version` or `agy --version` gave exit 127), tell the person. The choices are: install it and log in first; set up with
   that harness anyway, knowing that cards fail until it is installed and
   logged in (the attempts are used up and the card parks); or use
   `--runner none`. Default: when the person already said which harness and
   asked for the real setup, tell them it is missing and do the real setup with
   that harness anyway; cards park until it is installed. Otherwise ask them.
   Only when there is no answer from the person, stop before the real setup
   (step 5). When you stop, hand back the trial result (step 4) and the exact
   command to run once the harness is in: the `berimbau init` line of step 5
   with `--test` and any `--platform` filled in (for pi or agy, also name the
   `harness:` and `model:` edits of step 5). The trial (step 4) needs no
   harness.
3. How the board keeps running. Default: `berimbau service install` on Linux
   and WSL (needs systemd user services; once per machine, it runs every
   registered board), and `berimbau serve`, in a terminal the person keeps
   open, on macOS. Without a service: `berimbau tick --watch`, which watches
   this one board. Installing the service needs the person's yes (step 0).
4. `auto_take`: should each tick take their free cards (`berimbau help config`)
   by itself and spend tokens? Default: off.
5. Only when there is no logged-in `gh`: their GitHub login, if they want to be
   known by it. berimbau needs an identity, a line in its config file. Without
   `gh`, `init` writes `identity = "local:<user>"` from the OS user name.

The config file is `$BERIMBAU_CONFIG` if set, else
`$XDG_CONFIG_HOME/berimbau/config.toml`, else `~/.config/berimbau/config.toml`.
Inside a project whose `boards.toml` entry names a `config`, commands use that
file instead, unless `$BERIMBAU_CONFIG` is set.
With a logged-in `gh`, berimbau writes the identity there itself on first use.

Otherwise `berimbau init` writes `identity = "local:<user>"` there and says so.
To use a GitHub login instead, replace that line before the first card:
`identity = "github:<login>"`. A board on an ai-memory store gets no `local:`
line, since its author must be the GitHub login.

Where `init` does not run (step 0, an existing board) or wrote no line, you add
it, before the first command that needs it: `berimbau update`, which fails with
`identity is not set` without it, as `berimbau add` and the rest do. In a file
with tables, the line goes above the first `[table]` line. Before:

```toml
auto_take = false

[store]
kind = "file"
```

After:

```toml
auto_take = false
identity = "github:<login>"

[store]
kind = "file"
```

In a file with no table, the line goes at the end. Before:

```toml
auto_take = false
```

After:

```toml
auto_take = false
identity = "github:<login>"
```

In a file that `init` just wrote, replacing
`# identity = "github:your-login"` with the person's line is enough (that
comment is there when `init` wrote no identity). If there is no file and `init`
will not run (step 0, an existing board), create it with that one line.

## 4. Trial with no tokens

This runs one card to done with agents that only echo, so it costs nothing and
shows that berimbau works here.

Before you start:

- Check `git status`. The trial commits `.berimbau` and `.gitignore`. If
  `.gitignore` has uncommitted changes, or something is already staged, ask the
  person to commit it first.
- `berimbau update` compares with the branch's upstream. If
  `git rev-parse --abbrev-ref "@{upstream}"` prints a name, an unpushed trial
  commit makes `update` fail with `has no .berimbau/`. Note the current branch
  and work on a new one, which has no upstream: `git switch -c berimbau-trial`.
- If the config file already has a `[store]` table, the trial's events go to
  that store, which may be shared. Ask before you run the trial.

```sh
berimbau init --runner none --platform local
```

When the person already chose `--runner none`, find and check the test command
as step 5 says, and add `--test "<command>"` to this `init`.

To show the person a gate, add `gate = "human"` to a step in
`.berimbau/board.toml` before the trial commit: the card then waits in
`berimbau inbox` for their `berimbau ok <card>` (`berimbau help cards`).

Then read all of init's output; it is short. Note these lines:

- `platform`: the template it chose, and why.
- `test command:`: what the tests check runs. With `--runner none` it only
  echoes unless `--test` is given.
- `registered`: `registered <path> in <file>`. Keep it: `<file>` is
  `boards.toml`.
- the config line: what it did with the config file.
- the `.gitignore` line: `created .gitignore`, `added ... to .gitignore` or
  `not changed`. The removal below follows it.
- every `warning:` line: tell the person about each.

Now settle `auto_take`:

- init wrote a new config with auto_take = true (only without `--runner none`):
  there was no config file. Edit it to `auto_take = false` right away, unless
  the person chose it on.
- init wrote a new config with `auto_take = false` (`--runner none`): nothing to
  turn off. If the person keeps this board (below) and chose it on in step 3,
  set it to `true`.
- `exists and was not changed`, or only the identity line written to a file
  that was there: do not change anything else without asking. If it says
  auto-take is on, tell the person that ticks will take their free cards by
  themselves and spend tokens. With `--runner none` init says these agents spend
  no tokens, but the setting also covers the person's other boards.

Settle the identity now too, before the commands below. If `init` printed that
it wrote `identity = "local:<user>"`, keep it, or replace that line with the
person's GitHub login, as step 3 says. If it printed `say who you are`, add the
line as shown there: `update` already fails without it.

```sh
git add .berimbau .gitignore
git commit -m "berimbau trial" -- .berimbau .gitignore
out=$(mktemp); berimbau update --yes >"$out" 2>&1; code=$?; tail -n 3 "$out"; rm -f "$out"; echo "update exit $code"
```

It must print `update exit 0`, and the line before that reads
`flow <id> is active (<event id>)`. If not, run `berimbau update --yes` alone
and read all of it, and do not go on. Then:

```sh
berimbau add "trial card"
berimbau tick --watch
berimbau status --done
```

The trial uses `berimbau tick --watch` because the trial installs no service.

- `update --yes` makes the committed board the active flow: it shows the diff of
  `.berimbau/` and records the version. It has no quiet or summary flag, and on
  a board init just made the diff is every file init wrote, hence the `tail`. A
  pipe into `tail` would hide the exit code of `update`, hence the file.
- `add "trial card"` creates the card, takes it for this checkout and
  prints its id. `<id8>` below is the first 8 characters of that id.
- `tick --watch` prints each act (`launch ...`) and stops by itself when the
  card is done. It usually takes seconds.
- `status --done` lists the card under `done`. `berimbau report <card>` tells
  what happened.

Failures:

- The card has the hold `no_active_flow`: `update` has not run. Run
  `berimbau update --yes`.
- `update` fails with `the project lock is held`: a tick is running. Try again.
- `tick already running`: another tick or `serve` is at work. Wait and tick
  again.
- `identity is not set`: see step 3.

When the person chose `--runner none`, the trial board is their board: keep it
and go to step 6, with no removal and no second `init`. First:

- Remove a `gate` line you added for the trial, if the person does not want it.
- If `init` ran without `--test`, wire the tests check: edit
  `.berimbau/checks/tests` so that it runs the test command in
  `$BERIMBAU_WORKSPACE` and exits with its status. If you do not wire it, say
  in your final report that tests are not wired.
- If you made `berimbau-trial`: `git switch <branch>` back,
  `git merge --ff-only berimbau-trial`, `git branch -d berimbau-trial`, and if
  `base=` in `.berimbau/workspace` names `berimbau-trial`, set it to
  `<branch>`.
- Commit what changed, if anything, and run `update` again, as above. When the
  branch has an upstream, ask before you push, and push before `update`.
- Apply the step 3 choice to keep the board running, as the last paragraph of
  step 5 says.

A person who wants the `github` platform does not keep it: the trial is `local`.

Otherwise ask the person: keep the trial board, or remove it? Remove it before a
real setup, because `berimbau init` refuses over it.

To remove, delete only what the trial made:

1. Undo the trial commit, never with a hard reset. When it is still `HEAD` and
   not pushed, `git reset HEAD~1`. Otherwise `git revert <commit>`.
2. Delete `.berimbau/` with `rm -rf .berimbau`.
3. Follow init's `.gitignore` line. `created .gitignore`: delete the file.
   `added ... to .gitignore`: delete only the lines it names. `not changed`:
   leave the file.
4. If `git branch --list "card/*"` shows `card/<id8>` of the trial card, delete
   that branch. If `git worktree list` shows a leftover worktree of it, remove
   it with `git worktree remove <path>`.
5. Run `berimbau boards remove <path>` for this project (its path, from
   anywhere). It drops only this project's table from the `boards.toml` that
   init's `registered` line named, and prints `removed <name>`. If that line
   said `already registered`, the entry was not yours: leave it. Run again
   after it is gone, it prints `<name> is not registered` and exits 0.

6. If you made the branch `berimbau-trial`: `git switch <branch>` back, then
   `git branch -d berimbau-trial`.

`git status` is then as it was before the trial. Outside the project the trial
leaves:

- `launch.lock` and `wake` in `$XDG_STATE_HOME/berimbau`, else
  `~/.local/state/berimbau`. All boards share them: leave them.
- An empty `~/.local/state/berimbau/trees/<repository>/`, where `<repository>`
  is the name of the repository's directory. The workspace hook gets only
  `PATH` and `HOME`, so neither `XDG_STATE_HOME` nor `BERIMBAU_TREES` moves it.
  The empty directory is expected: the workspace hook creates it for a card's
  tree and removes only the tree, not its parent. It is safe to remove with `rmdir ~/.local/state/berimbau/trees/<repository>`, which
  refuses if another card's tree is there: then leave it.
- The trial's events, only when the config has a `[store]` table: they stay in
  that store, and berimbau has no command to remove them. The default store is
  `.berimbau/store`, gone with `.berimbau/`.
- A config file that init created: it stays.

## 5. Real setup

Only with the person's go-ahead for this setup.

First, before you run init, find the command that tests the project: look in the
README, the CI config, the Makefile and the package files. Pass it as
`--test "<command>"`. If you find none, ask the person.

Then run it once in the project and check that it exits 0 before you pass it to
`--test`: a command that fails on a clean tree blocks every card. If it fails,
tell the person and do not wire it until it passes or they give another.
Without `--test`, run the command init reports in `test command:` the same way.

```sh
berimbau init --test "<command>"
```

Add `--platform local` or `--platform github` if the person chose one, or
`--runner none` when there is no claude, pi or agy (then skip the pi and agy
parts and the model; `--test` wires the tests check there too). Run it on the
branch cards should start from: unless `origin` names a default branch, init
takes the current one as the base. Read all of the output, as in step 4:

- `test command:` is what the tests check runs. If it says `not detected`, the
  check passes without testing: ask the person for the command and put it in
  `.berimbau/checks/tests`.
- Never finish setup with the tests check unwired without saying so in your
  final report to the person.
- Settle `auto_take`: the trial's `init` leaves `auto_take = false` in a config
  that stays after the removal. If the person chose it on in step 3, set it to
  `true` there, with their consent. Otherwise leave it.
- Settle the identity again, as in step 4.

The agents run `claude`, as written. For agy:

- In every `.berimbau/agents/*.md` and `.berimbau/checks/*.md` set
  `harness: agy` and `model:` to an agy model name, and follow the limits on
  tools, plugins and spend in `berimbau help agents`.
- The person does any login (`agy login --no-browser`). Never read anything
  under `~/.gemini`.
- An MCP server configured in agy, even a disabled one, refuses every agy run.
  `agy mcp list` must say `No MCP servers configured.`; removing a server is the
  person's choice (`agy mcp remove <name>`).

For pi:

- In every `.berimbau/agents/*.md` and every `.berimbau/checks/*.md` set
  `harness: pi` and `model: <provider>/<id>`. Changing `harness:` alone leaves a
  Claude model name.
- Create `.berimbau/pi/` with the `models.json` that the person provides (see
  `berimbau help agents`), and follow that topic's limits on tools and plugins.
  A run without the directory is refused.
- The person does any login. Copy nothing from `~/.pi`.
- `.berimbau/pi/` is part of the board: berimbau counts its files that are not
  ignored as uncommitted changes. Ignore everything there except what you mean
  to commit, with these two lines in `.gitignore`:

```
.berimbau/pi/*
!.berimbau/pi/models.json
```

- Commit `models.json` only if it holds no key or token. If it does, leave out
  the second line. Never commit a credential file.

Commit the board, then make it active:

```sh
git add .berimbau .gitignore
git commit -m "add berimbau board"
out=$(mktemp); berimbau update --yes >"$out" 2>&1; code=$?; tail -n 3 "$out"; rm -f "$out"; echo "update exit $code"
```

As in step 4, it must print `update exit 0`, and the line before that reads
`flow <id> is active (<event id>)`. If not, run `berimbau update --yes` alone
and read all of it, and do not go on.

`update` follows the branch's upstream. On `github`, and on any branch with an
upstream, the commit must be pushed before `update` sees it: ask before you
push. A repository rule may ask for a pull request instead; then run `update`
after it is merged.

Last, the choice of step 3 to keep the board running: `berimbau service install`
(once per machine: it ticks every registered board, and agents get the PATH of
this shell). On macOS, when Homebrew installed berimbau, it is
`brew services start berimbau`. Otherwise there, or when the machine has no
systemd user services (some WSL setups), tell the person to run `berimbau serve` in a terminal instead, and
to `add` from another one. Without either, `berimbau tick --watch`, or nothing.

## 6. Consent

A card spends tokens only after the person agrees.

- `berimbau add "<title>"` creates a card and takes it in this checkout, so the
  next tick runs it and spends tokens (`tick`, `serve` or the service): add a
  card only when the person agrees.
- For a card that is not taken here, only when the person says so:
  `berimbau take <card>`. The service or `serve` then runs it; without them,
  `berimbau tick --watch`.
- With `auto_take` on, `tick`, `serve` and the service also take the person's
  free cards by themselves (`berimbau help config` says which). `serve` and the
  service tick every registered board.

## 7. Next

To learn more:

```sh
berimbau help start
berimbau help flow
berimbau help cards
berimbau help agents
berimbau help config
```

When a card waits for the person:

```sh
berimbau inbox
berimbau card <card>
berimbau ok <card>
berimbau back <card> <reason>
```

Show them what `inbox` and `card` say. `ok` and `back` are their
decisions.

## 8. Tell the person

End with a message that says what they got. The commands in it are theirs to
use: do not run `add`, `ok` or `back` yourself to show them (steps 6 and 7).

Say that cards now move across the board's steps. Agents run each step, checks
decide when the card moves on, and the board lives in `.berimbau/`.

Give the five daily commands:

- `berimbau add "<title>"`: a new card, which the service or `serve` runs.
- `berimbau status`: where every card is.
- `berimbau inbox`: what waits for them.
- `berimbau ok <card>`: approve it.
- `berimbau back <card> <reason>`: send it back with the reason.

And how to find more: `berimbau help` lists every page, and
`berimbau help search <words>` finds one by words, offline.
