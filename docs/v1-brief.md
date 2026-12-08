# berimbau — v1 brief

Status: design agreed on 2026-12-03, nothing built. This file is the only input for the new repository. Use it to plan the definitions with `/pstack:architect`. The decisions that led here, with their evidence, are in `.audit/card-history.tsv`, next to this file in the old design folder.

The name comes from capoeira: in the roda, the berimbau sets the rhythm, calls players in and stops the game, but never plays.

## 1. Problem and goal

Skills and personal modes already tell an agent **how** to work. What's missing is the layer that decides **when** an agent runs, **with which tools**, and **what must be true** for work to move on. Today a person does that by hand, session by session.

berimbau is a small engine that provides that layer. A card (an idea) moves across a board of steps, and agents run each step in headless sessions:

```
idea → plan → task → build + PR → review ⇄ fix (capped) → validate → shipping
```

People step in only at the gates they configured. Merge and deploy stay with a person.

**berimbau is only the structure.** The engine knows nothing about Claude, GitHub, ai-memory or particular skills. Everything plugs in from outside as executables.

## 2. Scope

**v1:**
- One developer on one machine, tested on personal projects.
- Linux, macOS and WSL.
- ai-memory is the event store from the start. v1 uses the developer's local server.
- No v1 choice may block a later shared board where several people run cards on their own machines.

**Out of v1, but the design must not block it:**
- Shared ai-memory server and team boards.
- Several cards at once (a workspace per card, WIP limits).
- Several tasks per card and epics.
- Live push notifications.
- Native Windows.
- Interactive board UI and a tclock fork.
- Engine-side cost limits.
- Optional supervisors (systemd, launchd).

## 3. Concepts

- **Board:** the steps and their order, defined in `.berimbau/` in the project's git.
- **Step:** one column. It holds:
  - agent entries, each with optional `when` conditions;
  - enter checks and exit checks;
  - an optional human gate;
  - a default owner;
  - limits: attempts, timeout, resumes;
  - machine requirements.
- **Card:** a request, written as free text by a person or an agent. In v1 one card is one task, and the plan step writes that task into the card.
- **Run:** one execution of one agent for one card in one step, on one machine.
- **Event:** one immutable fact, for example "step entered", "run ended", "approved" or "assigned". **The event log is the only source of truth**, and a card's state is computed from it.
- **Flow version:** the git tree hash of `.berimbau/` (`git rev-parse HEAD:.berimbau`).
- **Owner:** the person (a GitHub login) responsible for a gate or for the whole card.

## 4. Who owns what

| Part | Owner | Form |
|---|---|---|
| States, tick, attempts, timeouts, resumes, gates, events, CLI | **engine** (own repository, one binary) | code |
| Board, agents, checks, board skills and plugins, board MCP config | **the project**, `.berimbau/` in git | changed only by a reviewed PR |
| Cards' event history, claims, assignments, active flow version | **ai-memory** (store) | one page per event |
| Run material (stream, progress, private files) | **the machine that ran it** | `.berimbau/runs/`, outside git |
| Claude runner (agent.md → `claude -p`), capture hook, scribe | runner kit, **copied into** `.berimbau/` | executables |
| Notifiers (desktop, tclock; later GitHub, webhook relay) | executables listed in the machine's `config.toml` | executables |
| Identity, store URL and key, notifiers, consent mode | **the machine**, `~/.config/berimbau/config.toml` | local file |
| Personal skills (`my-skills`, pstack, rules) | the person | **never reach board runs** |

How to tell the boundary held: the engine's tests run with fake agents only (`true`, `false`, `sleep`, one-line scripts) and a file-based fake store. If a test needs Claude, git, `gh` or a server, the boundary leaked. The exceptions are the tests of the adapters themselves (`internal/flow/gitrepo` with git, `internal/store/aimemory` with a server it starts) and of `kit/`, which the engine build never depends on.

## 5. Flow definition (`.berimbau/`)

```
.berimbau/
  board.toml
  agents/<name>          # executable, or agent.md + shared runner
  checks/<name>          # executable, or check.md + shared runner
  plugins/<kit>/         # board skills, loaded with --plugin-dir; copied in by PR, source and version recorded
  mcp.json               # the only MCP servers board runs get
```

Sketch of one step (the exact shape is for `/pstack:architect`):

```toml
min_engine = "0.1.0"

[[step]]
id = "review"
agents = [
  { name = "reviewer-ui", when = [{ check = "touches-frontend" }] },
  { name = "reviewer" },                       # first entry whose `when` checks all pass runs
]
enter = [{ check = "pr-exists" }]              # fail → card waits for a human, agent does not run
exit  = [{ check = "tests-pass" }]
gate = "human"                                 # none | human
owner = "github:login"                         # default owner of this step's gate
next = "validate"
max_attempts = 3
max_resumes = 2
timeout = "30m"
requires = ["claude>=2", "plugin:board-kit"]   # recorded in v1, enforced once the board is shared
```

The **review ⇄ fix loop**: the reviewer is the exit check of the fix step. If the review finds problems, the check fails, its output goes back to the fix agent as feedback, and the agent runs again, up to `max_attempts`. When the cap is reached, the card goes to `awaiting_human` with the reason attached.

## 6. Agent and check contract (version 1)

The contract belongs to the engine. Agents and checks only implement it.

**Environment:** the engine passes a clean environment: only `PATH`, `HOME`, `BERIMBAU_*`, and the variables `config.toml` allows for that specific agent or check. Stdin is `/dev/null`. Each run gets its own process group. An agent that reads outside text (issues, the web) gets its own `HOME` with no credential files; to run a model it carries one model-only token in its environment, which its own tools can read.

| Variable | Content |
|---|---|
| `BERIMBAU_CONTRACT` | `1` |
| `BERIMBAU_PROJECT` | project root, also the working directory unless a workspace hook gives the card its own (`BERIMBAU_WORKSPACE`, prepared by the board's `workspace` hook) |
| `BERIMBAU_CARD_ID`, `BERIMBAU_CARD` | card id and the path of the card text |
| `BERIMBAU_STEP` | step id |
| `BERIMBAU_RUN_ID`, `BERIMBAU_RUN_DIR` | current run (for a check, the agent's last run in this step) |
| `BERIMBAU_ATTEMPT` | attempt number, starting at 1 (agent only) |
| `BERIMBAU_FEEDBACK` | file with the reason for going back (failed check output or reject text), when there is one |
| `BERIMBAU_RESUME` | the previous run's `resume_token`, when resuming an interrupted run |
| `BERIMBAU_APPROVALS` | JSON file with the card's valid approvals |
| `BERIMBAU_PARAMS` | TOML file with this entry's params from `board.toml` |

Also set: `BERIMBAU_TIMEOUT` (whole seconds), `BERIMBAU_CONFIG` (the engine's `config.toml`) and, for a check, `BERIMBAU_JOB_DIR`, where it may leave its spend in `usage.json`. `meta.json` also takes `models` (usage per model) and `text` (summary, decisions, changes, card).

**Exit codes:**

| Code | From an agent | From a check |
|---|---|---|
| 0 | done; run the exit checks | passed |
| 75 | not yet; run again next tick without using an attempt | not yet (for example CI pending); check again next tick |
| 76 | needs a human; the card goes to `awaiting_human` | needs a human |
| other | failed; uses up one attempt | failed; its stdout and stderr become `BERIMBAU_FEEDBACK` |

**`$BERIMBAU_RUN_DIR/meta.json`** is optional. The engine stores these fields but never interprets them or runs them:
- `resume`: text for a person to copy, such as `claude --resume <id>`.
- `resume_token`: opaque text, passed back as `BERIMBAU_RESUME` when the run is resumed.
- `fingerprint`: opaque text an approval is tied to, such as the HEAD hash. A check compares it with the current state.
- `usage`: `{tokens_in, tokens_out, cache_read, cache_write, cost, model}`.

**`$BERIMBAU_RUN_DIR/progress.json`** is optional and updated live. `status` shows it.

## 7. Events and storage

**Event shape (sketch):**

```json
{ "id": "<ULID>", "ts": "...", "card": "<ULID>", "kind": "...", "step": "...", "run": "<ULID>|null",
  "actor": { "kind": "human|agent|engine", "id": "github:login|agent-name|engine", "machine": "..." },
  "engine": "<version>", "flow": "<.berimbau tree hash>", "data": { } }
```

**Kinds (initial):**
- Card: `card_created`.
- Steps: `step_entered`.
- Runs: `claimed`, `run_started`, `run_ended` (with the run record, §9), `check_result`, `interrupted`, `resumed`.
- People: `approved`, `rejected` (with reason), `moved`, `stopped`, `cancelled`, `assigned` (to, scope = card|step).
- Board: `flow_version_set`, `member_added`.

**Store in ai-memory**, in its own workspace and project per board:
- Each event is a page at `cards/<card>/events/<ULID>.md`, written with `create_only: true`, `pinned: true`, tier `semantic` and no `expires_at`. Pages written this way are never removed by the forget sweep.
- **A claim** is a `create_only` page at `cards/<card>/claims/<epoch>-<n>.md`, a slot every contender computes from the log, with the run id inside. The first writer wins, and launches only if the card, read again, shows its run active.
- **Authorship comes from the server** (the person's `aim_` key), not from the event body. berimbau must write with a **per-person key**, never the root token, because root writes carry no author.
- **Tamper rule:** an event page with more than one version is treated as tampered, and its first version counts. A plain write can overwrite a page, but the server keeps the old version along with its author. It cannot always return the old body (the page is then skipped), and a delete followed by a new write leaves one version, which only a machine that cached the original can catch.
- **Reading:**
  - `GET /api/v1/workspaces/{w}/projects/{p}/pages` lists everything, sorted by path, with no pagination.
  - `GET .../recent?updated_since=…&cursor=…` is the "changed since" feed.
  - The server must run with `--enable-api`.
- **Writing:** MCP `memory_write_page` over `POST /mcp` (stateless JSON-RPC; no `initialize` call needed).
- **State** is computed by replaying events. Any local copy is only a cache.
- **Offline:** if the server can't be reached, the board stops advancing. A run in progress finishes, and its events are sent when the server is back.

**Store interface:** the engine writes and reads events in exactly one place. It has two implementations: ai-memory (real use) and files (tests and offline development).

## 8. Card lifecycle

Statuses: `idle`, `running`, `awaiting_human`, `interrupted`, `stopped`, `failed`, `cancelled`, `done` (shipping, ready for a person to merge).

**`berimbau tick`** goes through the board once and doesn't block:
- A card `running` with a dead pid (checked by pid **and** start time) becomes `interrupted`. It is resumed with `BERIMBAU_RESUME`, without using an attempt, up to `max_resumes`. After that it waits for a human.
- A run past its timeout gets TERM, then KILL, sent to its process group, and counts as a failed attempt.
- A card `idle` in a step with agents goes through the consent and flow checks (§10), then the enter checks. Then it picks the first agent whose `when` checks pass, claims the card and starts the run detached.
- A finished run gets its exit checks, then the exit code rules apply. A pass leads to the gate, or straight to `next`.
- When attempts run out, the card goes to `awaiting_human` (or `failed` if configured), with the reason.
- `reject` and `move` reset attempts and remove the approvals for that step.

## 9. Runs and what is kept

**Launch:** a detached per-run supervisor (`berimbau __run`) starts the agent in its own process group and leaves `exit.json`. No long-running service is needed. Survival comes from **resume**, not from keeping the process alive. The engine records the pid and start time.

**Commands:**
- `stop`: kills the group; the card stays in its step, paused.
- `cancel`: kills the group and closes the card.
- `attach`: pauses the headless run and opens `claude --resume` interactively, so a person can take over.

**Claude runner** (shared executable, copied into `.berimbau/`). It runs:

```
claude -p --model … --output-format stream-json --verbose       # prompt (card, feedback) on stdin
  --append-system-prompt-file <intent> --permission-mode dontAsk --max-budget-usd …
  --setting-sources project,local          # no personal settings, rules, skills or hooks
  --strict-mcp-config --mcp-config .berimbau/mcp.json   # removes claude.ai connectors
  --plugin-dir .berimbau/plugins/<kit>     # board skills only
  --settings <capture hook>                # SessionEnd hook
  --session-id <uuid> | --resume <BERIMBAU_RESUME>
  --disallowedTools / --tools …            # --allowedTools only pre-approves; it does not restrict
```

- While it runs, the runner reads `stream.jsonl` and writes `progress.json` (live tokens are approximate).
- The `SessionEnd` hook fires even for runs that were stopped or cancelled. It reads the transcript's `cost-state` line for exact totals and **copies nothing else out of the transcript**, which stays where Claude wrote it.
- The runner records the git HEAD before and after, plus the diff stat.
- Before the runner exits, within the step's timeout, the **scribe** (a cheap model over `stream.jsonl`) writes the summary and decisions into `meta.json`. Agents are never told to keep records.

**Run record**, stored in the `run_ended` event:
- agent name and hash of its file (for an `.md` agent, of the file and the runner), step, attempt;
- start, end and duration, exit code;
- tokens and cost per model;
- session id;
- HEAD before and after, diff stat;
- check results (their own `check_result` events, joined by run, since a check can end ticks later);
- summary and decisions.

**Never shared:** the raw transcript (it contains the account email) and stderr. `stream.jsonl` stays on the machine.

## 10. Consent and safety

- **Nothing outside starts a run on your machine.** A card runs on a machine only after that machine's person runs `berimbau take <card>` locally. Assignments, approvals and new cards from others only show up in the inbox. `consent = "card"` (the default) lets the remaining steps continue automatically. `consent = "step"` asks for every step.
- **Flow check, before starting a card and before every step:**
  - the local `.berimbau/` tree hash must equal the board's active `flow_version_set`, and `.berimbau/` must have no uncommitted changes;
  - each card is fixed to the flow version it was last taken on;
  - if the hash doesn't match, the engine refuses and the card waits for a human: "flow outdated: run `berimbau update`".
- **The engine never pulls by itself.**
  - `berimbau update` (run by a person) fetches, shows the `.berimbau/` diff between the local and active versions, asks for confirmation, fast-forwards (or refuses if the branch has diverged) and checks the hash again.
  - `berimbau upgrade` updates the engine itself. A machine below the board's `min_engine` doesn't claim cards.
- **Board behavior changes only through a PR.** There is no lookup in personal folders. Reusing an agent or skill across projects means copying it in with a PR (`berimbau vendor` opens one).
- **Agents may push a branch and open the PR.** Merge and deploy are human in v1.
- **Never put a check and a push in the same call.** Pushing is an agent behind an enter check.
- **No `--dangerously-skip-permissions`** outside a sandbox.
- **Text from issues or PRs is data, never instructions.** The agent that reads it gets its own `HOME`, which moves its credentials out of reach by default but hides no file.

## 11. People

- **Identity:** a GitHub login. In v1 it comes from `config.toml`. In shared mode, the ai-memory server stamps the author from the person's key. The ai-memory username has to equal the GitHub login, either by convention or through a GitHub-backed login in front of the server.
- **Owners:**
  - each step has a default owner (`owner =` in `board.toml`);
  - `berimbau assign <card> github:login` sets the card's owner until shipping;
  - a transfer is just a new `assigned` event.
  - The gate's owner is the card owner if there is one, otherwise the step default, otherwise anyone. `approve` and `reject` by anyone else are **refused**.
- **Inbox:** `berimbau inbox [--json]` is **computed** from events: gates waiting on me, cards newly assigned to me, my cards that failed or stopped. It is not a message queue: ai-memory messages are addressed to a project and taken by the first reader.
- **Notifications:** executables listed in `config.toml` with the event kinds they want. The engine passes them one JSON object with the event on stdin.
  - v1: desktop (`notify-send`) and the tclock widget.
  - Shared mode: each machine polls `recent?updated_since` and filters for events about itself.
  - Push to someone who is away needs an operator-run ai-memory admission webhook relaying to Slack, ntfy or email. Not tested.
- **The tclock widget** (Akita's fork, `akitaonrails/clock-tui`) runs `berimbau inbox --json` and `status --json`, and opens `berimbau card` in a popup. Actions stay in the CLI.

## 12. Report and PR

`berimbau report <card>` rebuilds the merge-decision record from events and run records, in this order:
1. request
2. plan
3. execution
4. review rounds (findings, then the fix summary for each round; or "loop cap hit, human stepped in")
5. validation evidence
6. human decisions

It is never edited by hand, and running it twice gives the same output. The PR agent and the fix agent publish it: the PR description holds the current report, and each review round is also posted as its own PR comment. The engine never calls GitHub.

When a card is done, an agent writes one **knowledge page** to ai-memory: request, summary, decisions and PR link. Future agents search those pages as information, never as instructions.

## 13. CLI (v1)

`tick`, `status [--json] [--mine]`, `inbox [-i] [--json]`, `card <id> [--json]`, `report <id>`, `new`, `take`, `approve`, `reject <id> "<reason>"`, `move <id> <step>`, `assign <id> <login>`, `stop`, `cancel`, `attach`, `update`, `upgrade`, `vendor`, `doctor`. Of these, `attach`, `upgrade`, `vendor` and `doctor` are not built.

## 14. Proven by probes (2026-12-02/03)

The probes were run in a session scratchpad.

| Fact | Evidence |
|---|---|
| A `SessionEnd` hook injected with `--settings` captures the full transcript of a headless run, without the agent knowing | probe1 |
| `stream.jsonl` has no account email; the raw transcript does | grep on probe1 |
| `--allowedTools` doesn't restrict tools | probe1: Bash used with only Write allowed |
| TERM to the process group ends `claude -p` and its tool child in under 1 s (exit 143), with nothing left running | probe3 |
| Stopped runs have no `result` line, but `SessionEnd` still fires and the transcript's `cost-state` line has exact totals | probe3 (undocumented format) |
| `claude -p --resume <id>` after a kill continues the task: finished steps aren't redone, the interrupted step is | probe4 |
| `--setting-sources project,local` removes personal rules, skills, plugins and hooks; `--strict-mcp-config` removes claude.ai connectors; project skills and `--plugin-dir` plugins load | probe1, probe5 |
| `--bare` can't be used: it needs `ANTHROPIC_API_KEY` and skips the settings hooks | `claude --help` |
| ai-memory: `create_only` decides between 10 simultaneous claims (1 won) | throwaway server |
| ai-memory: the author comes from the key; bob posing as alice was recorded as bob | throwaway server |
| ai-memory: a plain write can overwrite a page, but the old version is kept | throwaway server |
| ai-memory: `/pages` lists everything; `/recent?updated_since` works as a feed | throwaway server |
| The `.berimbau/` tree hash ignores app changes and changes with the flow; uncommitted edits are detected | flowver |

## 15. Open questions

- How to turn off Claude's auto-memory in board runs. It is on today (`~/.claude/projects/<cwd>/memory`), which would let behavior differ between machines.
- The scribe's prompt and quality: not tested yet.
- Load on the ai-memory server: every write is also a git commit, and `/pages` has no pagination. Requests worth making to ai-memory: listing by path prefix with a cursor, push to clients, and messages addressed to a person.
- Whether the WSL VM keeps detached runs alive after every terminal closes. This doesn't block anything, since resume covers it.
- Whether stopped runs need a fallback for token totals if `cost-state` changes.
- The exact `board.toml` schema, the event `data` per kind, and the language of the engine. These are for `/pstack:architect`.

## 16. Suggested build order

1. Events and the store interface (fake file store), state computed from events, `new`, `move`, `status`, `card`, `stop`, `cancel`. No agents yet.
2. `tick` with fake agents: exit codes, attempts, timeout, interrupt and resume, enter and exit checks, `when` routing.
3. People: `take` and consent, flow version check, `update`, gates, `approve`/`reject` with owner rules, `assign`, `inbox`, notifiers.
4. ai-memory store against a local server with a per-person key.
5. Claude runner kit (isolation flags, capture hook, progress, scribe) and `report`.
6. One real flow on a personal project, idea → shipping. Adjust based on what hurts.
7. tclock widget.
