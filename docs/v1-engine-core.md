# berimbau engine: invariants

This file holds only invariants: what must stay true across changes, and why. Formats and behaviour (events,
fold, `Decide`, commands, JSON, config) are read from the code and its tests. Do not add them here, nor build
history. A rule below names the symbol or test that holds it; when they disagree, the code is what runs, so fix
one of the two. The product is described in `docs/v1-brief.md`.

## 1. Shape

```
store.Pages (a file store or ai-memory, with store.Cached in front)
   └─ eventlog.Log   the one place events are encoded, written and read
        └─ state.Fold    pure and board-free: events → Card
             └─ engine   tick = observe → Decide (pure) → act; the people commands
                  └─ supervise  `berimbau __run`: a store-less process that waits on one agent or check
```

- **R1. One transition is one event.** No transition needs two writes to be valid, so a crash never leaves half a
  state. `add` is two transitions: the card stays created if the take is refused. `add --no-take` is only the first.
- **R2. The fold never reads `board.toml`.** What depends on the board (caps, routing, `next`, gate, role, step
  owner) is decided by the writer and recorded in an event, so a replay gives the same state on any flow version.
- **R3. Only tick and people's commands write events.** A supervisor and an agent write only local files. Those
  outlive any tick and any store outage, so offline needs no outbox.
- **R4. Permission before the side effect, result after it.** The claim comes before the launch and `stopped`
  before the kill; `run_started` after `proc.json`, `check_result` after the check exits.

Import rules:

- The packages and their layers are listed in `internal/archtest/layers.go`, and imports only go down: a package
  imports its own layer or below (`TestImportsOnlyGoDown`).
- `event`, `page` and `state` do no I/O. `TestPurePackagesDoNoIO` lists the direct imports each may have; `state`
  still reaches `store` transitively through `eventlog.History`.
- `supervise` cannot reach the store, even transitively (`TestSuperviseNeverImportsTheStore`).
- `internal/engine` never depends on `kit/` and knows nothing about Claude. The binary takes one thing from `kit/`:
  the bytes of the runner file, through `berimbau/kit/runner`, which imports only `embed`, for `init` to write
  (`TestEngineDoesNotDependOnKit`).
- Only `flow/gitrepo` runs git (`TestOnlyGitrepoRunsGit`); the engine sees `flow.Repo`.
- Stored wall-clock times are `stamp.Wall` and order nothing. Order comes from event ids (`ids.Gen` mints a card's
  event past the card's head, and a new card, like a board's first flow event, past the newest id in the board's page
  list, `eventlog.Log.Newest`; so cards created one after another sort in that order whatever the clock does, while
  events of two different cards have no such order) or from `proc.Instant`, the monotonic clock. Tests set time with
  `idstest.FakeClock`.

## 2. What the store forces

The server's behaviour shapes these; `store/storetest` runs them on both stores.

- **Pages are create-only.** `store.Pages` has no overwrite or delete, since berimbau does neither. A retry of
  `eventlog.Log.Append` succeeds when the page holds the same envelope.
- **The server rewrites what is written:** it redacts secret-looking spans and strips control characters. So ids are
  lowercase, nothing machine-read is free text or sits under a dangerous key (`page.Lint`), and `page.Encode`
  refuses a page whose machine-read parts `page.Scrub` would change.
- **A claim is a page.** `claims/<slot>.md` is the `claimed` event itself, and the slot (`state.Card.NextSlot`) is
  what every contender computes from the same log. Creating it is not winning: the engine refolds and launches only
  when the fold made its run `Active` (`TestTwoCheckoutsRaceToLaunch`).
- **There is no route to an old body.** `aimemory.Store.First` rebuilds the oldest from a diff, with limits. When it
  cannot, the page is skipped and the card is held `log_tampered`. A forged version is never folded.
- **Tamper handling:** a page with more than one version counts by its first.
- **A personal key can delete** and then recreate a page with one version. So `store.Cached` keeps the first version
  it saw (`TestCachedKeepsTheFirstVersion`, `TestCachedKeepsADeletedPage`). A machine that never saw the original
  cannot tell, and neither can a command that reads the store uncached (`report`, `graph --card`).
  The cache is per store (`config.Store.ID`: the file root, or the ai-memory url, workspace and project), so another
  store's pages are never served (`TestStoreSwitchReadsTheNewStore`). Any change to those values, including another
  spelling of the same server URL, starts an empty cache that has witnessed nothing. The same holds once for a cache
  written before this layout (`.berimbau/runs/cache/pages`, now unused).
- **The author is the key's user,** never the body. Owner rules judge `eventlog.Record.Author`, and the fold ignores
  a person's event whose actor is not its author.
- An unreachable store stops the board with nothing lost (`store.ErrUnavailable`).

## 3. A run belongs to its checkout

- A claim records the checkout that made it, and only that checkout observes, resumes, kills or finishes the run.
  The machine name plays no part. Its files live under `.berimbau/runs/`, which is git-ignored and never shared
  (layout: package `contract`). A transcript and stderr never reach the store.
- One step needs no run's files: a card whose exit checks all passed only waits to move on. So the checkout that
  `take` moved it to passes it on, for example after `ok` there; no other checkout would.
- The project lock (`runs/.lock`, a flock) serialises one checkout's tick and commands. It says nothing about other
  checkouts; the log arbitrates between them. A tick drops both locks (project and machine) while it waits for a check
  (`inline_wait`) and takes them again with no wait, stopping as Busy if it cannot; it then recounts the other
  boards and rebuilds its slots. A command waits at most one non-waiting phase of a tick.
- Each run and check job has one supervisor, in its own session, and the agent leads its own process group, so a
  group signal never reaches the supervisor and `exit.json` gets written.
- A run's `exit.json` carries the kernel's resource numbers, and a check's is kept in
  `runs/<card>/checks/<event id>-<phase>-<index>.json` once its job directory goes. Both are local and never in
  an event: an older engine on a shared store refuses event data it does not know.
- `supervisor.lock`, created exclusively, makes a second supervisor on the same directory start nothing.
- **Liveness** is pid and start token (`proc.Alive`), never pid alone. A group is signalled only under
  `proc.KillGroup`'s guard against pid reuse. Liveness is read before `exit.json`, so "dead with no `exit.json`" is
  a real interruption and not a race.
- A launch has a deadline on the monotonic clock (`contract.Spec.LaunchByMono`). The supervisor refuses to start
  after it, and the engine calls the launch lost only after it, so a lost launch never coexists with a late agent.
- Capacity is counted from local files and never stored. A board's own cap is its checkout's, and the machine's
  `wip` is shared by every registered board. **A launch is decided under the machine lock (`launch.lock`), taken
  after the project lock, so two ticks never count the same free room** (`TestTwoTicksNeverOverfill`,
  `TestManualTickTakesTheLaunchLock`, `TestTickLockOrderIsProjectThenMachine`). The count of the other boards reads
  their runs and logs, writes nothing and adds no stored state. The count and the `--all` reads open other boards
  without filling their identity and never run gh; a neighbour with no identity is an unreadable board, so no room
  (`TestMachineCountDoesNotFillNeighbourIdentity`); an unreadable other board means no room, never more
  (`TestElsewhereErrorMeansNoRoom`); likewise a machine config that exists but does not load: the capacity is
  unknown, so the tick launches and writes nothing (`TestTickWithMachineErrLaunchesNothing`). Waiting and the card's workspace are also facts about a checkout: local files,
  not events.
- **A step of weight 0 is outside capacity.** Its cards are not counted, here or by another board, and never wait for
  room or reserve it, whatever the cap, the reservation or an unreadable neighbour; "an unreadable other board means no
  room" holds for every card that takes units. A pause still holds them, and a machine config that does not load still
  launches nothing at all (`TestWeightZeroIgnoresRoom`, `TestWeightZeroStartsBesideAFullCheckout`,
  `TestWeightZeroIgnoresReservationAndNeverReserves`, `TestWeightZeroStartsWithUnreadableNeighbour`,
  `TestWeightZeroTakesNoRoomFromOtherBoards`). It needs the `workspace` hook (`TestWeightZeroNeedsWorkspace`).
- A recorded workspace that is not a directory is treated as none (row W), and the next job prepares it again, except for an ended card, which keeps it so row 2 releases once (`TestMovedWorkspaceIsPreparedAgain`, `TestEndedCardWithGoneWorkspaceStillReleases`). `wake` is a hint to `serve` and `tick --watch`, never read as state (`TestWakeTouchedByEveryWrite`). A command that writes touches it again after it frees the project lock, because a tick woken while the lock was held was turned away (`TestReleasedCalledWithTheLockFree`); a tick never does, or a watch would wake itself forever.
- A tick counts a card's units from before the act that takes them (claim or check job), so a start that fails still
  holds them; only a stale claim gives them back.
- A tick lists its board once and decides from that snapshot, which may be the one kept from an earlier tick while
  the store's stamp stands. It reads a card again before it writes for it, after it writes, and after it has dropped
  its locks, and those reads see that write, so what a pass reads does not grow with cards × pages
  (`TestTickListsTheBoardOnceForAnyNumberOfCards`, `TestOwnWriteIsSeenInTheSameTick`).
- A store may say "nothing changed" (`store.Stamper`, optional). The stamp is read before the listing it vouches for,
  and a long-lived process then reuses that listing and snapshot, for its own board and the neighbours it counts
  (`TestQuietTickReadsNoPages`, `TestNeighbourCountUsesKeptStore`). A store without one is listed every time, and only
  pages whose row changed are decoded again (`TestStoreWithoutStampIsListedEveryTick`). A failed read is not kept
  (`TestFailedReadIsNotKept`), and an edited config never gets the earlier store (`TestKeptStoreFollowsTheConfig`).
  Only store pages are reused: `board.toml`, the config, `boards.toml` and `.berimbau/runs/` are read each time.
  - The stamp never hides a finished write (`TestStampNeverHidesAFinishedWrite`).
  - The file store's stamp is the mtimes of its `tmp` directory and of the page directories that hold directories,
    trusted once 2 s old; an mtime ahead of now is not trusted (`TestStampIsNotTrustedWhileFresh`,
    `TestStampFutureMtimeIsNotTrusted`).
  - It sees what `Create` adds and a page directory that goes (`TestStampMovesOnCreate`,
    `TestStampMovesOnRemovedPage`). It does not see a version file added by hand, removed or rewritten inside a page
    directory that stays: such tampering is noticed only after the next write or a restart, and a rewrite that keeps
    the page's `updated_at` only after a restart.
  - It assumes a local file system. A board on a network or synced file system is not a case it covers.
  - A shared store gets the same saving only if it offers a cheap, trustworthy "changed since" behind `Stamp`.
    `Pages.Changed` is on the seam with no caller, and `Changed` alone does not show removed pages.

- A launch after a timed-out run (the card's last run, outcome `timeout`) in the same checkout carries a note of it
  at the end of `BERIMBAU_FEEDBACK` (`TestNextAttemptHearsOfTimeout`, `TestTimeoutNoteKeepsFeedback`,
  `TestTimeoutNoteOtherCheckout`). It is derived at launch: no event or stored field. Nothing commits or resets the
  tree on the run's behalf, and the engine runs no git for it. `back`, `move` and a new step drop the last run, and so
  the note.

## 4. Write order and crashes

`TestCrashAtEveryBoundaryConverges` crashes at the boundaries and expects the next tick to converge.

| act | order | a crash in between |
|---|---|---|
| launch | `claimed`, refold, run directory, supervisor, `run_started` from `proc.json` | no `proc.json`: after the launch deadline, `interrupted{launch_lost}` and a resume, no attempt used. `proc.json`: the next tick adopts it |
| finish | read `exit.json` and `meta.json`, then `run_ended` | the files are still there and the act repeats; the fold takes the first |
| interrupt | kill the group's remnants, then `interrupted` | same facts next tick; the kill is idempotent |
| check result | local feedback file (on a failure), `check_result`, remove the job directory | before the event, `exit.json` is read again; after it, the fold no longer asks. A leftover file is unused |
| stop, cancel, move, back | the event, then the signal | the run is an orphan the next tick closes. Killing first would turn a person's stop into a failed attempt |
| offline | a failed write aborts before any side effect that depends on it | detached runs go on, and their `exit.json` waits for the first tick that can write |

## 5. Holds and parks

- **A check's exit 77 ends the card with `card_done`, never a new kind.** It is for work that is already delivered,
  so no gate, pause or WIP holds it. A card parked for a person runs no checks, so a merge alone does not move it:
  `berimbau move` it to a step whose first check can see the merge.
- A **park** is in the log: the card waits for a person, and leaving it takes another event. It comes from a
  `parked` event (the reasons in `decide.go`) or from the fold reading a result that asks for a person or an
  unreadable page (package `state`).
- A **hold** (`engine.Hold`, `engine.HoldFor`) is a fact about this checkout against the log: no consent here, an old
  engine, a flow that is not the active one. It writes nothing, keeps the card's phase and clears itself when its
  cause is fixed. A hold never stops what this checkout already started from being collected
  (`TestRowsZeroToEightActUnderEveryHold`), but for `newer_engine`.
- **An event kind the engine does not know holds its card `newer_engine` and nothing is written for it**, so a
  downgraded or second machine never acts on a fold that skipped an event. No row of `Decide` runs, not even the
  collecting ones, and people's commands and `update` refuse the card (`TestUnknownKindHoldsOnlyItsCard`,
  `TestNewerCardRefusesPeopleCommands`, `TestNewerCardKeepsItsRunsAndJobs`). It takes its step's weight of WIP only
  while a run or check of it still has a process here, whatever its fold says
  (`TestNewerCardKeepsItsSlotOnlyWhileItsAgentLives`). Unknown data fields are ignored
  (`TestFoldUnknownFieldIsIgnored`), so a version that gives a new field a meaning an older fold must not miss has to
  use a new kind or raise `min_engine`.

**An agent's `not_yet` uses no attempt, so it is bounded apart from `max_attempts`**: 3 in a row in one visit with
the same HEAD park the card `not_yet_repeated`, `awaiting_human` whatever `on_exhausted` says
(`TestRepeatedNotYetParksTheCard`, `TestDecideParksOnStalls`). The fold runs no git, so the writer records
`same_head` in `run_ended` from the run's local `head.json`. An event without it never counts
(`TestStallCountResets`): old logs replay unchanged, and an older engine does not cap. A run with a new commit, any
other outcome and entering a step start the count over (`TestNotYetWithANewCommitDoesNotPark`), and a crashed tick
counts a run once (`TestNotYetStallSurvivesATickCrash`).

`rejected` (the `back` command) is valid in running, idle and interrupted as well as at a gate, failed and done; it
stops the run by the `stop` path (event, then signal), never by name.

A change to a `Decide` row that moves a card differently changes `engine.Transitions` and `graph.Follow` in the
same commit.

**A paused board starts nothing**: no launch, resume, new check, workspace preparation or auto-take. What is already
in flight is observed and recorded to its end, so a run going at the pause still gets its exit checks and advances
(`TestPausedRunningFinishes`). The pause is machine-local, in `boards.toml`, and writes no event. A paused card's
finished check gives its WIP up, or it would keep the other boards out until resume
(`TestPausedFinishedCheckHoldsNoRoom`). A check whose supervisor died is not run again: its process group is killed
and its job removed, since nothing else holds its deadline (`TestPausedKillsADeadCheck`).

**A steer message stays pending until the runner reports it delivered, or a run that had it in
`BERIMBAU_FEEDBACK` ends by the agent's own answer** (done, not_yet, needs_human). A timeout, crash, stop or interrupt
keeps it, and so does every step change (`TestSteeredStaysPendingAcrossSteps`,
`TestFeedbackSteersDroppedOnlyByAnAnswer`). Steering never stops or signals a run. A message may reach an agent twice.
So a runner must give the agent `BERIMBAU_FEEDBACK` on a resumed run too, as the kit runner does: the engine cannot
tell whether it was read. A runner that knows no agent read it writes `"feedback_unread": true` in `meta.json`, and the
messages in it stay pending even when the run ends `needs_human`, as the kit runner does on a refusal and on a usage
limit (`TestUnreadFeedbackKeepsItsSteers`). One feedback takes only the oldest 40 KiB of messages, since a runner
keeps the tail of a long one (`TestSteersPastTheFeedbackBoundWait`). An older berimbau that reads a card with `steered` reports it as written by
a newer berimbau and holds the card.

## 6. Why WIP has a reservation

Cards that do not fit in `wip` are skipped so lighter ones use the room (backfill). Alone, that lets a stream of
light cards keep a heavy one out for ever. After `reserve_after`, one card, the oldest such, holds newer ones back
until it fits (`engine.Env.Reserved`). Work already under way is never held: a checking card held back would keep
its units for ever and the reserver would never fit. A step heavier than `wip` parks instead of waiting.

## 7. `update` is a compare-and-set

The board's active flow is the fold of `flow_version_set` events. Each names the tree it replaces (`prev`), and the
fold applies it only on that tree (`state.FoldBoard`), so of two racing updates the lower id wins and the other is
ignored. `update` refolds after writing to see whether it won. It fast-forwards before it publishes, so the active
version is always a tree a clean checkout has reached, and `flow.PlanUpdate` refuses to roll the board back or to
touch a diverged branch. Only a person's `update` moves the board; the engine never pulls.

`serve` does fetch (refs only, outside the project lock, so a slow remote stops no command) so the lag is shown.
`status` and `inbox` read local refs only, and `runs/upstream.json` for what `serve`'s fetches saw.

A confirmed `update` also re-pins, under the same lock, the open cards this checkout already consented to: the
consent is valid here, the card's owner is the person or nobody, it is not stopped, the new board has its step and
the agent of a run in flight or to be resumed, and the checkout can run the new flow. It reads that board from the
tree it published, since the engine's own was loaded before the fast-forward. The re-pins come after the publish, so
a crash between them leaves `flow_changed` holds, which `take` clears; a rerun of `update` has nothing to do and
moves none.

The lock covers one checkout, so another may write while `update` runs. Its `taken` carries `renew`, and the fold
ignores it when the card is by then stopped, no longer consented to by this checkout, on another visit, or owned by
someone else.

### A card's repository

On a board with `[repos]`, a card's repository is fixed at `card_created` (`repo`, an additive field). A card whose
repository the board does not have runs no job: it parks, and never falls back to the default. Clone paths are facts
of a machine, which only the workspace hook knows: no board and no event stores one. A board with `[repos]` is refused
by an engine that does not know the key, so no old engine reads `repo` as nothing on such a board.

A card key names at most one card. `add --key` first creates `keys/<sha256 of the key>.md`, create-only, holding the
whole `card_created` event, and only then appends the event: the project lock does not cover a shared store. Any later
caller appends that same event, so it finishes a first caller that died. No load reads `keys/`; a card that has the key
and no reservation, as after `copy-store`, is still found. A reservation that cannot be read, or was rewritten, stops
the add.

## 8. Auth

- **ai-memory keys.** Each person writes with their own `aim_` key. `aimemory.ReadKey` refuses the root token, whose
  writes carry no author. The username is the GitHub login (`state.SameLogin`).
- **`copy-store` is the only path that rewrites events into another store.** It keeps path and body. It refuses
  tampered pages and another person's events (the destination stamps the copier as author), refuses while a run is
  open, and never deletes or overwrites, in the source or the destination. No person's event is written before a page
  of the same run has come back under `identity`: a non-event key check page when there is no other.
- **Consent.** Nothing starts a run on a machine without that checkout's `taken`: a person's `take`, or tick under
  `auto_take`, which the person turns on in their own `config.toml`. Assigning and approving start nothing by
  themselves. An agent or check gets `auto_take` off. A person's confirmed `update` renews a consent valid in this
  checkout onto the new flow (§7), with its scope, and never creates or moves one. `auto_take` consents only to a
  card whose effective owner is that person, or an unowned card they created (`TestAutoTakeOnlyMine`,
  `TestAutoTakeOwnerBeatsCreator`), so one person's card never spends another's tokens. The fold refuses an auto
  take of a card owned by someone else, such as one assigned between a tick's read and its append
  (`TestFoldAutoTakenRefusesAnothersCard`). The creator rule is the engine's, not the fold's, so older logs replay
  unchanged (`TestFoldAutoTakenUnownedByNonCreator`).
- **Approvals.** A gate is decided only by its effective owner, when it has one. An approval records the run and
  fingerprint it saw, and a check compares them with the current state.
- **The outside author never enters an authorization check.** `answered_by` on `approved` and `rejected` is what the
  caller said (`--answered-by`). It is shown beside the actor; the gate and the fold see the actor alone.
- **People commands refuse inside an agent or check** (`BERIMBAU_CONTRACT`). This stops accidents only: an agent
  can read the config the person's identity comes from.
- **Agent auth.** A run gets a clean environment (`contract.Env`): `PATH`, `HOME`, the contract variables and what
  `[env]` allows by name. A normal agent therefore uses the person's own logins under `HOME`.
- **`isolated_home`** gives an agent an empty `HOME` in its run directory. It copies no credential file in, and it
  does not hide the person's files. A model token the person allows through `[env]` is visible to the agent's own
  tools.

## 9. Compatibility

Limits of a board that mixes engines with and without `key` and `answered_by` (v0.2.0 has neither): the older one
ignores `answered_by` and shows only the actor; its `copy-store` leaves `keys/` pages behind and may drop the tags and
abstract of pages with the new fields. On any engine, a card finished late by a retried `add --key` keeps its first id,
so a notifier whose cursor has moved past it may not deliver it.

A board written by v0.2.0 loads and runs on every later engine: its `board.toml`, its `config.toml` and its store.
A command, subcommand or flag is renamed or removed only through the deprecation table
(`internal/cli/deprecation.go`). The board and command line of a published version, in `testdata/compat/v<X.Y.Z>/`, are never edited; the release pull request writes the folder of the version it publishes (`scripts/freeze-release`).
`TestCompatBoardRuns`, `TestCompatSurfaceParses`, `TestCompatFixtureIsFrozen` and
`scripts/verify --scenario upgrade-from-v0.2.0` hold this.
