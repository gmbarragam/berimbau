# Vocabulary

The commands, flags, flag values, `initfiles/` entries, TOML keys, and some files and
concepts of berimbau, each once, in English. Card statuses, holds and reasons (`berimbau help
cards`) and the keys of agent `.md` files (`berimbau help agents`) have no rows of their
own here. `TestVocabularyListsEveryName`
(`internal/cli/vocabulary_test.go`) reads the commands, flags, flag values, `initfiles/`
entries and TOML keys from the code and fails on one that has no row here.

Flags are written with their dashes (`--platform`, `-i`), so they do not collide with
concepts. Commands, values, file names and TOML keys are written bare. A term with
several roles has one row that lists them in `kind`.

| term | kind | meaning |
|---|---|---|
| `add` | command; `boards` subcommand | creates a card from the words and takes it here; `boards add` registers a project that has a board, without init |
| `ok` | command | approves a gate or answers an agent's question; the card may be left out when one waits for you |
| `take` | command, concept | a person's consent that this checkout runs a card |
| `back` | command | sends a card back to a step with the reason as feedback |
| `assign` | command | sets the owner of a card or of its step |
| `move` | command | puts a card in a step |
| `stop` | command | kills a card's run and pauses the card |
| `steer` | command, value of `--scenario`, key of `progress.json` | sends a running agent a message without stopping its run; in `progress.json`, when the agent reads one |
| `steered` | event kind | a person's message to a card's agent |
| `allow` | command, value of `--scenario` | lets one card's agents edit named files under `.berimbau/` |
| `allowed` | event kind, JSON key of `card` | a person's grant; the card's granted files |
| `paths` | field of `allowed` | the files granted |
| `by` | JSON key of `card` | who first allowed a file |
| `BERIMBAU_ALLOWED` | environment variable | the granted files, one per line, for agent runs |
| `guard-claude` | runner subcommand | claude's PreToolUse hook that keeps writes off `.berimbau/` |
| `BERIMBAU_STEER` | contract variable | the run's directory of messages, one file each |
| `steers` | field of `claimed`, JSON key of `card` | the pending messages a run was given in its feedback; a card's pending messages |
| `steer_delivered` | field of `run_ended` | the messages the runner delivered |
| `feedback_unread` | key of `meta.json`, field of `run_ended` | no agent read the run's feedback, so its steer messages stay pending |
| `run_limited` | event kind | a usage limit refused the run and the card waits for the reset; in `run_ended`'s place |
| `limited` | outcome of `run_limited` | no agent could run |
| `usage_wait` | hold | the card waits on this machine for a usage limit to reset |
| `cannot_run` | hold, reason of an inbox item | `auto_take` leaves the free card: no agent of its step can run on this machine |
| `can-run` | subcommand of a runner | exit 0 when this machine can run an agent or check file, 75 with the reasons when not |
| `berimbau-runner: can-run` | marker line of a runner file | the runner answers `can-run`; without it, it is never asked |
| `cannot-run` | value of `--scenario` | a card no harness here runs is left free, says why, and is taken once the harness is installed |
| `not_before` | key of `meta.json` | with exit 76, the Unix time from which an agent can run |
| `usage-limit-wait` | `scripts/verify` scenario | a refused card waits, then runs after `back` |
| `FAKE_CLAUDE_RESETS_AT` | environment variable of the fake claude | the `resetsAt` of its limit stream |
| `after_tool` | value of `steer` | read after the current tool |
| `after_turn` | value of `steer` | read after the current turn |
| `delivered` | directory in `BERIMBAU_STEER` | where a runner moves a message the agent has had |
| `cancel` | command | kills a card's run and closes the card |
| `status` | command, `service` subcommand | lists the cards of the board; `service status` says whether the unit runs and how each board last ticked |
| `inbox` | command, concept | what waits for you |
| `card` | command, concept | one piece of work that walks the steps of the board |
| `panel` | concept; value of `--scenario` | what `berimbau` with no arguments opens in a terminal: every registered board, what waits for you first; its keys are `o` ok, `b` back, `a` add, enter opens a card, `p` PR, `q` quit |
| `update` | command | brings the active flow to the upstream's |
| `version` | command | prints the version and commit this binary was built with |
| `upgrade` | command | replaces the installed binary with a build of a clean main checkout, or the latest release, then restarts the active service |
| `--from` | flag | the checkout `upgrade` builds from |
| `upgrade-from` | file | next to `config.toml`: the checkout the first upgrade used |
| `serve` | command | ticks every registered board in turn, forever |
| `--once` | flag | `serve`: one pass over the boards, then exit |
| `serve.json` | file | next to `boards.toml`: the pid, version and commit of the running `serve` |
| `serve-tick` | file | in a board's `.berimbau/runs/`: how the last tick of `serve` went; its mtime is when |
| `flow_behind` | inbox item kind, notifier kind, JSON key of `status` | the upstream's `.berimbau/` is ahead of the board's active flow |
| `fetch_failed` | JSON key of `status` | `serve`'s last fetch of the upstream failed |
| `closed.json` | file | in `.berimbau/runs/cache/<store ID>/`: the folded state of each closed card, local and derived; deleting it costs one full read |
| `upstream.json` | file | in a board's `.berimbau/runs/`: what the last fetch saw of the upstream |
| `head.json` | file | in a run directory: where the run started and the HEAD it had there |
| `same_head` | field of `run_ended` | the run finished with the HEAD it started with |
| `base` | field of an engine event | a digest of the person's events the writer had read when it decided; the fold ignores the decision when others came before it |
| `decided on` | warning text | `ignored <kind> <id>: decided on <base>, the card changed (now <base>)`: an engine decision made before a person's command |
| `concurrent-checkouts` | value of `--scenario` | two checkouts on one store: `ok` then `take`, and a card whose checkout is gone |
| `not_yet_repeated` | card reason | the agent said `not_yet` 3 times in a row with no new commit |
| `run_file_refused` | card reason | a file the engine reads from a run directory was not a regular file; the detail names it |
| `run-file-fifo` | value of `--scenario` | an agent leaves a FIFO as meta.json: the card parks, and tick, stop and cancel return |
| `not-yet-stall` | value of `--scenario` | an agent that always says 75 runs 3 times, then its card parks |
| `notify-board` | value of `--scenario` | one notifier serves two boards, learns which one each event came from and approves it there |
| `landed` | exit class (77), check outcome, flow edge, JSON key of `card_done` | the card's work is already delivered, so the card is done |
| `merged-pr-lands` | value of `--scenario` | a card whose pull request a person merged ends done |
| `flow-behind` | file | in `.berimbau/runs/notify/`: the upstream tree the notifiers were told about |
| `claims.json` | file | in `.berimbau/runs/notify/`: the event id of each claim page a notifier pass has read |
| `service` | command | puts `serve` under `systemctl --user` |
| `boards` | command; JSON key of `boards`, `status --all` and `inbox --all` | lists the registered boards of this machine |
| `pause` | `boards` subcommand | stops new runs on one board |
| `resume` | `boards` subcommand | lets a paused board start runs again |
| `remove` | `boards` subcommand | drops one board from boards.toml |
| `added` | JSON key of `boards add` | whether the project was not registered before |
| `scan` | `boards` subcommand | finds the repositories under a directory; `-i` asks what to do with each |
| `--depth` | flag | how many directories below `<dir>` `boards scan` walks |
| `depth` | JSON key of `boards scan` | the depth the scan walked |
| `registered` | JSON key of `boards scan` | the registered boards under the directory |
| `unregistered` | JSON key of `boards scan` | repositories with a committed board this machine does not know |
| `no_board` | JSON key of `boards scan` | the other repositories |
| `uncommitted` | JSON key of `boards scan` | `board.toml` is on disk and not committed |
| `BERIMBAU_SERVICE` | environment variable | set, even empty, `install.sh` asks nothing |
| `BERIMBAU_SETUP` | environment variable | set, even empty, `install.sh` asks nothing |
| `removed` | JSON key of `boards remove` | whether the board was registered and is now dropped |
| `paused` | TOML key of `boards.toml`; JSON key of `boards`, `status` and `inbox`; board state | the board starts no new run |
| `active` | board state of `boards`; JSON key of a card | the board may start runs; on a card, its running run |
| `state` | JSON key of `boards` | `active`, `paused` or `missing` |
| `running` | JSON key of `boards` and `backup` | how many cards are running; in `backup`, the ids of those whose run had not ended |
| `waiting` | JSON key of `boards` | how many cards wait for a person |
| `install` | `service` subcommand | writes and starts the unit, with the PATH of the installing shell |
| `uninstall` | command; `service` subcommand | the command removes the service unit, the machine state directory and the binary, and keeps the config directory and every project's `.berimbau/`; the subcommand stops and removes the unit |
| `berimbau.service` | unit name | the systemd user unit `service install` writes |
| `VERSION` | file | the release number at the root of the repository |
| `help` | command | explains the topics and the commands |
| `search` | argument of `help` | `berimbau help search <words>`: searches every help page for words |
| `init` | command | writes a new board |
| `notify-desktop` | command | shows one desktop notification for a notifier payload read on stdin |
| `detail` | notifier payload key, JSON key of `inbox` | what the card asks or why it waits |
| `desktop-notify` | value of `--scenario` | a parked card notifies the desktop once |
| `tick` | command, concept | one pass over the board that starts, collects and checks runs |
| `report` | command | a card's merge-decision record, from its events |
| `flow` | command, concept | the active `.berimbau/` definition; the command prints it as data |
| `graph` | command | draws the board |
| `stats` | command | what happened on every registered board in a time window; reads, writes nothing |
| `lessons` | command | the reasons people gave in a window on every registered board, grouped, and whether a check already quotes each; reads, writes nothing |
| `groups` | JSON key of `lessons` | the groups of reasons of a board |
| `copy-store` | command | copies every event page of the board's store into the store another `config.toml` names; never changes the source |
| `backup` | command | writes the board's cards and history to one new file; reads the board and changes nothing |
| `restore` | command; value of `--scenario` | writes the events of a `backup` file into this project's empty board, and registers the board paused |
| `file` | JSON key of `backup` | the absolute path of the file it wrote |
| `only_here` | JSON key of `backup` | one line per unfinished card whose worktree holds work that is on no remote |
| `restored` | JSON key of `restore` | events this run wrote |
| `manifest.json` | file | first in a `backup` file: its format, the identity, the cards that were running, and each event page with its digest |
| `copied` | JSON key of `copy-store` | pages this run wrote |
| `already` | JSON key of `copy-store` and `restore` | pages already in the destination with the same body |
| `ignored` | JSON key of `copy-store` | source pages that are not events |
| `count` | JSON key of `lessons` | how many reasons are in a group |
| `first` | JSON key of `lessons` | the card of a group's first reason |
| `last` | JSON key of `lessons` | the card of a group's last reason |
| `sample` | JSON key of `lessons` | the first reason of a group |
| `checks` | JSON key of `lessons` | the names of the checks whose failed output a group quotes |
| `caught` | JSON key of `lessons` | whether some check is in `checks` |
| `--since` | flag | the length of the window of `stats` and `lessons`, ending now: `72h`, `7d` |
| `since` | JSON key of `stats` and `lessons` | the window's length |
| `from` | JSON key of `stats` and `lessons` | the window's start |
| `to` | JSON key of `stats` and `lessons` | the window's end |
| `missing` | JSON key of `stats` and `lessons`; board state of `boards` | the registered path has no `.berimbau/` |
| `error` | JSON key of `stats`, `lessons` and `boards` | why a registered board does not read |
| `created` | JSON key of `stats` | cards created in the window |
| `done` | JSON key of `stats` | cards that went done in the window |
| `cancelled` | JSON key of `stats` | cards cancelled in the window |
| `runs` | JSON key of `stats` and `card` | in `stats`, runs started in the window; in `card`, one entry per run of the card, the newest last |
| `step`, `attempt`, `outcome`, `duration_ms`, `summary` | JSON keys of a `runs` entry of `card` | the run's step, its attempt, how it ended, how long it took and the first line of its summary |
| `running`, `interrupted`, `cancelled`, `superseded` | `outcome` of a `runs` entry of `card` | beside what `meta.json` outcomes say: not ended and active, not ended and interrupted, ended by `cancel`, ended after the card left the run behind |
| `card-runs` | value of `--scenario` | `card` lists a run past its limit, one that asked for a person and one done |
| `cards_with_runs` | JSON key of `stats` | cards that started a run in the window |
| `max_runs_per_card` | JSON key of `stats` | the most runs one card started in the window |
| `rejections` | JSON key of `stats` | times a person sent a card back in the window |
| `moves` | JSON key of `stats` | moves by a person in the window |
| `stops` | JSON key of `stats` | stops by a person in the window |
| `attempts_exhausted` | JSON key of `stats` | cards parked for running out of attempts in the window |
| `auto_merges` | JSON key of `stats` | auto-merges on main in the window |
| `reverts` | JSON key of `stats` | commits on main that revert an auto-merge in the window |
| `reverts_error` | JSON key of `stats` | why git history could not say (not a repository, no main, a shallow clone); the other counts stand |
| `commit` | JSON key of `stats` | the sha of a revert |
| `of` | JSON key of `stats` | the sha of the auto-merge a revert undoes |
| `pr` | JSON key of `stats` | the pull request number of that auto-merge, or `?` |
| `--json` | flag | output as data |
| `--no-take` | flag | create the card without taking it |
| `--to` | flag | the step a card sent back goes to |
| `--key` | flag of `add` | the caller's name for the card; one key names one card |
| `--answered-by` | flag of `ok` and `back` | who the caller says answered; a claim that grants nothing |
| `key` | JSON key of a card and of `card_created`; value of a `keys/` page tag | the card's `--key` |
| `keys/` | store path | one create-only reservation per card key, holding its `card_created` |
| `answered_by` | JSON key of `approved`, `rejected`, an approval and `sent_back` | the `--answered-by` of that decision |
| `sent_back` | JSON key of a card | the last send-back, when it has an `answered_by` |
| `v` | JSON key of `status` and `inbox` | the version of that output; changes when a field is removed or re-typed |
| `plugins` | help topic | `berimbau help plugins`: the seams for another program |
| `--step` | flag | assign the owner of the step, not of the card |
| `--mine` | flag | only the cards taken here |
| `--all` | flag | every registered board; in `status`, also every card of each, the finished ones last; in `help search`, every matching page |
| `--done` | flag | `status` lists the cards done or cancelled in the last 24 hours too |
| `--closed` | flag | `status` lists every done and cancelled card too |
| `--pr-body` | flag of `report` | the report cut to fit GitHub's limit for a pull request body, saying what was cut |
| `pr-body` | value of `--scenario` | a card whose report is above that limit: `report --pr-body` fits it |
| `waits for you` | `status` group and summary | the cards `awaiting_human` |
| `queued` | `status` group and summary | the cards `idle` or `interrupted`: a tick goes on with them |
| `stopped or failed` | `status` group | the cards `stopped` or `failed` |
| `hidden` | `status` footer | the finished cards `status` counts and does not list |
| `waiting for room` | `status` line under a card | an idle card with no hold that this checkout has no capacity for |
| `setup` | help topic | `berimbau help setup`: the guide a coding agent follows to install and set up berimbau, `docs/agent-setup.md` |
| `boards.toml` | file | next to `config.toml`: the registry of the boards on this machine |
| `[[board]]` | TOML table | one registered board in `boards.toml` |
| `path` | TOML key of `boards.toml`; JSON key of `stats`, `lessons` and `boards` | the absolute project root of a registered board |
| `config` | TOML key of `boards.toml`; JSON key of `copy-store` | optional absolute path of the `config.toml` this board runs with, for `serve` and `--all`; default the machine's. In `copy-store`, the destination config |
| `max_wip` | TOML key of `boards.toml` | optional cap of the board's units of the machine's `wip` |
| `workspace.lock` | file (`.berimbau/runs/<card>/workspace.lock`) | a flock held, with no wait, for the length of one workspace hook run of that card: two ticks never run its hook at once. Local to the checkout; no event |
| `launch.lock` | file | in the state directory (`$XDG_STATE_HOME/berimbau`): the machine lock a tick holds while it counts the other boards and launches |
| `wake` | file | in the state directory: its mtime says a command wrote an event, so `serve` ticks without waiting out its interval; a hint, never state |
| `-i` | flag | short for `--interactive` |
| `--interactive` | flag | act on inbox items with one key; in `boards scan`, ask what to do with each repository |
| `--yes` | flag | do not ask for confirmation |
| `--watch` | flag | keep ticking |
| `--interval` | flag | the pause between the ticks of `--watch` |
| `--forever` | flag | keep watching when nothing is left to do |
| `--platform` | flag | the platform whose template `init` writes |
| `--runner` | flag | what runs the agents of a new board |
| `--test` | flag | the test command of a new board |
| `--evidence` | flag | the command that shows a change working |
| `--evidence-paths` | flag | the paths whose changes need evidence |
| `--card` | flag | the card whose trail `graph` marks |
| `--format` | flag | the kind of drawing `graph` prints |
| `local` | value of `--platform` and of `--scenario`, directory of `initfiles/` | a repository used with git alone; you merge the branch |
| `github` | value of `--platform` and of `--scenario`, directory of `initfiles/` | a repository hosted on GitHub; a card ends with a pull request |
| `scripts/verify` | file | builds berimbau from the checkout and takes a card to done in throwaway directories |
| `--scenario` | flag of `scripts/verify` | what it runs |
| `--keep` | flag of `scripts/verify` | keep its temporary directory |
| `--shard` | flag of `scripts/verify` | `K/N`: run part K of N of the chosen scenarios |
| `--list` | flag of `scripts/verify` | print the chosen scenarios and build nothing |
| `--verbose` | flag of `scripts/verify` | print every line of the scenarios that pass, too |
| `scripts/gate-summary` | file | runs a command of the gate and, when it fails, ends its output with the failing lines |
| `scripts/test-value` | file | mutates one package and says which tests fail for each mutant: each test's kills and unique kills |
| `--sample` | flag of `scripts/test-value` | run only this many random mutants |
| `--seed` | flag of `scripts/test-value` | the seed of `--sample` |
| `--out` | flag of `scripts/test-value` | the file the report is written to |
| `--timeout` | flag of `scripts/test-value` | the limit for each mutant's test run |
| `--max-mem` | flag of `scripts/test-value` | the memory cap of each mutant's test run |
| `memory` | status of a `scripts/test-value` row | the mutant's test run passed the memory cap and was killed |
| `interrupted` | status of a `scripts/test-value` row | the run was stopped while this mutant ran |
| `store-switch` | value of `--scenario` | a card of one store must be gone after `[store] root` changes (#34) |
| `.github/workflows/ci.yml` | file | runs the gate and the release and install checks on every pull request and on main |
| `ci` | GitHub Actions workflow | the workflow of `.github/workflows/ci.yml` |
| `tests` | job of the `ci` workflow, check of this repository's board | the job is green only when every `gate` part passed, the check runs `make quick` |
| `scripts/ci-gate` | file | the verdict of the `tests` job on the result of the `gate` parts |
| `Makefile` | file | this repository's checks, run by the board and CI |
| `quick` | target of `Makefile` | `make all` without `-race`, unchanged packages from Go's test cache; the board's `tests` check |
| `changed` | target of `Makefile`, value of `--scenario` | `go test` with its cache on the packages that differ from `origin/main` and their importers, for use while working, not the gate; the scenario runs the target in a small module |
| `scripts/changed` | file | the program of `make changed` |
| `scripts/test-tmp` | file | prints where the tests put temporary files: in memory when `/dev/shm` has room |
| `test` | target of `Makefile` | the product's tests and the runner's Python unit tests |
| `rules` | target of `Makefile` | the tests of the repository's own rules (`AGENTS.md`) |
| `verify` | target of `Makefile` | runs `scripts/verify` |
| `static` | target of `Makefile` | gofmt and `go vet` for linux and darwin |
| `VERIFY_SHARD` | variable of `Makefile` | `K/N`: `make verify` runs that shard only; the environment does not set it |
| `build` | target of `Makefile` | the binary with its commit's version; `BIN` names the file |
| `BIN` | variable of `Makefile` | where `make build` writes the binary; `berimbau` by default |
| `build-versions` | value of `--scenario` | builds commits of a throwaway clone and checks `min_engine` orders their versions |
| `-make` | flag of `go test ./scripts` | also run the `Makefile`'s targets |
| `.github/workflows/release-pr.yml` | file | keeps the release pull request up to date on every push to main |
| `release-pr` | GitHub Actions workflow, value of `--scenario` | the workflow of `.github/workflows/release-pr.yml`; the scenario runs `scripts/release-pr` on the answer of `release-next` |
| `scripts/release-pr` | file | what the `release-pr` workflow does with the pull request, and its body |
| `plan` | argument of `scripts/release-pr` | prints `open`, `update`, `close` or `nothing` |
| `body` | argument of `scripts/release-pr` | lists the `feat` and `fix` commits read on stdin |
| `release/next` | git branch | the branch of the release pull request, rebuilt from main on each run |
| `claude` | value of `--runner`, directory under `initfiles/` | agents are Markdown files run by the Claude kit |
| `none` | value of `--runner`, directory under `initfiles/`, value of `gate` | no runner: scripts that only echo; no gate |
| `mermaid` | value of `--format` | a Mermaid diagram |
| `dot` | value of `--format` | a Graphviz diagram |
| `text` | value of `--format` | a drawing for the terminal |
| `shared` | directory of `initfiles/` | the files both templates have |
| `all` | directory of `initfiles/shared/`, target of `Makefile` | the files every runner has; the target is the whole gate, also what plain `make` runs: gofmt, `go vet`, then `test`, `rules` and `verify` |
| `harness` | concept, key of an agent `.md` file | the agent CLI the runner runs an agent or a `.md` check with, chosen per agent: `claude`, `pi` or `agy` |
| `sandbox` | key of an agent `.md` file, `meta.json` key, value of `--scenario` | the sandbox every harness call of the run goes into; absent means none |
| `sandbox_hosts` | key of an agent `.md` file | the hosts the sandbox lets the calls reach |
| `ai-jail` | value of `sandbox` and of `--sandbox` | the sandbox program the runner wraps a harness call in |
| `--sandbox` | flag of `scripts/verify` | with `--harness`, the real run goes inside that sandbox |
| `board.toml` | file | the board: its steps, agents, checks and limits |
| `auto-merge` | file, value of `--scenario`, directory of `initfiles/` | `.berimbau/auto-merge` of this repository's board and of a board `init --auto-merge` writes: the policy the `merge` step reads from the base branch on origin; the scenario runs that step on real cards |
| `--auto-merge` | flag | `init` writes the merge step, its door script and its policy, off |
| `init-auto-merge` | value of `--scenario` | a card goes through the board `init --auto-merge` wrote, off and then on |
| `boards-scan` | value of `--scenario` | `boards scan`, `scan -i` on a terminal, `boards add` and `boards remove` |
| `init-guided` | value of `--scenario` | a bare `init` on a terminal, Enter on every question, ends with a committed board, an active flow and a trial card done |
| `init-picker` | value of `--scenario` | a bare `init` on a terminal with `TERM` set picks the platform, the runner and the commit from lists |
| `two-way-door` | file, entry of `initfiles/auto-merge/` | the script that says whether a change is cheap to revert: `scripts/two-way-door` here, `.berimbau/two-way-door` in a board `init` wrote |
| `merge` | step id | merges the pull request of a two-way door while auto-merge is on |
| `merger` | agent | the script agent of the `merge` step |
| `spike` | step id | of this repository's board: an agent answers a question with evidence, and a person asks again or ends it |
| `spiker` | agent | the agent of the `spike` step |
| `merged` | check | the pull request of the current branch is merged |
| `enabled` | `auto-merge` key | whether the board merges two-way doors itself |
| `review_by` | `auto-merge` key | the last day it merges; a person then sets a new one |
| `stop_on_revert` | `auto-merge` key | whether a revert of an auto-merge on main stops merging |
| `config.toml` | file | this machine's settings |
| `min_engine` | `board.toml` key | the oldest engine that may run the board |
| `runner` | `board.toml` key, concept | the program that runs Markdown agents and checks |
| `workspace` | `board.toml` key, `config.toml` key, concept | the hook that gives each card its own work tree; in `[store]`, the ai-memory workspace |
| `deps` | file (`.berimbau/deps`) | optional: the project's dependency step, run by the workspace hook in each card's tree |
| `defaults` | `board.toml` key | limits for every step |
| `step` | `board.toml` key, concept | one column of the board |
| `id` | `board.toml` key | the name of a step |
| `agents` | `board.toml` key | the agents of a step; the first whose `when` passes runs |
| `name` | `board.toml` key, `config.toml` key, JSON key of `boards` | the name of an agent or of a notifier; of a board, its directory's base name (its path when shared) |
| `when` | `board.toml` key | the checks that choose an agent |
| `params` | `board.toml` key | values passed to an agent or a check |
| `isolated_home` | `board.toml` key | give the agent its own `HOME` |
| `enter` | `board.toml` key | checks before a step's agent runs |
| `exit` | `board.toml` key | checks after a step's agent is done |
| `check` | `board.toml` key, concept | a program that says whether work may move on |
| `gate` | `board.toml` key, concept, job of the `ci` workflow | where a card waits for a person's decision; the job is the parts of `make all`, run side by side |
| `owner` | `board.toml` key, concept | the person who decides a gate or a card |
| `role` | `board.toml` key | labels a step in reports |
| `next` | `board.toml` key; JSON key of `copy-store` and `restore` | the step after this one; in `copy-store`, what to do to switch the board to the destination; in `restore`, what to do to go on with the cards |
| `requires` | `board.toml` key | what a machine needs to run the step |
| `max_attempts` | `board.toml` key | agent runs per visit to a step |
| `max_resumes` | `board.toml` key | times a lost run is picked up again |
| `timeout` | `board.toml` key, `config.toml` key | time limit of an agent run or of a notifier |
| `check_timeout` | `board.toml` key | time limit of one check |
| `on_exhausted` | `board.toml` key | what happens when attempts run out |
| `weight` | `board.toml` key | units of `wip` a card of the step occupies; 0 takes none |
| `weightless` | JSON key of `status` | the cards running or checking here in a step of weight 0; left out when none |
| `repos` | `board.toml` key, value of `--scenario` | the repositories cards work in, one board over several; the scenario runs a card in each of three |
| `repo` | JSON key of `status` and of `card_created` | a card's repository, a name of `[repos]` |
| `default` | `board.toml` key in `[repos]` | the repository of a card added with no `--repo` |
| `remote` | `board.toml` key in `[repos]` | a repository's git address; the entry without one is the hub |
| `hub` | concept | the project that holds the board, among the repositories of `[repos]` |
| `--repo` | flag of `add` and `init` | the card's repository; for `init`, `<name>=<remote>` of another repository |
| `--repo-test` | flag of `init` | `<name>=<command>`, another repository's test command |
| `BERIMBAU_REPO` | variable of jobs and of the workspace hook | the card's repository |
| `BERIMBAU_REPO_REMOTE` | variable of jobs and of the workspace hook | its git address; absent for the hub |
| `BERIMBAU_REPO_TEST` | variable of jobs | its test command |
| `clones` | directory of the state directory | the workspace hook's clone of each other repository |
| `identity` | `config.toml` key | who is acting, as `github:<login>`, or `local:<user>` when `init` found no gh login |
| `machine` | `config.toml` key; JSON key of `status --all --json` | the name of this machine; in the JSON, `{"used", "wip"}`: the units the boards use of the machine's `wip`, and `error` when the machine config does not load; `service status --json` has `machine_error` for the same |
| `consent` | `config.toml` key | whether a take covers a card or one step |
| `kill_grace` | `config.toml` key | time between TERM and KILL |
| `run_tasks_max` | `config.toml` key | the most tasks one run's cgroup scope may hold; 0 is no limit |
| `run_cpu_percent` | `config.toml` key | the scope's CPU quota in percent of one CPU; 0 is off |
| `containment` | concept; line of `status <card>` and of supervisor.log | whether a run lives in its own systemd scope, `on` or `off (<reason>)` |
| `contain_off` | JSON key of proc.json | why containment is off |
| `reaped` | JSON key of exit.json | processes besides the agent the end-of-run kill found in the run's scope |
| `task_limit` | JSON key of exit.json | the `run_tasks_max` a run hit; absent when it did not |
| `BERIMBAU_CONTAIN_OFF` | variable of the command that starts runs; of the supervisor | set, it turns containment off; Launch also passes the reason to the supervisor in it |
| `BERIMBAU_CONTAIN_SCOPE` | variable of the supervisor | the unit name of the systemd scope Launch made for this run: the only cgroup the supervisor empties at the run's end |
| `inline_wait` | `config.toml` key | how long a tick waits for checks |
| `wip` | `config.toml` key | capacity of a checkout, in step weights; in the machine config, of the whole machine |
| `reserve_after` | `config.toml` key | how long a card waits for room before it holds newer ones back |
| `auto_take` | `config.toml` key | let `tick` take the free cards that fit |
| `update_check` | `config.toml` key | let `status`, `inbox` and `card` say a newer release is out (default true) |
| `BERIMBAU_NO_UPDATE_CHECK` | environment variable | set and not empty, nothing checks for a newer release or says one is out |
| `store` | `config.toml` key, concept | where the board's events live |
| `kind` | `config.toml` key | the type of the store: `file`, `sqlite` or `ai-memory` |
| `sqlite` | value of `kind` in `[store]`; value of `--scenario` | keeps the events in one SQLite file, `board.db` |
| `board.db` | file | in the root of a `sqlite` store: every event of the board; SQLite keeps `board.db-wal` and `board.db-shm` beside it |
| `root` | `config.toml` key; JSON key of `boards scan` | the directory of a `file` or `sqlite` store; the real path of the scanned directory |
| `url` | `config.toml` key | the ai-memory server |
| `project` | `config.toml` key | the ai-memory project of the board |
| `key_file` | `config.toml` key | the file with the ai-memory key |
| `env` | `config.toml` key | environment variables passed through |
| `notifier` | `config.toml` key, concept | a program told about the events that concern you |
| `argv` | `config.toml` key | the command of a notifier |
| `kinds` | `config.toml` key; JSON key of `lessons` | the event kinds a notifier wants; in `lessons`, a group's reasons counted by the kind of event that carried them |
| `about` | `config.toml` key | whose events a notifier gets |
| `self` | `config.toml` key | also send the events you wrote |
| `agent` | concept | a program that does the work of a step |
| `model` | concept | the language model an agent runs on |
| `board` | concept, notifier payload key | the steps cards walk, defined in `.berimbau/`; in the payload, the project root of the event's board, absolute, symlinks resolved |
| `platform` | concept | where the repository is hosted |
| `template` | concept | the set of files `init` writes for a platform |
| `run` | concept | one execution of one agent for one card |
| `attempt` | concept | a run that counts against `max_attempts` |
| `event` | concept | one recorded fact about a card or the board |
| `BERIMBAU_TRACE` | environment variable | a directory: set, each berimbau process writes one file of timed spans there (`docs/trace.md`); unset or empty, nothing is recorded |
| `spantrace` | package, concept | the recorder of those spans; a span has a name and integer attributes, both constants |
| `<unix ns>-<pid>.jsonl` | file name | the trace file of one process, in the `BERIMBAU_TRACE` directory |
| `command`, `log.list`, `log.cards`, `fold` | span names | one run of a command; the store listing; the reading of the cards; the folding of their records |
| `store.above.list`, `store.above.list_under`, `store.above.names`, `store.above.create` | span names | the store calls the engine makes, in front of the cache |
| `store.below.list`, `store.below.list_under`, `store.below.names`, `store.below.create` | span names | the calls the cache passes on to the backend |
| `pages`, `page_ns`, `below_pages`, `below_page_ns`, `rows`, `cards`, `events`, `exit` | span attributes | integers: page reads counted on a span and their time (above the cache, below it), rows listed, cards read, records folded, the exit code of a process |
| `tick`, `poll`, `sleep` | span names | one tick of `tick`, `tick --watch` or `serve`; an idle poll of `tick --watch --forever`; the wait between two passes |
| `lock.wait.project`, `lock.held.project`, `lock.wait.machine`, `lock.held.machine`, `lock.wait.hook`, `lock.held.hook`, `lock.wait.notify`, `lock.held.notify` | span names | the wait for a lock and the time it is held; the kind of lock is in the name, never its path |
| `git`, `hook`, `check`, `notify.process` | span names | a process the engine starts or waits for: each call of git, workspace hook, check and notifier; each carries `exit` |
| `run.launch`, `run.settle` | span names | the claim to the supervisor start of a run; settling a run |
| `act.drop_job`, `act.close_orphan`, `act.adopt`, `act.lose_launch`, `act.finish`, `act.interrupt`, `act.backstop`, `act.run_check`, `act.prepare_workspace`, `act.release_workspace`, `act.wait_check`, `act.record_check`, `act.advance`, `act.done`, `act.land`, `act.park`, `act.launch` | span names | one per act of a tick, named for its action |
| `trace-summary` | script | `scripts/trace-summary <dir>`: per-name count, total and self time of a trace directory, and the share of each root that no child explains |
