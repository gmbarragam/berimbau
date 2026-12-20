package engine

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// Facts are what tick read from this checkout's run directories for one card, right
// before Decide.
type Facts struct {
	Now  time.Time
	Mono proc.Instant        // the monotonic clock at Now: launch deadlines are judged by it, not by Now
	Runs map[string]RunFacts // by run id: the Active run and every Open run of this checkout
	// Strays are the run directories of this checkout whose run is not Open and has no
	// exit: its claim was launched here, then the fold refused it (the card changed
	// after the tick decided). Only those with a live supervisor are kept.
	Strays map[string]RunFacts
	Jobs   map[JobID]RunFacts // every check job directory of the card in this checkout
	// Workspace is the directory the workspace hook prepared for the card in this
	// checkout, "" when none was. A recorded directory that is not there counts as
	// none (the fact reader checks), except for an ended card, which keeps it to release.
	Workspace string
	// RepoGone is why the card's repository is not on this checkout's board, "" when it
	// is. Such a card starts no job.
	RepoGone string
}

// RunFacts describe one run or check-job directory. A directory that does not exist
// reads as the zero RunFacts.
type RunFacts struct {
	LaunchBy        stamp.Wall     // spec.json's; zero without spec.json, so no supervisor can start
	LaunchByMono    proc.Instant   // spec.json's; zero in a spec.json that predates it, then LaunchBy and Facts.Now decide
	Proc            *contract.Proc // proc.json
	Exit            *contract.Exit // exit.json
	SupervisorAlive bool           // read before exit.json
	Models          []event.Usage  // an exited check job's usage.json rows (checkUsage); nil for a run
}

// fits reports whether units more fit in this board's cap and, when the machine has a
// limit, in the room the other boards leave. Elsewhere is not part of SlotsTaken: that
// is also compared with the board's own cap.
func (env Env) fits(units int) bool {
	return env.SlotsTaken+units <= env.WIP &&
		(env.MachineWIP == 0 || env.SlotsTaken+env.Elsewhere+units <= env.MachineWIP)
}

// mayStart reports whether a card of units may start something now. A card of 0 units
// takes no room, so neither a cap, even one already passed, nor a reservation holds it.
func (env Env) mayStart(units int) bool {
	return units == 0 || !env.Reserved && env.fits(units)
}

// Env is the tick around the card.
type Env struct {
	Checkout string // a run is this tick's to act on when its claim came from here
	// SlotsTaken is how many of this checkout's WIP weight units other cards take
	// ahead of this one: the weight of every other running card (runsHere), and of
	// every other checking card (isChecking), except that a checking card counts only
	// the checking cards older than itself, so that more of them than fit still go one
	// by one.
	SlotsTaken int
	WIP        int // how many units there are: this board's cap
	// Elsewhere is the units the other registered boards of this machine use, and
	// MachineWIP the machine's capacity; 0 means no machine limit.
	Elsewhere  int
	MachineWIP int
	// Reserved: an older card reserves the room, so this one may not start anything.
	// Without it, a stream of light cards that fit would keep a heavy one out for
	// ever. Work already under way is never held: a checking card held back would
	// keep its units, and the reserver would never fit.
	Reserved bool
	Launched map[JobID]bool // the card's check jobs this tick started: a 75 from one waits for the next tick
	// LaunchedRuns: the card's agent runs this tick started: a 75 from one waits for the next tick.
	LaunchedRuns map[string]bool
	Workspaces   bool          // the board has a workspace hook: each card's jobs run in a directory of its own
	InlineLeft   time.Duration // what this tick may still spend waiting for checks
	KillGrace    time.Duration
	Flow         FlowFacts
	Paused       bool // the board is paused: no new run starts (rows 11 and 14)
	// NotBefore is the reset the card's limited run waits for, and Now the time, both
	// Unix seconds (usageWait); 0 without a wait.
	NotBefore, Now int64
}

type CheckPhase string

const (
	EnterCheck CheckPhase = "enter"
	WhenCheck  CheckPhase = "when"
	ExitCheck  CheckPhase = "exit"
)

// JobID names a check job: runs/<card>/jobs/<Key>/<Phase>-<Entry>-<Index>/. The key
// keeps one launch's result from leaking into another's. The directory goes after a
// 75 or once the result is an event, so the next attempt runs the check again; a job
// whose supervisor died runs again too, since checks are idempotent by contract.
type JobID struct {
	Key   string // the claim slot for enter and when; the judged run for exit (the slot in a checks-only step)
	Phase CheckPhase
	Entry int // the agent entry of a when check, else 0
	Index int // the check's index in its list
}

// Reasons Decide parks a card with.
const (
	ReasonAttemptsExhausted = "attempts_exhausted"
	ReasonResumesExhausted  = "resumes_exhausted"
	ReasonNoAgentMatched    = "no_agent_matched"
	ReasonGate              = state.ReasonGate
	ReasonBoardChanged      = "board_changed"
	ReasonWorkspaceFailed   = "workspace_failed"
	ReasonRunFileRefused    = "run_file_refused"
	ReasonTooHeavy          = "too_heavy"
	ReasonNotYetRepeated    = "not_yet_repeated"
)

// Action is what tick does next for a card. Nothing, NoRoom, Yield and Hold end the
// card's turn.
type Action interface{ action() }

type Nothing struct{}

// NoRoom: the card would start a check or an agent, and row 14 holds it back. Short
// says that its step's weight does not fit; otherwise it fits and an older card's
// reservation holds it.
type NoRoom struct{ Short bool }

// Yield: a check job is still running past the inline budget, or a job or agent run
// this tick started said 75.
type Yield struct{}

// CloseOrphan ends an Open run that is no longer Active: kill what is left of Proc's
// group under the guard, then run_ended{Outcome}, with Exit when the run left one.
type CloseOrphan struct {
	Run     state.Run
	Outcome string        // stopped | cancelled | superseded
	Proc    contract.Proc // zero when the run never started
	Exit    *contract.Exit
}

// DropJob stops a check job the card no longer waits on, through its supervisor, and
// removes its directory. It writes no event, so the job's result is never recorded.
type DropJob struct {
	Job  JobID
	Proc contract.Proc // zero when the job never started
}

// Adopt records a launch whose proc.json exists: run_started, or resumed when
// Run.ResumeOf is set.
type Adopt struct {
	Run  state.Run
	Proc contract.Proc
}

// LoseLaunch records a claimed run that never started and now never can:
// interrupted{launch_lost}.
type LoseLaunch struct{ Run state.Run }

// Finish records run_ended{Outcome} from Exit and the run's meta.json.
type Finish struct {
	Run     state.Run
	Outcome string // done | not_yet | needs_human | failed | timeout | stopped
	Exit    contract.Exit
}

// Interrupt handles a supervisor that died without exit.json: kill what is left of
// Proc's group under the guard, then interrupted{supervisor_dead} with meta.json's
// resume token.
type Interrupt struct {
	Run  state.Run
	Proc contract.Proc
}

// Backstop signals a supervisor that should have ended its run by now.
type Backstop struct {
	Run  state.Run
	Proc contract.Proc
}

// RunCheck starts a check job from scratch: kill what is left of Stale's group under
// the guard, remove the job directory, then launch the check.
type RunCheck struct {
	Job       JobID
	Check     board.CheckRef
	Timeout   time.Duration
	Run       *state.Run     // BERIMBAU_RUN_ID and BERIMBAU_RUN_DIR: the card's LastRun
	Stale     *contract.Proc // the proc.json a dead job left
	Workspace string         // the job's working directory; "" is the project
}

// PrepareWorkspace runs `<hook> prepare <card>` and records the directory it prints
// for the card in this checkout, or parks the card workspace_failed.
type PrepareWorkspace struct{ Timeout time.Duration }

// ReleaseWorkspace runs `<hook> release <card>` once, for a card that ended, and
// forgets Dir whatever the hook does.
type ReleaseWorkspace struct {
	Dir     string
	Timeout time.Duration
}

// WaitCheck waits up to Max for a running job's exit.json.
type WaitCheck struct {
	Job JobID
	Max time.Duration
}

// RecordCheck writes a finished job's result as check_result. A result other than
// pass first gets its feedback file (recordCheck).
type RecordCheck struct {
	Job    JobID
	ForRun *string // exit checks of an agent run; nil otherwise
	Result event.CheckRun
}

// Land ends the card because an enter or exit check said its work is already delivered
// (exit 77): card_done with the check, whatever steps, checks and gate are left.
type Land struct {
	Job    JobID
	ForRun *string // as in RecordCheck
	Result event.CheckRun
}

// Advance enters the next step: step_entered.
type Advance struct{ To string }

// Done records card_done.
type Done struct{}

// Park records parked{Status, Reason} with Detail as its text.
type Park struct {
	Status state.Status
	Reason string
	Detail string
}

// Launch claims Slot, materializes the run directory, starts the supervisor and
// records run_started, or resumed when ResumeOf is set.
type Launch struct {
	Slot     string
	Entry    int
	Agent    board.AgentEntry
	Attempt  int
	ResumeOf *string
	Resume   string // BERIMBAU_RESUME; "" leaves it unset
	Timeout  time.Duration
	Enter    []event.CheckRun // enter checks that passed for Slot
	When     []event.CheckRun // every when check evaluated while routing
	// Workspace is the agent's working directory; "" is the project.
	Workspace string
}

func (Nothing) action()          {}
func (NoRoom) action()           {}
func (Hold) action()             {}
func (Yield) action()            {}
func (DropJob) action()          {}
func (CloseOrphan) action()      {}
func (Adopt) action()            {}
func (LoseLaunch) action()       {}
func (Finish) action()           {}
func (Interrupt) action()        {}
func (Backstop) action()         {}
func (RunCheck) action()         {}
func (PrepareWorkspace) action() {}
func (ReleaseWorkspace) action() {}
func (WaitCheck) action()        {}
func (RecordCheck) action()      {}
func (Land) action()             {}
func (Advance) action()          {}
func (Done) action()             {}
func (Park) action()             {}
func (Launch) action()           {}

// launchSlack covers a supervisor that passed its LaunchBy check just in time and is
// still writing proc.json.
const launchSlack = 5 * time.Second

// backstopAfter is how far past Deadline plus the kill grace a live supervisor may
// run before tick signals it.
const backstopAfter = 60 * time.Second

// maxStalls is how many not_yet runs in a row, with no new commit, park a card. Such a
// run uses no attempt, so max_attempts does not bound it.
const maxStalls = 3

// Decide is the first matching row, numbered in the comments below (0 to 18, with 13a,
// 13b, H and W). It is pure. It panics on a status or running phase it has no rule for. A
// change to a row that moves a card differently changes Transitions and graph.Follow
// in the same commit.
func Decide(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env) Action {
	a := decide(c, st, lim, f, env)
	// A card whose repository the board lacks parks instead of starting a job, even
	// with a workspace recorded: it never falls back to the default repository.
	switch a.(type) {
	case RunCheck, Launch:
		if f.RepoGone != "" {
			return Park{Status: state.AwaitingHuman, Reason: ReasonWorkspaceFailed, Detail: f.RepoGone}
		}
	}
	if !env.Workspaces {
		return a
	}
	// Row W: with a workspace hook, a job of any row below starts in the card's
	// workspace, and the card's first job here prepares it instead (a recorded
	// directory that is not there counts as none).
	switch a := a.(type) {
	case RunCheck:
		if f.Workspace == "" {
			return PrepareWorkspace{Timeout: lim.CheckTimeout}
		}
		a.Workspace = f.Workspace
		return a
	case Launch:
		if f.Workspace == "" {
			return PrepareWorkspace{Timeout: lim.CheckTimeout}
		}
		a.Workspace = f.Workspace
		return a
	}
	return a
}

func decide(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env) Action {
	// Before every row: a fold that skipped an event may name a job, run or workspace
	// as over when it is not.
	if c.NewerEvent != "" {
		return *HoldFor(c, env)
	}
	// Row 0: drop a check job the card no longer waits on.
	if stale := staleJobs(c, f); len(stale) > 0 {
		return stale[0]
	}
	// Row 1: close (or backstop) a run of this checkout that is no longer Active.
	if a := orphan(c, f, env); a != nil {
		return a
	}
	switch c.Status {
	// Row 2: a closed or parked card does nothing, but an ended one releases its
	// workspace.
	case state.Cancelled, state.Done, state.Failed:
		if f.Workspace != "" {
			return ReleaseWorkspace{Dir: f.Workspace, Timeout: lim.CheckTimeout}
		}
		return Nothing{}
	case state.Stopped, state.AwaitingHuman:
		return Nothing{}
	case state.Running:
		return running(c, st, lim, f, env)
	case state.Interrupted:
		return interrupted(c, st, lim, env)
	case state.Idle:
		return idle(c, st, lim, f, env)
	}
	panic(fmt.Sprintf("engine: Decide has no rule for status %q", c.Status))
}

// life is what became of the process behind a run or job directory.
type life int

const (
	starting life = iota // no proc.json yet, and a supervisor may still start
	alive
	exited
	died // the supervisor is gone without exit.json
	lost // nothing started, and nothing can start now
)

// lifeOf judges a launch by the monotonic clock: the wall clock can step backwards,
// which would let a supervisor start after its launch was declared lost. Only a
// spec.json that predates LaunchByMono is judged by the wall clock.
func lifeOf(rf RunFacts, f Facts) life {
	switch {
	case rf.Exit != nil:
		return exited
	case rf.SupervisorAlive:
		return alive
	case rf.Proc != nil:
		return died
	case rf.LaunchByMono.IsZero():
		if f.Now.After(rf.LaunchBy.WallClock().Add(launchSlack)) {
			return lost
		}
	case rf.LaunchByMono.Add(launchSlack).Reached(f.Mono):
		return lost
	}
	return starting
}

// staleJobs is row 0: every job of f whose key is not checkKey(c), in JobID order. A
// job still starting is left until it is alive or lost, so no check starts after its
// directory is gone.
func staleJobs(c state.Card, f Facts) []DropJob {
	key := checkKey(c)
	var out []DropJob
	for id, jf := range f.Jobs {
		if id.Key == key || lifeOf(jf, f) == starting {
			continue
		}
		var p contract.Proc
		if jf.Proc != nil {
			p = *jf.Proc
		}
		out = append(out, DropJob{Job: id, Proc: p})
	}
	slices.SortFunc(out, func(a, b DropJob) int {
		return cmp.Or(strings.Compare(a.Job.Key, b.Job.Key), strings.Compare(string(a.Job.Phase), string(b.Job.Phase)),
			cmp.Compare(a.Job.Entry, b.Job.Entry), cmp.Compare(a.Job.Index, b.Job.Index))
	})
	return out
}

// checkKey is the key of the jobs c still waits on, "" when it waits on none: the
// next slot while idle, the judged run while running its exit checks.
func checkKey(c state.Card) string {
	switch {
	case c.Status == state.Idle:
		return c.NextSlot()
	case c.Status == state.Running && c.Phase == state.Exit && c.LastRun != nil:
		return c.LastRun.ID
	case c.Status == state.Running && c.Phase == state.Exit:
		return c.NextSlot()
	}
	return ""
}

// runsHere reports whether c is running in this checkout, and so occupies its step's
// weight of the WIP: its run (the active one, else the one its exit checks judge) was
// claimed here. A running card with no run, as in a checks-only step's exit, runs where
// its consent is valid.
func runsHere(c state.Card, checkout string) bool {
	if c.Status != state.Running {
		return false
	}
	r := c.Active
	if r == nil {
		r = c.LastRun
	}
	if r == nil {
		held, _ := c.ConsentFor(checkout)
		return held
	}
	return r.Checkout == checkout
}

// isChecking reports whether c takes its step's weight of this checkout's WIP before its
// agent runs: it is idle, nothing holds it, it has a check job for its next slot, and
// none of those jobs said 75. A 75 is "not now", so it gives the room up: the check may
// be waiting on another card. A paused board starts nothing, so there only a job still in
// flight counts: a finished one would hold the room from the other boards until resume.
func isChecking(c state.Card, jobs map[JobID]RunFacts, env Env) bool {
	if c.Status != state.Idle || HoldFor(c, env) != nil {
		return false
	}
	key, found := c.NextSlot(), false
	for id, j := range jobs {
		if id.Key != key {
			continue
		}
		if j.Exit != nil && j.Exit.Class() == contract.ClassNotYet {
			return false
		}
		if env.Paused && (j.Exit != nil || j.Proc != nil && !j.SupervisorAlive) {
			continue
		}
		found = true
	}
	return found
}

// orphan is row 1, for the first Open run of this checkout that is not Active.
func orphan(c state.Card, f Facts, env Env) Action {
	for _, r := range c.Open {
		if r.Checkout != env.Checkout || c.Active != nil && c.Active.ID == r.ID {
			continue
		}
		rf := f.Runs[r.ID]
		switch lifeOf(rf, f) {
		case exited, died, lost:
			return CloseOrphan{Run: r, Outcome: orphanOutcome(c.Status), Proc: procOf(r, rf), Exit: rf.Exit}
		case alive:
			return Backstop{Run: r, Proc: procOf(r, rf)}
		}
	}
	// A run the fold never knew has no event to close: only its processes are left.
	for _, id := range slices.Sorted(maps.Keys(f.Strays)) {
		rf := f.Strays[id]
		if lifeOf(rf, f) == alive {
			return Backstop{Run: state.Run{ID: id}, Proc: procOf(state.Run{}, rf)}
		}
	}
	return nil
}

func orphanOutcome(s state.Status) string {
	switch s {
	case state.Stopped:
		return "stopped"
	case state.Cancelled:
		return "cancelled"
	}
	return "superseded"
}

// procOf is the run's proc.json or, when the file is gone, what run_started recorded
// of it. That record has no agent start token, so the group-kill guard refuses it and
// only the supervisor can be signalled.
func procOf(r state.Run, rf RunFacts) contract.Proc {
	if rf.Proc != nil {
		return *rf.Proc
	}
	if s := r.Started; s != nil {
		return contract.Proc{Supervisor: s.Supervisor, Agent: event.ProcID{PID: s.PGID}, StartedAt: s.StartedAt, Deadline: s.Deadline}
	}
	return contract.Proc{}
}

func running(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env) Action {
	switch c.Phase {
	case state.Claimed, state.Agent:
		r := c.Active
		if r == nil || r.Checkout != env.Checkout {
			return Nothing{}
		}
		if c.Phase == state.Claimed {
			return claimedRun(*r, f.Runs[r.ID], f)
		}
		return agentRun(*r, f.Runs[r.ID], f, env)
	case state.Exit:
		r := c.LastRun
		// A run's checks run in the checkout that ran it. Once every one passed there is
		// nothing left to run on its tree, so a card that take moved here goes on from here.
		// So does a card a person took here: they took it from the run's checkout, or from
		// one that is gone, and an approval here would else leave it in exit for good.
		if r != nil && r.Checkout != env.Checkout && !passedAndTaken(c, st, env.Checkout) && !takenByPerson(c, st, env.Checkout) {
			return Nothing{}
		}
		if h := held(c, env); h != nil {
			return h
		}
		if st.ID != c.Step {
			return stepGone(c)
		}
		return exitChecks(c, st, lim, f, env, r)
	case state.Enter, state.Held, state.Closed:
		return Nothing{}
	}
	panic(fmt.Sprintf("engine: Decide has no rule for running phase %q", c.Phase))
}

// claimedRun is rows 3 and 4.
func claimedRun(r state.Run, rf RunFacts, f Facts) Action {
	switch {
	case rf.Proc != nil: // row 3: proc.json exists
		return Adopt{Run: r, Proc: *rf.Proc}
	case lifeOf(rf, f) == lost: // row 4: no proc.json and none can come
		return LoseLaunch{Run: r}
	}
	return Nothing{}
}

// agentRun is rows 5 to 8. Row 7 judges the deadline by the monotonic clock only
// (proc.json's DeadlineMono against Facts.Mono), so a step of the wall clock never
// stops a run. A proc.json without deadline_mono, from a supervisor an older binary
// started, gets no backstop; that supervisor's own timer still enforces the timeout.
func agentRun(r state.Run, rf RunFacts, f Facts, env Env) Action {
	switch lifeOf(rf, f) {
	case exited: // row 5: exit.json
		return Finish{Run: r, Outcome: finishOutcome(rf.Proc, *rf.Exit), Exit: *rf.Exit}
	case died, lost: // row 6: the supervisor is gone without exit.json
		return Interrupt{Run: r, Proc: procOf(r, rf)}
	case alive:
		// Row 7: alive well past its deadline.
		if p := rf.Proc; p != nil && !p.DeadlineMono.IsZero() && p.DeadlineMono.Add(env.KillGrace+backstopAfter).Reached(f.Mono) {
			return Backstop{Run: r, Proc: procOf(r, rf)}
		}
	}
	return Nothing{} // row 8: the run goes on
}

// finishOutcome counts a stop that came after the run's deadline (the backstop's
// signal) as the timeout it is. It compares duration_ms, which the supervisor
// measures on the monotonic clock, with proc.json's timeout_ms. Without either (or
// without proc.json) a stop stays a stop: no wall stamps are compared.
func finishOutcome(p *contract.Proc, ex contract.Exit) string {
	if ex.Stopped && p != nil && ex.DurationMs != nil && p.TimeoutMs > 0 && *ex.DurationMs >= p.TimeoutMs {
		return string(contract.ClassTimeout)
	}
	// Only a check can say the work is delivered: from an agent, 77 is a failure.
	if class := ex.Class(); class != contract.ClassLanded {
		return string(class)
	}
	return string(contract.ClassFailed)
}

// held is row H: it guards every row that reads the board.
func held(c state.Card, env Env) Action {
	switch h := HoldFor(c, env); {
	case h == nil:
		return nil
	case h.Reason == HoldTakenElsewhere:
		return Nothing{}
	default:
		return *h
	}
}

// interrupted is rows 11 and 12.
func interrupted(c state.Card, st board.Step, lim board.Resolved, env Env) Action {
	if h := held(c, env); h != nil {
		return h
	}
	if st.ID != c.Step {
		return stepGone(c)
	}
	// Row 12: the resumes are used up. Rows 11 and 12 ignore the WIP.
	// A resume lost before it started counts too, but only once the lost ones outnumber
	// max_resumes: no agent ran in them.
	if c.Resumes >= lim.MaxResumes || c.LostResumes > lim.MaxResumes {
		return Park{Status: state.AwaitingHuman, Reason: ReasonResumesExhausted, Detail: c.Detail}
	}
	// Row 11: resume the run, in the checkout that ran it, unless the board is paused.
	r := c.LastRun
	if r == nil || r.Checkout != env.Checkout {
		return Nothing{}
	}
	if agentGone(st, *r) {
		return Park{Status: state.AwaitingHuman, Reason: ReasonBoardChanged, Detail: noAgent(c.Step, *r)}
	}
	if env.Paused {
		return Nothing{}
	}
	id := r.ID
	return Launch{Slot: c.NextSlot(), Entry: r.Entry, Agent: st.Agents[r.Entry], Attempt: c.Attempts + 1,
		ResumeOf: &id, Resume: r.ResumeToken, Timeout: lim.Timeout}
}

// idle is rows 13 to 18, with 13a and 13b between 13 and 14. Row 14, the gate of a pause and of
// the WIP, holds back only what would start a process: what the card's finished jobs say
// is recorded whatever the pause, the WIP and whoever reserves.
func idle(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env) Action {
	if h := held(c, env); h != nil {
		return h
	}
	if st.ID != c.Step {
		return stepGone(c)
	}
	checksOnly := len(st.Agents) == 0
	// Row 13: no attempt left. A checks-only step with feedback has none either:
	// rerunning an unchanged check is pointless.
	if c.Attempts >= lim.MaxAttempts || checksOnly && c.Feedback != nil {
		return Park{Status: state.Status(lim.OnExhausted), Reason: ReasonAttemptsExhausted, Detail: lastFailure(c)}
	}
	// Row 13a: the agent keeps saying not_yet and committing nothing. A person is asked,
	// whatever on_exhausted says: no attempt failed.
	if c.Stalls >= maxStalls {
		detail := cmp.Or(c.StallSummary, fmt.Sprintf("%d runs said not_yet and the branch head did not move", maxStalls))
		return Park{Status: state.AwaitingHuman, Reason: ReasonNotYetRepeated, Detail: detail}
	}
	// Row 13b: the card could never run here.
	if w := lim.Units(); w > env.WIP || env.MachineWIP > 0 && w > env.MachineWIP {
		held := env.WIP
		if env.MachineWIP > 0 {
			held = min(held, env.MachineWIP)
		}
		return Park{Status: state.AwaitingHuman, Reason: ReasonTooHeavy,
			Detail: fmt.Sprintf("step %s weighs %d, this machine holds %d (wip in config.toml)", c.Step, w, held)}
	}
	a := enterAndRoute(c, st, lim, f, env)
	// Row 14: the pause and WIP gate.
	switch x := a.(type) {
	case RunCheck, Launch:
		if env.Paused {
			// What a dead supervisor left of a check is still killed: it has no deadline.
			if r, ok := x.(RunCheck); ok && r.Stale != nil {
				return DropJob{Job: r.Job, Proc: *r.Stale}
			}
			return NoRoom{} // not Short: the card keeps its waiting age and writes nothing
		}
		if !env.mayStart(lim.Units()) {
			// Short of room, or else it fits and a reservation holds it.
			return NoRoom{Short: !env.fits(lim.Units())}
		}
		// Row 14a: a 75 from a run this tick started waits for the next tick.
		if rerunsThisTick(c, x, env) {
			return Yield{}
		}
	}
	return a
}

// rerunsThisTick: a is a fresh launch of the agent whose last run, started by this
// tick, said not_yet. A resume (an interrupted run) is not that.
func rerunsThisTick(c state.Card, a Action, env Env) bool {
	l, ok := a.(Launch)
	if !ok || l.ResumeOf != nil || c.LastRun == nil || c.LastRun.Ended == nil {
		return false
	}
	return c.LastRun.Ended.Outcome == outcomeNotYet && env.LaunchedRuns[c.LastRun.ID]
}

// enterAndRoute is rows 15 to 18.
func enterAndRoute(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env) Action {
	checksOnly := len(st.Agents) == 0
	slot := c.NextSlot()
	k := checker{f: f, env: env, timeout: lim.CheckTimeout, run: c.LastRun}
	var enter []event.CheckRun
	// Row 15: the next enter check that has not passed for this slot.
	for i, ref := range st.Enter {
		id := JobID{Key: slot, Phase: EnterCheck, Index: i}
		res, a := k.result(id, ref)
		switch {
		case a != nil:
			return a
		case res.Outcome == outcomeLanded:
			return Land{Job: id, Result: res}
		case res.Outcome != outcomePass:
			return RecordCheck{Job: id, Result: res}
		}
		enter = append(enter, res)
	}
	// Row 18: a checks-only step goes to its exit checks (rows 9 and 10).
	if checksOnly {
		return exitChecks(c, st, lim, f, env, nil)
	}
	var when []event.CheckRun
	var misses []string
	// Row 16: route by the when checks; no entry left parks.
	for e, agent := range st.Agents {
		matched := true
		for i, ref := range agent.When {
			id := JobID{Key: slot, Phase: WhenCheck, Entry: e, Index: i}
			res, a := k.result(id, ref)
			switch {
			case a != nil:
				return a
			case res.Outcome == outcomeNeedsHuman:
				return RecordCheck{Job: id, Result: res}
			case res.Outcome == outcomeLanded: // a when check only picks an entry: 77 is a miss
				res.Outcome = outcomeFail
			}
			when = append(when, res)
			if res.Outcome != outcomePass {
				matched = false
				misses = append(misses, fmt.Sprintf("%s: %s exited %d", agent.Name, ref.Check, res.Code))
				break
			}
		}
		if matched { // row 17: routing is decided
			return Launch{Slot: slot, Entry: e, Agent: agent, Attempt: c.Attempts + 1, Timeout: lim.Timeout,
				Enter: enter, When: when}
		}
	}
	return Park{Status: state.AwaitingHuman, Reason: ReasonNoAgentMatched, Detail: strings.Join(misses, "\n")}
}

// exitChecks is rows 9 and 10, for the judged run or, with run nil, a checks-only step.
func exitChecks(c state.Card, st board.Step, lim board.Resolved, f Facts, env Env, run *state.Run) Action {
	key := checkKey(c)
	var forRun *string
	if run != nil {
		id := run.ID
		forRun = &id
	}
	k := checker{f: f, env: env, timeout: lim.CheckTimeout, run: c.LastRun}
	// Row 9: the next exit check that has not passed.
	for i, ref := range st.Exit {
		if slices.Contains(c.ExitPassed, i) {
			continue
		}
		id := JobID{Key: key, Phase: ExitCheck, Index: i}
		res, a := k.result(id, ref)
		if a != nil {
			return a
		}
		if res.Outcome == outcomeLanded {
			return Land{Job: id, ForRun: forRun, Result: res}
		}
		return RecordCheck{Job: id, ForRun: forRun, Result: res}
	}
	// Row 10: all passed. The gate, else the next step, else done.
	switch {
	case st.Gate == "human" && !c.GateApproved:
		return Park{Status: state.AwaitingHuman, Reason: ReasonGate}
	case st.Next != "":
		return Advance{To: st.Next}
	}
	return Done{}
}

// passedAndTaken reports whether every exit check of c's step st passed and checkout
// holds the card's consent.
func passedAndTaken(c state.Card, st board.Step, checkout string) bool {
	for i := range st.Exit {
		if !slices.Contains(c.ExitPassed, i) {
			return false
		}
	}
	taken, _ := c.ConsentFor(checkout)
	return taken && st.ID == c.Step
}

// takenByPerson reports whether a person took the card in checkout (not the engine's auto
// take) after, or before, approving it: the exit checks that approval opened have no
// other checkout to run in once the run's checkout lost the card.
func takenByPerson(c state.Card, st board.Step, checkout string) bool {
	taken, _ := c.ConsentFor(checkout)
	return taken && st.ID == c.Step && c.Consent != nil && !c.Consent.Auto &&
		slices.ContainsFunc(c.Approvals, func(a state.Approval) bool { return a.Step == c.Step })
}

func stepGone(c state.Card) Action {
	return Park{Status: state.AwaitingHuman, Reason: ReasonBoardChanged, Detail: fmt.Sprintf("step %s is not on the board", c.Step)}
}

// lastFailure is what used up the last attempt: the agent's outcome, which the fold
// keeps as Detail until the card moves, else the failing check's output.
func lastFailure(c state.Card) string {
	if c.Detail != "" || c.Feedback == nil {
		return c.Detail
	}
	return c.Feedback.Text
}

const (
	outcomePass       = "pass"
	outcomeFail       = "fail"
	outcomeNeedsHuman = "needs_human"
	outcomeLanded     = "landed"
	outcomeNotYet     = "not_yet" // a run's outcome, as run_ended records it
)

type checker struct {
	f       Facts
	env     Env
	timeout time.Duration
	run     *state.Run
}

// result is a finished job's result, or the action its job needs first.
func (k checker) result(id JobID, ref board.CheckRef) (event.CheckRun, Action) {
	jf := k.f.Jobs[id]
	switch lifeOf(jf, k.f) {
	case exited:
		ex := jf.Exit
		res := event.CheckRun{Check: ref.Check, Index: id.Index, Code: ex.Code, Models: jf.Models}
		if jf.Proc != nil {
			res.Ms = ex.Ms(jf.Proc.StartedAt)
		}
		switch ex.Class() {
		case contract.ClassNotYet:
			if k.env.Launched[id] {
				return res, Yield{}
			}
			return res, k.start(id, ref, nil)
		case contract.ClassDone:
			res.Outcome = outcomePass
		case contract.ClassNeedsHuman:
			res.Outcome = outcomeNeedsHuman
		case contract.ClassLanded:
			res.Outcome = outcomeLanded
		default:
			res.Outcome = outcomeFail
		}
		return res, nil
	case starting, alive:
		if k.env.InlineLeft > 0 {
			return event.CheckRun{}, WaitCheck{Job: id, Max: k.env.InlineLeft}
		}
		return event.CheckRun{}, Yield{}
	}
	return event.CheckRun{}, k.start(id, ref, jf.Proc)
}

func (k checker) start(id JobID, ref board.CheckRef, stale *contract.Proc) Action {
	return RunCheck{Job: id, Check: ref, Timeout: k.timeout, Run: k.run, Stale: stale}
}
