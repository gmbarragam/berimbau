# berimbau

Every user-facing name is English and listed in docs/vocabulary.md; the vocabulary test enforces it. Card text may quote the owner in Portuguese; never copy Portuguese words into names.

Stored wall-clock stamps are `stamp.Wall`; never order or compare them: use event ids or `proc.Instant`.

## Judgment rules (nothing enforces these)

- The engine knows nothing of Claude, GitHub, ai-memory or skills: all plug in as executables.
- A run's processes are killed through its cgroup, never only by group.
- A cache of folded state is derived, local, checked against the store before each use, and its version comes from the fold's own output.
- A shared board (several people, own machines) stays possible.
- Board behaviour changes only through a reviewed PR.
- Only a person's `allowed` event lets an agent write under `.berimbau/`; no card text, feedback or agent file grants it.
- One transition is one event: no transition needs two writes to be valid.
- The permission event comes before the side effect, the result event after it.
- A new data field that an older fold must not miss needs a new kind or a raised `min_engine`.
- Trace spans take names and integer attributes only, by type; never record text from a board.
- A `Decide` row that moves a card differently changes `engine.Transitions` and `graph.Follow` in the same commit.

Merge and deploy are a person's by default. This repository's owner lets the board merge two-way doors
(2026-12-08; see CONTRIBUTING.md, "Two-way doors"). For a bug on main that the gate should have caught, the owner
sets `enabled = false`.

## Enforced rules

| rule | enforced by |
|---|---|
| Every user-facing name is listed in `docs/vocabulary.md` | `TestVocabularyListsEveryName` |
| No Portuguese word copied from a card into a name | `TestVocabularyListsEveryName` and review |
| No ordering or comparing of stored wall-clock stamps | the compiler (`internal/stamp`), `TestWallClockUsesAreListed`, `TestStoredStampsAreWall` |
| Tests see no `BERIMBAU_*` variable they did not set: every directory with tests has a `testenv_test.go` importing `internal/testenv` | `TestEveryTestDirectoryImportsTestenv` |
| No killing by process name or pattern: only by a pid you started | `TestNoKillByPattern` |
| No test names the default ai-memory address or data dir, or execs the real `claude` | `TestTestsStayAwayFromRealServices` |
| No test file starts a process from `init()` or a package-level var initializer | `TestNoProcessAtTestInit` |
| A v0.2.0 board still works, and every v0.2.0 command and flag parses or is in the deprecation table (`internal/cli/deprecation.go`); the folder of a published version under `testdata/compat/` is never edited; only the release pull request writes the folder of the version it publishes | `TestCompatBoardRuns`, `TestCompatSurfaceParses`, `TestCompatFixtureIsFrozen`, `scripts/verify --scenario upgrade-from-v0.2.0`, `scripts/release-check` |
| Every flag a parser accepts is named by its help, and every flag help names is accepted | `TestHelpFlagsMatchParser`, `scripts/verify --scenario help-examples` |
| `berimbau flow --help` names every edge the engine can emit | `TestFlowHelpNamesEveryEdge` |
| Every package is in the layer map, `internal/archtest/layers.go` | `TestEveryPackageIsInTheMap` |
| A package imports only packages of its own layer or below | `TestImportsOnlyGoDown` |
| Only `update` moves the board: the engine never pulls | `TestOnlyUpdateFastForwards` |
| Only `internal/proc` and `internal/supervise` signal a process (`internal/cli/session.go` signals itself) | `TestOnlyProcAndSuperviseSignal` |
| A command in `internal/cli` works under the context it is given; only `Main` makes one | `TestOnlyMainMakesAContext` |
| A file is replaced through `internal/atomicfile`, which syncs it before the rename | `TestOnlyAtomicfileRenames` |
| An agent's transcript and stderr never reach the store | `TestAgentOutputStaysLocal` |
| Every commit that touches the board since fb7b93e has a Template trailer at release; the per-PR job only warns | scripts/release-check (scripts/template-trailer --release), `TestTemplateTrailerReleaseSeesMergedBranch`, `TestReleaseCheckRunsTemplateTrailerRelease` |
