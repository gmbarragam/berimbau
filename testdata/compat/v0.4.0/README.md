# The frozen v0.4.0 board and command line

The release pull request writes this folder: `scripts/freeze-release 0.4.0` builds the
checkout being released and drives it through the steps below. Until `v0.4.0` is tagged, the
folder follows main. From the tag on, **never edit anything here**: these files are what
berimbau v0.4.0 wrote, and every later engine must run them. A test that fails on them is a
change that breaks a person who upgrades: fix the change. A renamed command or flag gets a row in
`internal/cli/deprecation.go`.

## Source

The binary is built from the checkout the release pull request is made from:

```
go build -ldflags "-X berimbau/internal/engine.Version=0.4.0 -X berimbau/internal/engine.Commit=<short sha>" ./cmd/berimbau
```

No commit is named here: two runs of the script on one commit write the same bytes.

## What wrote it

In a throwaway HOME, XDG directories and `BERIMBAU_CONFIG` (`config.toml`, written first), in a new
repository holding `README.md`, driven by `scripts/freeze-release.py`:

1. `git init -q -b main`
2. `berimbau init --runner none --platform local --test true`
3. By hand, in `.berimbau/`: a stub `runners/stub`; in `board.toml`, `min_engine`, `runner`,
   `weight` in `[defaults]`, and every step key on `plan`, `gate = "human"` among them.
4. The commit below, then `berimbau update --yes`.
5. `add "a finished card"`, `tick` to its gate, `ok`, `tick` until done.
6. `add "a card at the plan gate"`, `tick` to its gate.
7. `add --no-take "a card nobody took"`.

`project/.berimbau/` is that tree without `runs/` and `store/`; `project/gitignore` is init's
`.gitignore`; `store/` is `.berimbau/store/`; `cli.txt` is v0.4.0's commands, subcommands and
flags (`go run ./scripts/cli-surface`); `commit` is the commit `update` recorded.

The script scrubs what differs between two runs: every card, event, run and claim id becomes one
numbered in the order the events happened, every stamp is a fixed instant of that order, and
durations, process ids and the checkout id are zero. Each engine decision's `base` is computed again
from the new ids, and the script opens a copy of the folder and stops if a card does not fold
with no warning to where the steps left it.

## Using a copy

Copy `project/`, rename `gitignore` to `.gitignore`, keeping file modes; put `store/` at
`.berimbau/store/` and `config.toml` where `BERIMBAU_CONFIG` names it. Then commit:

```
GIT_AUTHOR_NAME="berimbau compat" GIT_AUTHOR_EMAIL=compat@example.invalid
GIT_AUTHOR_DATE="2026-01-01T00:00:00 +0000"
GIT_COMMITTER_NAME="berimbau compat" GIT_COMMITTER_EMAIL=compat@example.invalid
GIT_COMMITTER_DATE="2026-01-01T00:00:00 +0000"
git init -q -b main
git add .berimbau .gitignore README.md
git commit -q -m "frozen v0.4.0 board"
```

The commit is the one in `commit`, the one `update` recorded, so no card is held for a changed
board.

## Keys left out

Of `board.Board` and `config.File`, only what needs ai-memory: `store.url`, `store.workspace`,
`store.project` and `store.key_file`.
