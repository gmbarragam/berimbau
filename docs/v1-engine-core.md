# berimbau v1 — engine core design (build steps 1–2)

Status: proposed 2026-12-03. Input: `docs/v1-brief.md`. Scope: build-order steps 1–2 (events, store, state, `new`,
`move`, `status`, `card`, `stop`, `cancel`, `tick` with fake agents). Steps 3+ get named slots, not code.

Language: **Go**. One static binary, cross-compiled for Linux, macOS and WSL. It uses `Setsid` and `kill(-pgid)` and
needs only the standard library for JSON and HTTP. Dependencies: `github.com/BurntSushi/toml`, `github.com/oklog/ulid/v2`,
`golang.org/x/sys/unix` (macOS process start time, `Flock`). Nothing else.

## 0. Shape and rules

```
store.Pages (ai-memory's page calls; file store, later ai-memory)
   └─ eventlog.Log   the ONE place events are encoded, written and read (codec, claims, tamper, author)
        └─ state.Fold    pure, board-free: events → Card
             └─ engine   tick = Observe → Decide (pure) → Act; commands new/move/stop/cancel
                  └─ supervise  `berimbau __run`: a store-less process that waits on one agent or check, leaves exit.json
```

- **R1. One transition = one event.** No transition needs two writes to be valid, so a crash never leaves a half state.
- **R2. The fold never reads `board.toml`.** Anything that depends on the board (caps, routing, `next`, gate) is
  decided by tick and **recorded as an event**. Replaying the log gives the same state on any flow version.
- **R3. Only tick and CLI commands write events.** A run's supervisor writes only local files (`proc.json`,
  `exit.json`). Those files are durable facts that outlive any tick and any store outage. Offline mode needs no outbox:
  the first tick after the store returns turns the files into events.
- **R4. Permission before the side effect, result after it.** The claim comes before the launch, and `stopped` before
  the kill. `run_started` comes after `proc.json` exists, and `check_result` after the check exits.

## 1. Packages

```
cmd/berimbau          main; wires Deps; hidden `__run <dir>` → supervise.Main
internal/ids          Clock, IDGen (lowercase ULID strictly > a given id), fakes
internal/event        Event, Kind, Actor, per-kind data, validation. No I/O
internal/page         page shapes, paths, event⇄page codec, envelope lint, scrub port (§3.3). No I/O
internal/store        Pages interface + errors; store/filestore; store/storetest (conformance); store/cached (decorator)
                      slot step 4: store/aimemory
internal/eventlog     Log: Append, Claim, Load. Ordering, tamper rule, author
internal/state        Fold(History) Card. Pure
internal/board        board.toml schema, defaults, validation, executable resolution
internal/config       ~/.config/berimbau/config.toml
internal/contract     §6 of the brief: env builder, exit classes, run-dir layout, spec/proc/exit/meta types
internal/proc         start token, Alive, group signalling with a pid-reuse guard (linux.go, darwin.go)
internal/supervise    Launch (tick side), Main (`__run` side), Signal (stop). Never imports store
internal/engine       Tick, New, Move, Stop, Cancel, Status, Card; Decide; project lock; crash points
internal/cli          flags, text and --json rendering
internal/testkit      temp project builder, script agents, offset clock, seeded ids
```

Imports point downward only. `event`, `page`, and `state` do no I/O. `supervise` cannot reach the store.

## 2. Events

### 2.1 Envelope

```go
package event

type Kind string
const (
    CardCreated Kind = "card_created"; StepEntered Kind = "step_entered"; Moved Kind = "moved"
    Claimed Kind = "claimed"; RunStarted Kind = "run_started"; Resumed Kind = "resumed"
    RunEnded Kind = "run_ended"; CheckResult Kind = "check_result"; Interrupted Kind = "interrupted"
    Parked Kind = "parked"; CardDone Kind = "card_done"          // ADDED (R2), see §9 C3
    Stopped Kind = "stopped"; Cancelled Kind = "cancelled"
    // Reserved. Decoded and kept, folded as no-ops until their step:
    Approved, Rejected, Assigned, FlowVersionSet, MemberAdded Kind = // step 3
        "approved", "rejected", "assigned", "flow_version_set", "member_added"
    CardEdited Kind = "card_edited"                                // step 5 (plan writes the task into the card)
)

type Actor struct {
    Kind     string `json:"kind"`               // human | agent | engine
    ID       string `json:"id"`                 // github:login | agent name | engine
    Machine  string `json:"machine"`            // for people
    Checkout string `json:"checkout,omitempty"` // lowercase hex; owns the runs this actor claims
}

type Event struct {
    ID     string            `json:"id"`     // lowercase ULID, > every id the writer saw for this card
    TS     time.Time         `json:"ts"`     // write time; factual times live in data
    Card   string            `json:"card"`   // = ID of the card_created event
    Kind   Kind              `json:"kind"`
    Step   string            `json:"step"`
    Run    *string           `json:"run"`
    Actor  Actor             `json:"actor"`
    Engine string            `json:"engine"`
    Flow   string            `json:"flow"`   // .berimbau tree hash (Deps.Flow; tests: constant)
    Data   json.RawMessage   `json:"data"`   // safe values only (§3.2)
    Text   map[string]string `json:"-"`      // free text by fixed name; stored outside the JSON (§3.2)
}
```

**IDs are lowercase ULIDs everywhere: paths, bodies, the CLI.** Uppercase ULIDs are corrupted by ai-memory's
sanitizer in a 17-minute window each era (§9 C2). `IDGen.New(after)` returns a ULID strictly greater than `after`.
If the clock is behind `after`, it bumps the time, so events of one card sort causally across processes.

**A run belongs to a checkout, not to a machine.** Each checkout of a project has its own `.berimbau/runs/` (run
directories and the lock), and several checkouts on one machine can share one store under one machine name.
`engine.Open` sets `Actor.Checkout` to the first 8 bytes, in hex, of sha256(machine, NUL, the project root with
symlinks resolved). The id is derived, not stored, so a wiped runs directory keeps it and no file is created first.
Moving or renaming a checkout while a run is open leaves that run to a person (`stop`, `move`), as renaming the machine
does. An event written before the field existed decodes with an empty checkout, which no engine owns.

### 2.2 Data per kind

Envelope values are limited to ULIDs, enums, numbers, RFC3339 times, lowercase hex, and identifiers matching
`^[a-z0-9][a-z0-9_.:-]{0,63}$` **that `page.Scrub` leaves unchanged**. The charset alone is not enough: the sanitizer's
lowercase `sk-[A-Za-z0-9_\-]{16,}` pattern redacts names such as `task-breakdown-and-plan` or `risk-assessment-review`
(§9 C2). `board.Load` and `config.Load` reject such a name and name the pattern, so the error comes before any event.
Text sections are listed after each struct.

**Opaque machine values** (`meta.json`'s `resume_token` and `fingerprint`) travel in the envelope as lowercase hex
(`resume_hex`, `fingerprint_hex`): hex survives the sanitizer, and the self-check proves it on every write. A text
section would not do, because redacting it is wanted and the value must come back byte-identical (brief §6). A raw
value over 4 KiB is not stored: the field stays empty and `card` shows a warning.

```go
type CardCreatedData struct{ Step string `json:"step"` }                 // text: title, body
type StepEnteredData struct{ From string `json:"from"`; Cause string `json:"cause"` } // cause: id of deciding event
type MovedData       struct{ From string `json:"from"`; To string `json:"to"` }      // text: reason
type StoppedData     struct{ Run *string `json:"run"` }                    // text: reason
type CancelledData   struct{ Run *string `json:"run"` }                    // text: reason

type CheckRun struct {
    Check   string `json:"check"`
    Index   int    `json:"index"`
    Outcome string `json:"outcome"` // pass | not_yet | needs_human | fail
    Code    int    `json:"code"`
    Ms      int64  `json:"ms"`
}

type ClaimedData struct {           // stored at the CLAIM path (§3.1)
    Slot     string     `json:"slot"`      // "<epoch>-<n>", = claim page name
    Agent    string     `json:"agent"`
    Entry    int        `json:"entry"`     // index in step.agents
    Attempt  int        `json:"attempt"`
    ResumeOf *string    `json:"resume_of"` // interrupted run, or null
    Enter    []CheckRun `json:"enter"`     // enter checks that passed for this launch
    When     []CheckRun `json:"when"`      // every when check evaluated while routing
}

type ProcID struct{ PID int `json:"pid"`; Start string `json:"start"` } // start token, §6.3

type RunStartedData struct {        // also the data of `resumed`
    Agent       string    `json:"agent"`
    AgentSHA256 string    `json:"agent_sha256"`
    Attempt     int       `json:"attempt"`
    ResumeOf    *string   `json:"resume_of"`
    Supervisor  ProcID    `json:"supervisor"` // liveness target
    PGID        int       `json:"pgid"`       // agent's group (agent pid)
    StartedAt   time.Time `json:"started_at"`
    Deadline    time.Time `json:"deadline"`   // enforced by the supervisor; tick is the backstop
}

type Usage struct {
    TokensIn int64 `json:"tokens_in"`; TokensOut int64 `json:"tokens_out"`
    CacheRead int64 `json:"cache_read"`; CacheWrite int64 `json:"cache_write"`
    Cost float64 `json:"cost"`; Model string `json:"model"` // model charset-checked, else ""
}

type RunEndedData struct {          // the run record (brief §9)
    Outcome     string    `json:"outcome"`   // done | not_yet | needs_human | failed | timeout | stopped | cancelled | superseded
    ExitCode    int       `json:"exit_code"` // 128+n when signalled; 127 exec failure
    Signal      string    `json:"signal"`
    Agent       string    `json:"agent"`
    AgentSHA256 string    `json:"agent_sha256"`
    Attempt     int       `json:"attempt"`
    StartedAt   time.Time `json:"started_at"`
    EndedAt     time.Time `json:"ended_at"`
    DurationMs  int64     `json:"duration_ms"`
    Usage       *Usage    `json:"usage"`     // meta.json usage, stored, not interpreted
    ResumeHex      string `json:"resume_hex"`      // hex(meta.resume_token), "" when none or > 4 KiB
    FingerprintHex string `json:"fingerprint_hex"` // hex(meta.fingerprint), same rule
}   // text: resume (meta.resume, for a person to copy; redaction there is harmless)
    // step 5 text slots: summary, decisions, session, head-before, head-after, diffstat

type CheckResultData struct {
    Phase  string  `json:"phase"`   // enter | when | exit
    Entry  int     `json:"entry"`   // agent entry, phase when
    ForRun *string `json:"for_run"` // exit: the run judged (null in an agentless step)
    CheckRun
}   // text: output (stdout only, tail 32 KiB) for fail | needs_human. stderr never leaves the machine (brief §9)

type InterruptedData struct {
    Reason    string `json:"reason"`     // supervisor_dead | launch_lost
    Agent     string `json:"agent"`
    ResumeHex string `json:"resume_hex"` // as in RunEndedData
}   // text: resume

type ParkedData struct {
    Status string `json:"status"` // awaiting_human | failed
    Reason string `json:"reason"` // attempts_exhausted | resumes_exhausted | no_agent_matched | gate
                                  // slots step 3: flow_outdated | consent | engine_too_old
}   // text: detail
type CardDoneData struct{}
```

`check_result` is written for every exit check that ends in pass, fail or 76. For an enter or `when` check, it is
written only on a result that sends the card to a human. Passing enter and `when` checks are recorded once in
`claimed`. **A 75 from any check writes no event**: nothing changed, and the check runs again next tick.

## 3. Store

### 3.1 Interface: ai-memory's page calls and nothing more

```go
package store

var (
    ErrExists      = errors.New("store: page exists")  // ai-memory create_only → precondition_failed
    ErrNotFound    = errors.New("store: no such page")
    ErrUnavailable = errors.New("store: unreachable")  // board stops advancing; nothing is lost (R3)
    ErrUnrecoverable = errors.New("store: first version unreadable") // ai-memory: /history diff too_large (§9 C8)
)

type NewPage struct {   // memory_write_page params berimbau uses; create_only is implied
    Path, Body, Kind, Abstract, Tier string
    Tags   []string
    Pinned bool
}
type Summary struct { Path, Title, Kind, Tier string; UpdatedAt time.Time }    // GET /pages, GET /recent rows
type Version struct {                                                          // GET /pages/{path}
    ID, Path, Title, Kind, Tier, Body string
    Pinned     bool
    Supersedes string    // != "" ⇒ more than one version ⇒ tampered
    Author     string    // author.username; "" for root/anonymous
    CreatedAt, UpdatedAt time.Time
}

type Pages interface {
    Create(ctx context.Context, p NewPage) error                           // memory_write_page{create_only:true}
    List(ctx context.Context) ([]Summary, error)                           // GET /pages, sorted by path
    Latest(ctx context.Context, path string) (Version, error)              // GET /pages/{path}
    First(ctx context.Context, path string) (Version, error)               // oldest version; only when Supersedes != ""; may be ErrUnrecoverable
    Changed(ctx context.Context, since time.Time, cursor string) ([]Summary, string, error) // GET /recent (slot: inbox, notifiers)
}

func Cached(inner Pages, dir string) Pages // immutable cache by path; see below
```

There is no overwrite or delete operation, because berimbau never does either. `filestore.(*Store).Overwrite` and
`Delete` exist only for tamper tests.

**`Cached` keeps the first version it saw, forever.** It refetches a path only when `List`'s `UpdatedAt` moved. When the
refetched `Latest` has a different version `ID` from the cached one, the page was overwritten *or deleted and recreated*:
the cached copy keeps counting, and the result is marked `Tampered`. A delete followed by `create_only` leaves the server
with one version and `Supersedes == ""` (§9 C7), so on ai-memory the cache is the only witness. A machine that never saw
the original cannot detect that case; this is a known limit until step 4 decides whether berimbau keys can delete.

| | Event page | Claim page (= the `claimed` event) |
|---|---|---|
| path | `cards/<card>/events/<id>.md` | `cards/<card>/claims/<epoch>-<n>.md` |
| body | §3.2 | §3.2, `kind: claimed` |
| H1 | `# <kind> · <step> · <id>` | `# claimed · <step> · <id>` |
| `kind` (≤64) | `berimbau.<kind>` | `berimbau.claimed` |
| tags | `berimbau`, `card:<card>`, `step:<step>`, `run:<run>` if set | same |
| abstract | one generated line with no free text (`run_ended fix attempt 2 failed`) | `claimed fix by <machine>` |
| create_only / pinned / tier / expires_at | true / true / `semantic` / never | same |
| workspace, project | `config.toml [store]`, one per board | same |
| author | server-stamped from the key → `Record.Author` | the winning claimant |

`GET /pages` returns path, kind and title, so the listing alone is an index of cards, kinds and counts. Each body is
fetched once, into the immutable cache.

### 3.2 Body format

ai-memory rewrites bodies on write. It strips control characters and redacts secret-looking spans (§9 C2). Two rules
follow: the JSON never holds free text or a dangerous key name, and free text lives where redaction is harmless.

`````
# check_result · fix · 01kbz8q4...

```json berimbau-event/1
{"id":"01kbz8q4...","ts":"2026-12-03T14:02:11Z","card":"01kbz7...","kind":"check_result","step":"fix",
 "run":"01kbz8...","actor":{"kind":"engine","id":"engine","machine":"laptop","checkout":"a7d73cf4..."},
 "engine":"0.1.0","flow":"9f2c...",
 "data":{"phase":"exit","entry":0,"for_run":"01kbz8...","check":"review","index":0,"outcome":"fail","code":1,"ms":84120}}
```

## text:output

````text
src/auth.go:42 token is logged ...
````
`````

- The **envelope** is the first fenced block with info string `json berimbau-event/1`. The version marker lets a later
  envelope change coexist with old pages.
- **Text sections** are `## text:<name>`, then a fence one backtick longer than the longest backtick run in the content.
  Names come from a fixed set per kind.
- **`page.Lint`** runs in `Encode` and in a reflection test over every data struct. It enforces three things. No key ends in
  `_key|_token|_secret|_password|_passwd|_credential(s)|_salt|_pepper|_passphrase` (hence `resume_hex`). No map is keyed by
  a user-chosen name. Values follow the safe charset.
- **`page.Encode` self-check**: it runs `page.Scrub`, a port of ai-memory's built-in patterns, over every
  machine-read part of the page: the H1, the envelope, the tags and the abstract. It returns an error if any of them
  changes. Text sections are not checked, because redacting them is harmless: nothing machine-read lives there. The port
  is proved against golden vectors captured from a real ai-memory 3.2.3 server (`internal/page/testdata/scrub/`,
  regenerated by `scripts/scrub-golden`). The step-4 conformance run catches patterns ai-memory adds later.
- **`page.Decode`** is tolerant. A text section ends at its closing fence, the next `## text:` heading, or EOF, because a
  redaction can eat a fence. The envelope's `id` and `card` must equal the path segments, or the page is skipped.
  Unknown JSON fields and unknown kinds are kept.
- Size caps: `output` 32 KiB (tail), card `body` 256 KiB.

### 3.3 File store

Each file is the JSON that `GET /pages/{path}` would return, so the file store and the `Cached` decorator share one format.

```
<root>/<workspace>/<project>/
  pages/cards/<card>/events/<id>.md/v000001.json   # store.Version as JSON, written once
  pages/cards/<card>/events/<id>.md/v000002.json   # only after Overwrite ⇒ tampered
  pages/cards/<card>/claims/<slot>.md/v000001.json
  tmp/
```

```go
package filestore
type Store struct {
    Root, Workspace, Project string
    Author string                    // the "key": stamped on every version; "" behaves like root
    Now    func() time.Time
    Scrub  func(string) string       // nil in prod; tests plug page.Scrub to behave like the server
}
func (s *Store) Overwrite(path, body string) error // test helper: appends v{n+1}
func (s *Store) Delete(path string) error          // test helper: removes the page dir (as memory_delete_page)
```

- **Create-only, first writer wins:** write the version to `tmp/`, fsync, `MkdirAll(pagedir)`, then
  `link(tmp, pagedir/v000001.json)`. `link` fails with `EEXIST` atomically across goroutines and processes, so a
  reader never sees a partial file. The loser gets `ErrExists`.
- `Latest` returns the highest version, with `Supersedes` set when it is v2 or later. `First` returns v1. `List` walks
  `pages/` and sorts by path. `Changed` filters on `UpdatedAt` with a `"<rfc3339nano>|<path>"` cursor.
- Two `Store` values on one root with different `Author` simulate two people.

**`storetest`** is the conformance suite, written against `store.Pages`. It runs on the file store now and, in step 4,
unchanged on ai-memory (behind `BERIMBAU_AIMEM_URL`). It checks these properties:
- create-only returns `ErrExists`, and 10 goroutines plus 10 subprocesses racing on one path give exactly 1 winner;
- after `Overwrite`, `Latest.Supersedes != ""` and `First` returns the v1 body and author;
- after `Delete`, `create_only` on the same path succeeds with `Supersedes == ""` (the server's behaviour, which
  `Cached` must catch);
- the author comes from the store and is `""` for root;
- `List` is sorted, `Changed` pages correctly, and every event kind round-trips byte-identical in the envelope under
  `Scrub`.

### 3.4 eventlog

```go
package eventlog

type Record struct {
    event.Event
    Path     string
    Author   string    // from the store's first version, never from the body
    Tampered bool      // the page had more than one version; Event is decoded from the first one
    StoredAt time.Time // first version's created_at (slot: backdating check in shared mode)
}
type Skip struct{ Path, Why string } // undecodable | path_mismatch | unknown_layout
type History struct { Card string; Records []Record; Skipped []Skip } // events and claims merged, sorted by ID

type Log struct{ /* store.Pages, ids.IDGen, ids.Clock, base Actor/Engine/Flow */ }
func (l *Log) NewEvent(card string, after string, k event.Kind, step string, run *string, data any, text map[string]string) event.Event
func (l *Log) Append(ctx context.Context, e event.Event) error     // events/<id>.md. ErrExists with an identical ENVELOPE = an earlier success
func (l *Log) Claim(ctx context.Context, e event.Event) (created bool, err error) // claims/<slot>.md. ErrExists → (false, nil)
func (l *Log) Load(ctx context.Context, card string) (History, error)
func (l *Log) LoadAll(ctx context.Context) ([]History, error)      // one List, then Latest per uncached path
func (l *Log) Hook(func(Record))                                   // slot step 3: notifiers, called after each successful write
```

`Append` compares envelopes, not bodies, on `ErrExists`: the server rewrites text sections (redaction, stripped ANSI),
so a retry of an event that landed has a different body but the same envelope (§9 C2, interrogate finding 8).

`Claim` returning `created` is not a win. A contender whose view is one epoch stale computes a slot nobody else contends
for, and its create succeeds (§9 C1). The engine refolds after the claim and launches only when the fold made that run
`Active`.

`Load`:
1. Take the `cards/<card>/{events,claims}/*.md` rows from `List`.
2. `Latest` each one through the cache. If `Supersedes != ""`, call `First` and set `Tampered`. If the cache already
   held a different version, the cached one counts and `Tampered` is set. If `First` returns `ErrUnrecoverable`, the
   page becomes `Skip{tampered_unrecoverable}`.
3. Decode the page, and skip it on a path mismatch.
4. Set `Author` from the store.
5. Sort by `ID`.

A broken or foreign page never stops the board. It only appears as a `Skip` in `berimbau card`. The tamper and author
checks run on claims too, because a claim is an event.

## 4. State

### 4.1 Card

```go
package state

type Status string // idle running awaiting_human interrupted stopped failed cancelled done
type Phase  string // enter | claimed | agent | exit | held | closed

type Run struct {
    ID, Agent, Machine, Slot string
    Checkout                 string // the claimant's (§2.1)
    Entry, Attempt           int
    ResumeOf                 *string
    ClaimedAt                time.Time
    Started                  *event.RunStartedData // nil while only claimed
    Ended                    *event.RunEndedData
    ResumeToken              string                 // hex-decoded resume_hex of interrupted / run_ended
    ResumeHint               string                 // text `resume`, shown to people only
}
type Feedback struct{ From, Source, Text string }    // From: event id; Source: check:<name> | reject (step 3)
                                                     // Text: the stored stdout; the launch prefers the local file (§6.1)

type Card struct {
    ID, Title, Body string
    Step            string
    Status          Status
    Phase           Phase
    Reason, Detail  string
    Head            string     // id of the last record; next event id must be greater
    Epoch           string     // id of the event that opened this visit to Step
    Launches        int        // claims accepted in this epoch → next slot = Epoch-(Launches+1)
    Attempts        int        // attempts used in this epoch
    Resumes         int        // resumes used in the current attempt
    Feedback        *Feedback
    Active          *Run       // the run the card is waiting on
    LastRun         *Run       // last closed run of this epoch: RUN_ID for checks, resume source
    ExitPassed      []int      // exit-check indexes passed for LastRun (or for the epoch, agentless step)
    Open            []Run      // claimed or started and not ended, including orphans of stop/move/cancel
    Warnings        []string   // tampered, ignored, actor≠author
    // folded now, used from step 3:
    FlowPin   string           // Flow of card_created
    Owner     string
    Approvals []string
}

func Fold(h eventlog.History) Card
func (c Card) NextSlot() string // fmt.Sprintf("%s-%d", c.Epoch, c.Launches+1)
```

### 4.2 Fold table

Resetting the epoch sets `Epoch=e.ID`, sets `Launches`, `Attempts` and `Resumes` to 0, and clears `Feedback`,
`ExitPassed`, `LastRun` and `Active`. The step's approvals are dropped too. A run left in `Open` by a reset is an
orphan, and tick closes it. An event on a `cancelled` card is ignored with a warning, except `run_ended`, which still
closes its run.

| Event | Guard (else: warning, no effect) | Effect |
|---|---|---|
| `card_created{step}` | first record | `Step`, `idle/enter`, reset epoch, Title/Body, FlowPin |
| `step_entered{from}` | not cancelled | `Step=e.Step`, `idle/enter`, reset epoch |
| `moved{to}` | not cancelled | `Step=to`, `idle/enter`, reset epoch |
| `claimed{slot}` | `slot == NextSlot()`, status `idle` or `interrupted` | `running/claimed`, `Launches++`, `Active=Run{attempt: data}`, add to `Open` |
| `run_started` | `run == Active.ID` | `running/agent`, `Active.Started` |
| `resumed` | `run == Active.ID` | same as `run_started`, and `Resumes++` |
| `interrupted` | `run == Active.ID` | `interrupted/enter`, close the run, `LastRun = run` with ResumeToken |
| `run_ended` | run is not `Active` | close it in `Open`, nothing else |
| `run_ended{done}` | Active | `running/exit`, `LastRun`, `ExitPassed=nil` |
| `run_ended{not_yet}` | Active | `idle/enter`; attempts unchanged |
| `run_ended{needs_human}` | Active | `awaiting_human/held`, Reason `agent_needs_human` |
| `run_ended{failed\|timeout}` | Active | `Attempts++`, `Resumes=0`, `idle/enter`, Detail = outcome |
| `check_result{enter\|when, fail\|needs_human}` | phase `enter` | `awaiting_human/held`, Reason `<phase>_check_<outcome>`, Feedback = output |
| `check_result{exit, pass}` | phase `exit` | append index to `ExitPassed` |
| `check_result{exit, fail}` | phase `exit` | `Attempts++`, `Resumes=0`, `Feedback = {check, output}`, `idle/enter` |
| `check_result{exit, needs_human}` | phase `exit` | `awaiting_human/held`, Feedback = output |
| `parked{status, reason}` | not closed | `Status=status`, `held`, Reason, Detail |
| `card_done` | not closed | `done/closed` |
| `stopped` | not closed | `stopped/held`, `Active=nil` (the run stays in `Open`) |
| `cancelled` | — | `cancelled/closed`, `Active=nil` |
| reserved kinds | — | no-op (step 3: `rejected` resets the epoch and sets Feedback; `approved`/`assigned` fill slots) |
| after all records: a `Skip{tampered_unrecoverable}` in `History` | not closed | `awaiting_human/held`, Reason `log_tampered` (§9 C8); only `cancel` leaves it |

A `claimed` event the guard ignores does not enter `Open`: its run was never launched, because the engine launches only
after a refold shows the run `Active` (§3.4).

**Derived values:**
- `BERIMBAU_ATTEMPT = Attempts + 1`. These do not use an attempt: 75, 76, interruption, stop, cancel, move.
- Resumes count per attempt. They reset when an attempt is used, so `max_resumes` applies to each attempt.
- Feedback is the latest exit-check failure output in the epoch (step 3: or the reject reason). It is written to
  `feedback.txt` for the next launch. A plain agent failure keeps the earlier feedback.
- An epoch opens with `card_created`, `step_entered`, `moved` (and `rejected` in step 3). This is the brief's
  "reject and move reset attempts and remove the approvals for that step".
- Leaving `awaiting_human`, `stopped`, `failed` or `done` in steps 1–2 is done with `move` (moving to the same step
  re-enters it). Step 3 adds `approve`, `reject` and `take` as new fold rows, not new mechanisms.

## 5. board.toml and config.toml (steps 1–2 fields)

```toml
min_engine = "0.1.0"                 # recorded; enforced in step 3

[defaults]                           # each [[step]] can override any of these
max_attempts  = 3
max_resumes   = 2
timeout       = "30m"
check_timeout = "15m"                # the reviewer is an exit check (brief §5)
on_exhausted  = "awaiting_human"     # | "failed"

[[step]]
id     = "fix"
agents = [
  { name = "fixer-ui", when = [{ check = "touches-frontend" }], params = { lang = "ts" } },
  { name = "fixer", isolated_home = true },   # reads outside text → own HOME, no credentials
]
enter  = [{ check = "pr-exists" }]
exit   = [{ check = "review", params = { strict = true } }]
gate   = "none"                      # none | human (steps 1–2: human ⇒ parked{gate})
owner  = "github:login"              # recorded; step 3
next   = "validate"                  # absent ⇒ passing this step makes the card done
requires = ["claude>=2"]             # recorded only
```

```go
package board
type Board struct { MinEngine string; Defaults Limits; Steps []Step } // Steps[0] is where `new` puts a card
type Step struct {
    ID string; Agents []AgentEntry; Enter, Exit []CheckRef
    Gate, Owner, Next string; Requires []string
    Limits                                     // inline overrides
}
type Limits struct { MaxAttempts, MaxResumes *int; Timeout, CheckTimeout *Duration; OnExhausted *string }
type AgentEntry struct { Name string; When []CheckRef; Params map[string]any; IsolatedHome bool }
type CheckRef   struct { Check string; Params map[string]any }
func Load(root string) (*Board, error)                      // strict: unknown keys are errors
func (b *Board) Limits(step string) Resolved                // step > defaults > engine defaults
func (b *Board) Agent(name string) (argv []string, sha256 string, err error) // .berimbau/agents/<name>; slot step 5: agent.md + runner
func (b *Board) Check(name string) (argv []string, err error)                // .berimbau/checks/<name>
```

Validation: step ids are unique and match `^[a-z0-9][a-z0-9_-]{0,63}$`. Every `next` exists, and no cycle runs only
through agentless steps. Every agent and check resolves to an executable. `gate` and `on_exhausted` take only their
listed values. A step with no agents is a checks-only step: enter checks, then exit checks, then gate, `next` or done.

```toml
# ~/.config/berimbau/config.toml
identity    = "github:login"
machine     = "laptop"              # default: hostname, lowercased, other chars → "-", ≤64; must pass §2.2
kill_grace  = "10s"                 # TERM → KILL
inline_wait = "20s"                 # per tick, total time spent waiting for checks before yielding

[store]
kind = "file"                       # slot step 4: "ai-memory" + url, key_env, workspace, project
root = ".berimbau/store"            # git-ignored, like runs/

[env]                               # extra variables passed through, per agent or check
"agent:fixer"        = ["GOFLAGS"]
"check:tests-pass"   = ["CI"]
```

## 6. Runs

### 6.1 Run directory (`.berimbau/runs/`, git-ignored)

```
.berimbau/runs/
  .lock                                   # flock: tick (non-blocking) and commands (blocking, 15 s)
  <card>/card.md                          # Card.Body, written before each launch → BERIMBAU_CARD
  <card>/<run>/                           # one agent run
     spec.json proc.json exit.json        # engine ⇄ supervisor
     stdout.log stderr.log supervisor.log # never shared
     feedback.txt params.toml approvals.json ("[]" in steps 1–2) home/ (isolated_home)
     meta.json progress.json              # written by the agent, optional
  <card>/jobs/<slot-or-run>/<phase>-<entry>-<index>/   # one check job: same spec/proc/exit files, stdout.log, stderr.log
  <card>/feedback/<check_result id>.txt   # full stdout + stderr of a failed check, never shared
```

A check job's directory is keyed by the claim slot (enter and `when`) or the run (exit). A result therefore cannot
leak into another launch. The job directory is deleted after a 75 or after its result has been written as an event, so
the next attempt runs the check again. It is also deleted, with no event, once the card no longer waits on its key
(§7.2 row 0), so a stop, cancel or move ends the check and its result is never recorded.

**Feedback stays local.** Before writing a failing `check_result`, the engine writes `feedback/<event id>.txt` with the
job's stdout then stderr (the event id is minted first, so a crash in between only leaves an unused file). The event
carries stdout only, for people and `report`. On launch, `feedback.txt` is the local file for `Feedback.From`, or the
stored stdout when that file is missing (another machine, a wiped run dir). The agent thus gets the check's full,
unredacted output, and stderr never reaches the store (brief §6 and §9; §9 C5).

### 6.2 Supervisor (`berimbau __run <dir>`)

Agents and checks use the same mechanism. One way to run a process means one way to time it out, stop it and observe it.

```go
package contract
type Spec struct {
    Argv []string; Dir string; Env []string        // Env is complete and already clean
    Timeout, Grace time.Duration
    LaunchBy time.Time                              // refuse to start after this (wall clock)
    Stdout, Stderr string                           // stdout.log, stderr.log for agents and checks
}
type Proc struct { Supervisor, Agent ProcID; StartedAt, Deadline time.Time } // PGID() = Agent.PID (§12)
type Exit struct {
    Code int; Signal string; Err string             // 127 + Err when exec failed
    TimedOut, Stopped, Killed bool
    EndedAt time.Time
}
type Meta struct { Resume, ResumeToken, Fingerprint string; Usage *event.Usage } // meta.json ≤256 KiB, brief's names

package supervise
func Launch(self []string, dir string, s contract.Spec) (contract.Proc, error)
func Main(dir string) int
func Signal(dir string, p contract.Proc) error   // stop: TERM the supervisor (start token checked); if dead, KILL the group under the guard
```

**`Launch`** (tick side):
1. Write `spec.json`, using temp + rename.
2. Spawn `self + [dir]` with `SysProcAttr{Setsid: true}` (a new session: no SIGHUP when the terminal closes, which
   helps on WSL). stdin is `/dev/null`, stderr goes to `supervisor.log`, and fd 3 is a pipe.
3. Read until EOF on fd 3, up to 5 s, then read `proc.json`. Reap the child in a goroutine.

**`Main`**:
1. If now is after `LaunchBy`, exit without starting anything.
2. Start the agent with `Setpgid: true`, so pgid is the agent's own pid and *not* the supervisor's group. stdin is
   `/dev/null`.
3. Create `proc.json` with `O_EXCL`. A second supervisor for the same directory exits without starting anything.
   Close fd 3.
4. Wait for the first of three things: the agent exits, the deadline passes, or a SIGTERM arrives.
   - On the deadline or SIGTERM: `kill(-pgid, TERM)`, wait `Grace`, then `kill(-pgid, KILL)`. Set `TimedOut`, `Stopped`
     and `Killed` to match.
   - After the agent is reaped, `kill(-pgid, KILL)` once, which removes grandchildren left in the group.
5. Write `exit.json` (temp, fsync, rename), then exit.

`kill(-pgid)` never reaches the supervisor, so `exit.json` is always written: for a normal exit, a timeout, a stop or a
cancel. The supervisor holds no store, key or board, and it is about 120 lines long.

### 6.3 Liveness

```go
package proc
type Procs interface {
    Token(pid int) (token string, alive bool)        // alive=false: missing or zombie
    SignalGroup(pgid int, sig syscall.Signal) error
    GroupAlive(pgid int) bool                        // kill(-pgid, 0) == nil
}
func Alive(p Procs, id event.ProcID) bool            // exists AND same token
```

- Linux/WSL token: `<boot_id>:<starttime>`, from `/proc/sys/kernel/random/boot_id` and field 22 of `/proc/<pid>/stat`
  (parsed after the last `)`). State `Z` counts as dead.
- macOS token: `<kern.boottime>:<p_starttime>` via `unix.SysctlKinfoProc`. `SZOMB` counts as dead.
- Group-kill guard against pid reuse: signal `-pgid` only if the supervisor is alive, or if the group is alive and no
  process has pid == pgid (only remnants of our group are left, and a pgid is not reused while members remain).
- `observe` reads liveness **before** `exit.json`. The supervisor writes `exit.json` and then dies, so "dead and no
  exit.json" is always a real interruption, never a race.

### 6.4 Agent and check environment (brief §6)

```go
func contract.Env(in EnvInput, lookup func(string) (string, bool)) []string
// exactly: PATH, HOME, BERIMBAU_CONTRACT=1, BERIMBAU_PROJECT, BERIMBAU_CARD_ID, BERIMBAU_CARD, BERIMBAU_STEP,
// BERIMBAU_RUN_ID/RUN_DIR (check: LastRun; unset when none), BERIMBAU_ATTEMPT (agent only),
// BERIMBAU_FEEDBACK (when Feedback), BERIMBAU_RESUME (resume launch with a token), BERIMBAU_APPROVALS (always a file),
// BERIMBAU_PARAMS (always a file), plus config [env] names for that agent/check. HOME = runDir/home when isolated_home.
```

## 7. Tick

### 7.1 Loop

The code refined the `Facts` and `Action` shapes below; §12 lists the differences.

```
tick:
  flock .berimbau/runs/.lock, non-blocking            → held: exit 0 "tick already running"
  board.Load; flow := Deps.Flow()                     → invalid board: error, nothing touched
  hs := Log.LoadAll                                   → ErrUnavailable: exit 3, nothing touched
  for each card, by id:
     loop ≤ 16:
        c := Fold(Log.Load(card))                    # refold from the store after every act
        a := Decide(c, step, observe(c), env)
        if a is Nothing or Yield: break
        act(a)                                        # a per-card error is reported; other cards continue
```

`env` holds this checkout's id (§2.1), the time, whether any *other* card is `running` (**one running card at a time in v1**,
because several cards at once is out of scope), and the inline-wait budget left.

```go
type Facts struct {
    Now      time.Time
    Run      *RunFacts  // Active or an Open run of this checkout
    Job      *RunFacts  // the check job Decide asked for last, if its dir exists
}
type RunFacts struct { Proc *contract.Proc; Exit *contract.Exit; SupervisorAlive, GroupAlive bool }

func Decide(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env) Action // PURE

type Action interface{ action() }
type ( Nothing struct{}; Yield struct{}
       CloseOrphan struct{ Run, Outcome string }        // stopped | cancelled | superseded
       Adopt struct{ Run string }                        // run_started/resumed from proc.json
       LoseLaunch struct{ Run string }                   // interrupted{launch_lost}
       Finish struct{ Run string }                       // run_ended from exit.json + meta.json
       Interrupt struct{ Run string }                    // kill remnants, interrupted{supervisor_dead}
       Backstop struct{ Run string }                     // Signal a stuck supervisor
       RunCheck struct{ Phase string; Entry, Index int } // start a job, or consume its exit.json
       Advance struct{ To string }                       // step_entered
       Done struct{}; Park struct{ Status, Reason, Detail string }
       Launch struct{ Entry int; ResumeOf *string } )   // claim, materialize, supervise.Launch, run_started
```

### 7.2 Decide (first match wins)

A run is "mine" when `run.Checkout == env.Checkout`: its claim came from this checkout (§2.1). The machine name plays
no part. An active run of another checkout, on this machine or another, gives `Nothing`, which is the slot for shared
boards.

| # | Condition | Action |
|---|---|---|
| 0 | a check job of mine whose key is not the one the card waits on (below), unless it is still starting | `DropJob` (stop it through its supervisor, remove its directory, no event) |
| 1 | an `Open` run of mine that is not `Active`, with `exit.json`, or a dead supervisor, or no `proc.json` after `LaunchBy`, or no run directory at all | `CloseOrphan` (outcome from status: stopped / cancelled / superseded; kills remnants under the guard) |
| 2 | status `cancelled`, `done`, `failed`, `stopped`, `awaiting_human` (incl. `log_tampered`) | `Nothing` |
| 3 | `running/claimed`, `proc.json` present | `Adopt` |
| 4 | `running/claimed`, no `proc.json`, now > `LaunchBy` | `LoseLaunch` (before it: `Nothing`) |
| 5 | `running/agent`, `exit.json` present | `Finish` |
| 6 | `running/agent`, supervisor dead, no `exit.json` | `Interrupt` |
| 7 | `running/agent`, alive, now > `Deadline + Grace + 60s` | `Backstop` |
| 8 | `running/agent` otherwise | `Nothing` |
| 9 | `running/exit` (or checks-only step), next exit check not passed | `RunCheck{exit}` |
| 10 | `running/exit`, all passed | `Park{awaiting_human, gate}` if gate=human; else `Advance{next}`; else `Done` |
| 11 | `interrupted`, `Resumes < max_resumes` | `Launch{LastRun.Entry, ResumeOf: LastRun.ID}` (another checkout's run: `Nothing`, the shared-board slot) |
| 12 | `interrupted`, otherwise | `Park{awaiting_human, resumes_exhausted}` |
| 13 | `idle/enter`, `Attempts >= max_attempts`, or a checks-only step with `Feedback` in this epoch | `Park{on_exhausted, attempts_exhausted, last failure}` (rerunning an unchanged check is pointless) |
| 14 | `idle/enter`, another card is `running` | `Nothing` (WIP = 1) |
| 15 | `idle/enter`, next enter check not passed for `NextSlot()` | `RunCheck{enter}` |
| 16 | `idle/enter`, step has agents, routing not decided | `RunCheck{when, entry, index}`; no entry left → `Park{awaiting_human, no_agent_matched}` |
| 17 | `idle/enter`, step has agents, routing decided | `Launch{entry}` |
| 18 | `idle/enter`, checks-only step | phase moves to exit: rows 9–10 with run = null |

The key a card waits on: `NextSlot()` while `idle` (enter, `when`, and exit in a checks-only step); `LastRun.ID` while
`running/exit`; none in every other status and phase. So a `stopped`, `cancelled`, `awaiting_human`, `failed`, `done`
or `interrupted` card keeps no job, a `running/claimed` or `running/agent` card drops its slot's passes, and a `moved`
card's new epoch makes every older key stale. A job still starting (no `proc.json` before `LaunchBy + 5s`) is left
until it is alive or lost, so no check starts after its directory is gone.

`RunCheck` starts the job if its directory is missing, then waits on it within the inline budget. A job that is still
running gives `Yield`. When the job has ended, its result is handled as follows:
- **pass**: enter/when passes stay in the job directories of the slot and are copied into `claimed`; an exit pass is
  written as `check_result`.
- **75**: the directory is deleted, and the card yields.
- **76 or fail**: written as `check_result`.

A job whose supervisor died is deleted and run again, since checks are idempotent by contract.

### 7.3 Acts, write order, crash recovery

`[E]` is an event write and `{S}` is a side effect. For every boundary, the table gives what the next tick sees.

**Launch:**
1. `[E claimed]` via `Log.Claim` at `claims/<NextSlot()>.md`, with a new run id, the entry, the attempt, `resume_of`,
   and the enter/when results. Then refold. Unless the fold shows this run `Active`, skip the card: either the slot was
   taken (`created == false`) or a `moved`/`stopped`/`cancelled` landed between our read and our claim, so the claim
   is stale (§9 C1). No side effect has happened yet. A stale claim the fold accepted and a later event then closed sits
   in `Open` with no run directory, and row 1 closes it.
2. `{S}` Materialize the run directory: `card.md`, `feedback.txt`, `params.toml`, `approvals.json`, `home/`, `spec.json`
   (with `LaunchBy = now + 30s`).
3. `{S}` `supervise.Launch`, which returns `Proc`.
4. `[E run_started]`, or `[E resumed]` when `ResumeOf` is set (`BERIMBAU_RESUME` = `LastRun.ResumeToken`, unset when empty).

| Crash after | Next tick sees | Recovery |
|---|---|---|
| 1 or 2 | `running/claimed`, no `proc.json` | after `LaunchBy`: `LoseLaunch` → `[E interrupted{launch_lost}]` → resume path, no attempt used |
| 3 | `running/claimed`, `proc.json` | `Adopt` → `[E run_started]` from `proc.json` |
| 3, the supervisor is slow | no `proc.json` before `LaunchBy` | the supervisor refuses to start after `LaunchBy`, so a lost launch never coexists with a late agent |

The claim *is* the `claimed` event, so there is no window in which a claim page exists without its event.

**Finish** (`exit.json` present): `{S}` read `exit.json` and `meta.json`, then `[E run_ended]` with outcome
`Stopped → stopped`, `TimedOut → timeout`, `0 → done`, `75 → not_yet`, `76 → needs_human`, any other code
`→ failed`. After a crash, `exit.json` is still there and the act repeats. The fold accepts the first `run_ended` per
run, and row 5 no longer matches after it.

**Interrupt**: `{S}` `SignalGroup(pgid, KILL)` under the guard, in case the supervisor died alone. `{S}` read
`meta.json`. `[E interrupted{supervisor_dead}]` with `resume_hex` and text `resume`. A crash before the event gives the
same facts next tick, and the kill is idempotent. A resumed run gets a fresh deadline.

**RunCheck → `check_result`**: one event per consumed result. A crash before the event leaves `exit.json` in the job
directory, so the result is consumed again. A crash after it changes the fold, so the job is not consumed twice.

**Park / Advance / Done**: one event each. A crash before the event leaves the same state, so `Decide` returns the same
action.

**stop / cancel / move** (CLI, under the lock): `[E stopped|cancelled|moved]` first, then `supervise.Signal` when the
active run is mine and alive. The next tick (row 1) finds `exit.json{Stopped}` and writes
`run_ended{stopped|cancelled|superseded}`. A crash after the event leaves an orphan in `Open`, which row 1 closes.
**The intent goes into the log before the process dies.** If the kill went first, a crash before the event would turn a
person's stop into a failed attempt.

The command then applies row 0 to the card as its event left it: each check job in this checkout that the card no
longer waits on is stopped through its supervisor and its directory removed, with no event. A command from another
checkout, a crash after the event or a failed signal leaves the job to the next tick here, where row 0 matches first.

**Offline**: a store error aborts the act before any side effect that depends on the failed write, because the claim
precedes the spawn. Detached runs keep going, and their `exit.json` waits on disk. The first good tick writes
`run_ended` with the true `ended_at`. The `ts` field is only the write time.

### 7.4 Scenarios against the brief

| Brief rule | Where |
|---|---|
| dead pid (pid + start time) → interrupted → resume without an attempt, up to `max_resumes`, then human | rows 6, 11, 12; fold `interrupted`/`resumed` |
| timeout → TERM then KILL to the group, counts as a failed attempt | supervisor deadline → `exit.json{TimedOut}` → `run_ended{timeout}`; row 7 is the backstop |
| idle → enter checks → first matching `when` → claim → detached start | rows 15–17, Launch |
| finished → exit checks → exit-code rules → gate or `next` | Finish, rows 9–10 |
| attempts run out → awaiting_human (or failed) with reason | row 13 → `parked{attempts_exhausted}` with the last check output as detail |
| review ⇄ fix: a failed exit check's output becomes `BERIMBAU_FEEDBACK`, same agent again | fold `check_result{exit, fail}` → row 13 or 17 |
| `move` resets attempts | epoch reset |
| `stop` keeps the card in its step, paused; `cancel` closes it | `stopped/held`, `cancelled/closed` |

## 8. Tests (fake agents and the file store only)

The harness:
- The test binary is its own supervisor: `TestMain` dispatches `BERIMBAU_TEST_SUPERVISE=1` to `supervise.Main`.
- `Deps.Flow` is a constant, so tests need no git.
- Tests run with `PATH=/usr/bin:/bin`. If a test needs git, `gh`, Claude or a server, the boundary leaked.
- `testkit.Clock` is real time plus a forward-only offset, so `LaunchBy` and deadlines stay coherent with the real
  supervisor.

1. **page**: round-trip every kind; golden bodies; the `Lint` reflection test over every data struct; `Scrub` over every
   encoded body leaves the envelope byte-identical; hostile text (`X_TOKEN=` as the last line, nested fences, ANSI) still
   decodes; an uppercase ULID in the `01KEAA` window is shown to break and a lowercase one to survive.
   `Scrub` equals the real server's output on every golden vector in `testdata/scrub/`. Interrogate regressions:
   `Encode` refuses a step named `task-breakdown-and-plan` (H1, tags, abstract and envelope all checked); resume tokens
   shaped like a JWT, base64 JSON, `SESSION_KEY=…` and `session-token: …` round-trip byte-identical through `Scrub`.
2. **storetest** on the file store (§3.3).
3. **eventlog**: a tampered event or claim → the first version wins, with a warning; author ≠ actor → warning; a cache hit
   avoids `Latest` (counting wrapper); `Append` retried after the store redacted a text section (store `Scrub` on,
   output holding `DB_PASSWORD: x`) → nil; `Delete` + recreate of an event or a claim on a cached log → the cached first
   version counts, `Tampered`; `First` returning `ErrUnrecoverable` → `Skip{tampered_unrecoverable}` and the card
   parks with `log_tampered`.
4. **state.Fold**: one table row per line of §4.2; a fuzz test checks that no prefix panics and that ignored events only
   add warnings.
5. **engine.Decide**: one table test per row of §7.2. It is pure: `Card` and `Facts` in, `Action` out.
6. **Tick end to end** with real processes:
   - `true` advances, and the last step gives `done`;
   - `false` ×3 → `awaiting_human{attempts_exhausted}`, and with `on_exhausted="failed"` → `failed`;
   - a counter script that exits 75 twice → three runs, all at `BERIMBAU_ATTEMPT=1`;
   - `exit 76` → `awaiting_human`;
   - `sleep 30` with `timeout="300ms"` → `timeout`, an attempt used, and the grandchild `sleep` is gone too;
   - `trap '' TERM; sleep 30` → the KILL escalation;
   - an exit check that prints "fix X" and fails twice → the next runs read `BERIMBAU_FEEDBACK` = "fix X" with
     `BERIMBAU_ATTEMPT` 2 and 3, then the card advances;
   - an exit check that exits 75 → no event across 5 ticks;
   - an enter check `false` → the agent never ran (marker file);
   - `when` on entry 0 is false → entry 1 runs;
   - an agent writes `meta.json {"resume_token":"t1"}` and sleeps, the test `kill -9`s the **supervisor** → the
     remnants are killed, `interrupted`, the resumed run sees `BERIMBAU_RESUME=t1` with the same attempt, and past
     `max_resumes` the card goes to `awaiting_human`;
   - a fake `Procs` with the right pid and the wrong token → dead;
   - an `env` dump → exactly the contract variables plus the allowed ones, stdin is EOF, and the agent's pgid differs from
     the supervisor's;
   - detached: tick in one `Engine`, drop it, build another over the same directories, tick → `run_ended`;
   - stop, cancel or move on a live `sleep` → the group is dead and the right `run_ended`, with attempts unchanged.
7. **Crash injection**: `engine.crash(point)` panics at each boundary in §7.3, then ticks run until the card is quiet.
   The final event kinds must equal the uncrashed run's, an agent invocation counter must show no double launch, and no
   process may be left running.
8. **Offline**: a `Pages` wrapper that returns `ErrUnavailable`. The run finishes while the store is down, and the next
   good tick records `run_ended` once.
9. **Two checkouts on one machine**: two engines with the same machine name, separate roots (run directories and
   locks) and one store tick the same idle card at once, for five cards in a row → each card has one claim, one run
   that ends `done`, and one agent invocation.
   **Stale claimant**: engine B folds the card, a `move` lands, engine A claims the new slot, then B claims its old slot
   → B's create succeeds but B launches nothing (agent invocation counter = 1), and nothing is left in `Open`.
10. **Feedback and stderr**: a failing exit check prints `SESSION_TOKEN: is written to the log` on stdout and an email
   on stderr, with the store's `Scrub` on → the next run's `BERIMBAU_FEEDBACK` holds both lines unredacted; the stored
   `check_result` holds no stderr line.
11. **config**: hostname `PC` → machine `pc`; a `machine` that fails §2.2 is a config error.

## 9. Conflicts with the brief

- **C1 (real). `claims/<run>.md` cannot arbitrate.** Each contender mints its own run ULID, so two contenders write two
  different paths and both win. The key must be one that every contender computes the same way from the shared log:
  `claims/<epoch>-<n>.md`, with the run id inside the claim. The claim page is the `claimed` event itself, so claiming
  stays one write. All three arena candidates found this independently.
  *Interrogate:* the slot alone is not enough. A contender whose view is one epoch stale computes a slot nobody else
  contends for, and its create succeeds (reproduced on ai-memory 3.2.3: two launches, one untracked). Fix: launch only
  when a refold after the claim shows the run `Active` (§3.4, §7.3).
- **C2 (real, from ai-memory behaviour the brief doesn't mention). Pages are rewritten on write.**
  `Wiki::write_page_inner` runs the body through the sanitizer (`ai-memory-wiki/src/wiki.rs:3054`, again at `:3086`), and
  `scrub_frontmatter_strings` does the same to the title, tags and abstract. Its generic pattern
  ``(?i)\b[A-Z][A-Z0-9_]*_(KEY|TOKEN|SECRET|…)"?\s*[=:]\s*\S+`` matches the JSON `"resume_token": "abc",` and eats the
  closing quote, which breaks the event. `EAA[A-Za-z0-9]{20,}` (Meta tokens) redacts every *uppercase* ULID minted
  2026-01-06 18:44:32–19:02:00 UTC (prefix `01KEAA`), and again every 397.7 days (`01MEAA` on 2027-02-08). The fixes:
  - lowercase ULIDs;
  - free text kept out of the JSON, in text sections, where redaction is harmless because nothing there is machine-read;
  - no dangerous key names (`page.Lint`);
  - names (steps, agents, checks, machine) must survive `page.Scrub`: the lowercase `sk-…{16,}` pattern redacts
    `task-…`, `risk-…`, `ask-…` names (interrogate finding 1);
  - opaque `resume_token` and `fingerprint` travel as hex in the envelope, never as text (finding 2);
  - the encode-time self-check covers the H1, envelope, tags and abstract, and the scrub port is pinned by golden vectors
    from the real server;
  - `Append` compares envelopes on retry, because the server changes text sections (finding 8).
- **C3 (addition). Two engine kinds beyond the "initial" list:** `parked` and `card_done`. They record decisions that
  depend on the board (R2), so replay never reads `board.toml`. `card_edited` is reserved for step 5, for "the plan step
  writes the task into the card".
- **C4 (interpretation).** The brief's "run record in `run_ended` … check results" can't be literal: exit checks can stay
  at 75 across ticks, and events are immutable. `run_ended` is written when the process ends, and `report` joins
  `check_result` by `for_run`.
- **C5 (now follows the brief).** The first draft stored a check's stdout and stderr in `check_result`. Interrogate showed
  both problems: the stored copy is redacted, so the fix agent lost the very lines about a secret (finding 6), and stderr
  carried an email and home paths that the sanitizer does not touch (finding 7). Now `check_result` stores stdout only,
  and `BERIMBAU_FEEDBACK` comes from a local file with stdout and stderr, unredacted (§6.1). Stderr never leaves the
  machine, as brief §9 says.
- **C6 (detail).** "Stdin is closed" is implemented as `/dev/null`, which reads as EOF and is safer than a closed fd 0.
  "tick doesn't block" means it never waits for an agent. It waits at most `inline_wait` per tick for checks, and at most
  `kill_grace` when a person stops a run.
- **C7 (real, missed by the brief). Delete and recreate defeats the tamper rule and first-writer-wins.** After
  `memory_delete_page`, `create_only` on the same path succeeds, and the page has one version with
  `Supersedes == null` (reproduced on ai-memory 3.2.3). Simplest fix chosen: `Cached` keeps the first version it saw and
  flags any later version id as tampered (§3.1). A machine that never saw the original cannot tell; step 4 decides
  whether per-person keys can delete at all.
- **C8 (real, missed by the brief). "Its first version counts" is not always readable.** ai-memory has no route that returns
  an old body; `/history` returns a diff capped at 1,000 changed lines (`status: too_large` beyond). Simplest fix chosen:
  the cache answers first when it can; otherwise `First` returns `ErrUnrecoverable`, the page is skipped, and the card
  parks with `log_tampered` until a person cancels it. It never folds a forged version.
- **Machine name (minor, finding 9).** The default `machine = hostname` fails the §2.2 charset on hosts like `PC`. The
  default is now lowercased and sanitized, and an explicit `machine` is validated.

## 10. Slots for steps 3+

| Later | Slot |
|---|---|
| consent, `take` | a `Decide` row before 15 → `Nothing` without consent; `Park.Reason = consent`; `take` un-stops and resumes with `LastRun.ResumeToken` |
| flow version, `update`, `min_engine` | `Card.FlowPin`, `Deps.Flow`, `Park.Reason = flow_outdated \| engine_too_old`; `flow_version_set` at `board/events/<id>.md` |
| gates, approve/reject, owners | row 10 already parks with `gate`; fold rows for `approved`/`rejected`/`assigned`; `Record.Author` vs `actor.id` refusal; `approvals.json` already passed |
| inbox, notifiers | `Pages.Changed`; `Log.Hook` after every write (event JSON on stdin) |
| ai-memory store | `store/aimemory` implementing `Pages` (MCP `memory_write_page`; REST `/pages`, `/pages/{p}`, `/history/{p}`, `/recent`), `store.Cached` in front, `storetest` unchanged |
| runner kit, report | `board.Agent` resolves `agents/<name>.md` plus the shared runner; `run_ended` step-5 text names; report = fold of `run_ended` + `check_result` by run |
| several cards, shared board | remove row 14; `Run.Checkout` already gates every local act; `Record.StoredAt` vs ULID time for backdated events; `IDGen.New(after)` keeps order causal under clock skew |

## 11. Synthesis note (how this design was made)

Arena with three independent candidates on the same brief and grounding: Fable, Opus, and the session model. The
cross-judge was **skipped**: every entry in the configured judge pool is a Claude model, the same vendor as the
parent, so none qualified.

- **Convergence (strong):** all three put the store seam at the page level with one codec above it, kept the fold free
  of the board, used observe → pure decide → act, used a store-less per-run supervisor that writes `exit.json`, and
  independently found C1.
- **Base: candidate 1.** It was the only one whose body survives the sanitizer (C2), and its invariants were the
  cleanest: one transition per event, the claim page *is* the `claimed` event, and decisions are their own kinds instead
  of a `then` field on fact events.
- **Grafts from candidate 2:** the smaller store interface (`Create` with no overwrite); checks run through the same
  supervisor with a bounded inline wait, because the reviewer is a minutes-long exit check; the supervisor owns TERM→KILL
  for both timeout and stop; no event on a check's 75; the versioned fence `berimbau-event/1`.
- **Grafts from candidate 3:** one running card at a time in v1; resumes counted per attempt; the R4 phrasing; tests
  under `PATH=/usr/bin:/bin`; `Setsid` for WSL.
- **Rejected:** `then` fields on fact events (2, 3), because they mix decisions into facts; a supervisor that leads its
  own group and survives TERM (3), because two processes in one group is subtler than separate groups; renaming a
  directory for create-only (2), because `link` gives the same guarantee with a flat version file; a `History` call
  returning bodies (3), because the server doesn't offer it, so `First` hides the diff walk instead.
- **Found during verification, missed by all three:** uppercase ULIDs are redacted by the `EAA…` pattern (C2). Fix:
  lowercase ULIDs plus the encode-time scrub self-check.
- **Interrogate after synthesis** (Fable, Opus, session model; every finding rerun against a throwaway ai-memory 3.2.3):
  C1 and C2 confirmed; nine findings changed the design, recorded above as the interrogate notes on C1, C2 and C5, plus
  C7, C8 and the machine-name rule. Dropped: custom `[sanitize].extra_patterns` could corrupt hex values, but it
  needs an operator config change (the user's server ships `extra_patterns = []`).

## 12. Where the implementation refined this design

Each item is in the code with a test; the code is the reference where this list and §6–§7 differ.

- **Group-kill guard (§6.3).** `Proc` records the agent's own start token, and `proc.KillGroup` signals `-pgid` only
  when the group is alive and the pgid is free or still held by that same leader. The guard as first written refused a
  live leader, so it could never clean up after a supervisor killed with `-9`.
- **One supervisor per run dir (§6.2).** `Main` claims `supervisor.lock` with `O_EXCL` before starting the agent, so a
  second supervisor starts nothing. The handshake fd is announced as `BERIMBAU_READY_FD` and set close-on-exec, so the
  agent never inherits it. A failed exec writes `exit.json` (127) and then a `proc.json` with a zero agent.
  `supervise.Signal` waits for `exit.json` before returning.
- **Facts (§7.1).** `Facts.Runs` (by run id) and `Facts.Jobs` (by `JobID{key, phase, entry, index}`) replace the single
  `Run`/`Job`; `RunFacts` carries `LaunchBy`. Actions carry everything their act needs (`RunCheck`, `WaitCheck` and
  `RecordCheck` split the check lifecycle).
- **Decide (§7.2).**
  - A launch counts as lost only after `LaunchBy + 5s`.
  - A live orphan (stopped, moved or cancelled elsewhere) is backstopped.
  - A `Stopped` exit after the deadline is a `timeout`.
  - A check's 75 yields within the tick; a stale 75 reruns.
  - A step missing from the board parks the card with `board_changed`.
  - A failing `when` only skips the entry; only a 76 is recorded.
- **Acts (§7.3).**
  - `run_started`/`resumed` are written by `Adopt` from `proc.json`, so the normal path and crash recovery are one path.
  - `spec.json` is written only by `supervise.Launch`, so a crash before it gives `launch_lost` at once.
  - A lost or interrupted resume carries its resume token forward.
  - Checks get neither `BERIMBAU_FEEDBACK` nor `BERIMBAU_ATTEMPT`.
  - The 16-act cap per card is a warning; the next tick continues.
- **Fold (§4.2).**
  - An exit `check_result` with `for_run = null` counts while `idle/enter` (checks-only steps).
  - Every status change clears `Reason` and `Detail`.
  - A `parked` event whose status is not `awaiting_human` or `failed` is ignored with a warning.
- **CLI.** `tick` exits 0 when it ran or when the lock is held, 1 when a card failed, and 3 when the store is
  unavailable. File I/O errors map to `ErrUnavailable`. Read commands take no lock.
  A `board.toml` that does not load fails only `new`, `move` and `tick`; `status`, `card`, `stop` and `cancel` run
  and warn on stderr.
- **Stale check jobs (§7.2 row 0, §7.3).** `Facts.Jobs` holds every job directory of the card, not only the keys
  Decide reads, so a job the card no longer waits on is stopped and removed by `stop`, `cancel` and `move` here and by
  tick everywhere. This also removes a checks-only step's enter passes once the card leaves the step.
- **Run ownership (§2.1, §7.2).** "Mine" compared machine names, so a second checkout under the same name took a
  fresh claim of the first for its own, found no run directory, called it lost and launched again. The claim's actor
  now carries a checkout id, and "mine" compares that. A store-level guard was rejected: it leaves the identity wrong
  and would have to be rebuilt for the ai-memory store in step 4.
