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
go build -o berimbau ./cmd/berimbau   # Go 1.27 or newer
```

Put the binary on your `PATH`. The engine needs nothing else. The Claude
runner kit (the default agents of `berimbau init`) also needs `python3` 3.9+
and the `claude` CLI.

## Five minutes, no model cost

In any git repository:

```sh
mkdir -p ~/.config/berimbau
echo 'identity = "github:your-login"' >> ~/.config/berimbau/config.toml

berimbau init --runner none            # a board whose agents only echo
git add .berimbau .gitignore && git commit -m "add berimbau board"
berimbau update --yes                  # make the committed board active
berimbau new "first card" --take       # create a card, run it here
berimbau tick --watch                  # runs plan and build, stops at the review gate
berimbau approve <card>                # pass the gate
berimbau tick --watch                  # done
berimbau report <card>                 # what happened, from the events
```

`berimbau tick --watch --forever` stays running instead: it idles at the gate
and picks up your `approve` or `reject` without a restart.

For real agents, run `berimbau init` (Claude runner) instead and edit the
agent files in `.berimbau/agents/`.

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

`berimbau flow --json` prints your board as data: its steps and every way a card
moves between them. `berimbau graph` draws it as Mermaid, dot or terminal text,
and `--card <card>` marks where that card has been.

The design is in `docs/v1-brief.md` (what and why) and
`docs/v1-engine-core.md` (how).

`kit/tclock/` is an optional read-only widget that shows the board on the `tclock`
terminal clock.

## State

Version 1 is in use on a real project: more than 30 cards driven end to end
(plan, build, pull request, review, validate) with the Claude runner kit. What
is known to be missing:

- `tick --watch` runs in your terminal; there is no daemon or service unit.
- The ai-memory store works but was not measured under load, and it reads the
  whole board on each pass.
- The notifier pass still scans every card.
- The tclock widget (build step 7) is not built.
- Claude Code itself sometimes refuses a command an agent is allowed to run;
  the agent then ends with `needs_human`, and `berimbau approve` or
  `berimbau reject` moves it on (see `berimbau help cards`).

## Tests

```sh
go vet ./... && GOOS=darwin go vet ./... && go test -race ./...
```
