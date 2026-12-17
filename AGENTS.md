# berimbau

Every user-facing name is English and listed in docs/vocabulary.md; the vocabulary test enforces it. Card text may quote the owner in Portuguese; never copy Portuguese words into names.

Stored wall-clock stamps are `stamp.Wall`; never order or compare them: use event ids or `proc.Instant`.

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
| Every commit that touches the board since fb7b93e has a Template trailer at release; the per-PR job only warns | scripts/release-check (scripts/template-trailer --release), `TestTemplateTrailerReleaseSeesMergedBranch`, `TestReleaseCheckRunsTemplateTrailerRelease` |
