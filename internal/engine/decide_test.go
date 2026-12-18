package engine_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

const (
	me     = "0123456789abcdef" // this checkout
	other  = "fedcba9876543210" // another checkout under the same machine name
	cardID = "01kc0aaaaaaaaaaaaaaaaaaaaa"
	epoch  = "01kc0bbbbbbbbbbbbbbbbbbbbb"
	runA   = "01kc0ccccccccccccccccccccc"
	runB   = "01kc0ddddddddddddddddddddd"
	takeID = "01kc0bbbbbbbbbbbbbbbbbbbbc"
)

var (
	now    = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	limits = board.Resolved{MaxAttempts: 3, MaxResumes: 2, Timeout: 30 * time.Minute, CheckTimeout: 15 * time.Minute,
		OnExhausted: "awaiting_human", Weight: 1}
	treeA, treeB = strings.Repeat("a", 40), strings.Repeat("b", 40)
	active       = &state.FlowVersion{Event: epoch, Tree: treeA, Commit: strings.Repeat("c", 40), By: "github:ana"}
	// machine is a checkout whose flow is the board's active one.
	machine = engine.Env{Checkout: me, WIP: 1, InlineLeft: 20 * time.Second, KillGrace: 10 * time.Second,
		Flow: engine.FlowFacts{Active: active, Local: flow.Local{Tree: treeA, Commit: active.Commit}, Engine: "0.1.0"}}

	routed = board.Step{ID: "fix",
		Agents: []board.AgentEntry{
			{Name: "fixer-ui", When: []board.CheckRef{{Check: "touches-frontend"}}},
			{Name: "fixer", Params: map[string]any{"lang": "go"}},
		},
		Enter: []board.CheckRef{{Check: "pr-exists"}},
		Exit:  []board.CheckRef{{Check: "review"}, {Check: "tests"}},
		Gate:  "none", Next: "validate"}
	checksOnly = board.Step{ID: "fix", Enter: []board.CheckRef{{Check: "pr-exists"}}, Exit: []board.CheckRef{{Check: "lint"}},
		Gate: "none", Next: "ship"}

	supervisor = event.ProcID{PID: 4100, Start: "boot:100"}
	agentProc  = event.ProcID{PID: 4101, Start: "boot:101"}
	proc0      = contract.Proc{Supervisor: supervisor, Agent: agentProc, StartedAt: stamp.Of(now.Add(-2 * time.Minute)),
		Deadline: stamp.Of(now.Add(28 * time.Minute)), DeadlineMono: monoNow.Add(28 * time.Minute), TimeoutMs: 30 * 60 * 1000}
)

func slot(n int) string { return fmt.Sprintf("%s-%d", epoch, n) }

// card is taken by this checkout, on the active flow.
func card(s state.Status, p state.Phase) state.Card {
	return state.Card{ID: cardID, Step: "fix", Status: s, Phase: p, Head: epoch, Epoch: epoch,
		Consent: &state.Consent{Event: takeID, By: "github:ana", Machine: "laptop", Checkout: me, Scope: "card", Epoch: epoch},
		FlowPin: treeA}
}

func run(id, checkout string) state.Run {
	return state.Run{ID: id, Agent: "fixer", Machine: "laptop", Checkout: checkout, Slot: slot(1), Entry: 1, Attempt: 1, ClaimedAt: stamp.Of(now.Add(-3 * time.Minute))}
}

func started(r state.Run) state.Run {
	r.Started = &event.RunStartedData{Agent: r.Agent, Attempt: r.Attempt, Supervisor: supervisor, PGID: agentProc.PID,
		StartedAt: proc0.StartedAt, Deadline: proc0.Deadline}
	return r
}

func ended(r state.Run, outcome string) state.Run {
	r = started(r)
	r.Ended = &event.RunEndedData{Outcome: outcome, Agent: r.Agent, Attempt: r.Attempt}
	return r
}

func deadline(r state.Run, d time.Time) state.Run {
	s := *r.Started
	s.Deadline = stamp.Of(d)
	r.Started = &s
	return r
}

func withActive(c state.Card, r state.Run) state.Card {
	c.Launches++
	c.Active = &r
	c.Open = append(c.Open, r)
	return c
}

func withOrphan(c state.Card, r state.Run) state.Card {
	c.Open = append(c.Open, r)
	return c
}

func claimedCard(r state.Run) state.Card { return withActive(card(state.Running, state.Claimed), r) }
func agentCard(r state.Run) state.Card   { return withActive(card(state.Running, state.Agent), r) }

func exitCard(r state.Run, passed ...int) state.Card {
	c := card(state.Running, state.Exit)
	c.Launches = 1
	last := ended(r, "done")
	c.LastRun, c.ExitPassed = &last, passed
	return c
}

func interruptedCard(r state.Run, resumes int) state.Card {
	c := card(state.Interrupted, state.Enter)
	c.Launches, c.Attempts, c.Resumes = 1, 0, resumes
	last := started(r)
	last.ResumeToken = "t1"
	c.LastRun = &last
	return c
}

func idleCard() state.Card { return card(state.Idle, state.Enter) }

// afterFailures is an idle card whose last `n` runs each used an attempt.
func afterFailures(n int) state.Card {
	c := idleCard()
	c.Launches, c.Attempts = n, n
	last := ended(run(runA, me), "failed")
	c.LastRun, c.Detail = &last, "failed"
	return c
}

func exitWith(code int) contract.Exit {
	return contract.Exit{Code: code, EndedAt: stamp.Of(now.Add(-time.Second))}
}

func exited(ex contract.Exit) engine.RunFacts {
	p := proc0
	return engine.RunFacts{LaunchBy: stamp.Of(now.Add(-150 * time.Second)), Proc: &p, Exit: &ex}
}

func alive() engine.RunFacts {
	p := proc0
	return engine.RunFacts{LaunchBy: stamp.Of(now.Add(-150 * time.Second)), Proc: &p, SupervisorAlive: true}
}

func dead() engine.RunFacts {
	p := proc0
	return engine.RunFacts{LaunchBy: stamp.Of(now.Add(-150 * time.Second)), Proc: &p}
}

func launchBy(t time.Time) engine.RunFacts { return engine.RunFacts{LaunchBy: stamp.Of(t)} }

func enterJob(n, i int) engine.JobID {
	return engine.JobID{Key: slot(n), Phase: engine.EnterCheck, Index: i}
}

func whenJob(n, entry, i int) engine.JobID {
	return engine.JobID{Key: slot(n), Phase: engine.WhenCheck, Entry: entry, Index: i}
}

func exitJob(key string, i int) engine.JobID {
	return engine.JobID{Key: key, Phase: engine.ExitCheck, Index: i}
}

const jobMs = 119000

func result(check string, i int, outcome string, code int) event.CheckRun {
	return event.CheckRun{Check: check, Index: i, Outcome: outcome, Code: code, Ms: jobMs}
}

func pass(check string, i int) event.CheckRun { return result(check, i, "pass", 0) }

func ptr[T any](v T) *T { return &v }

// in is one Decide call.
type in struct {
	card  state.Card
	step  board.Step
	lim   board.Resolved
	facts engine.Facts
	env   engine.Env
}

func at(c state.Card) in {
	return in{card: c, step: routed, lim: limits, env: machine,
		facts: engine.Facts{Now: now, Mono: monoNow, Runs: map[string]engine.RunFacts{}, Jobs: map[engine.JobID]engine.RunFacts{}}}
}

func (x in) inStep(st board.Step) in { x.step = st; return x }

func (x in) run(id string, rf engine.RunFacts) in {
	x.facts.Runs = maps.Clone(x.facts.Runs)
	x.facts.Runs[id] = rf
	return x
}

func (x in) job(id engine.JobID, rf engine.RunFacts) in {
	x.facts.Jobs = maps.Clone(x.facts.Jobs)
	x.facts.Jobs[id] = rf
	return x
}

func (x in) with(f func(*in)) in { f(&x); return x }

// launched marks jobs as started by this tick.
func launched(jobs ...engine.JobID) func(*in) {
	return func(x *in) {
		x.env.Launched = map[engine.JobID]bool{}
		for _, j := range jobs {
			x.env.Launched[j] = true
		}
	}
}

type row struct {
	name string
	in   in
	want engine.Action
}

func decide(t *testing.T, rows []row) {
	t.Helper()
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got := engine.Decide(r.in.card, r.in.step, r.in.lim, r.in.facts, r.in.env)
			if !reflect.DeepEqual(got, r.want) {
				t.Errorf("\ngot  %s\nwant %s", show(got), show(r.want))
			}
			checkEdge(t, r.in, got)
		})
	}
}

func show(a engine.Action) string {
	b, _ := json.Marshal(a)
	return fmt.Sprintf("%T %s", a, b)
}

// held is c after a person's stop: the runs and checks it had stay as they were.
func held(c state.Card, s state.Status, p state.Phase) state.Card {
	c.Status, c.Phase = s, p
	return c
}

func TestRow00StaleJobs(t *testing.T) {
	a := run(runA, me)
	judging := exitCard(a)
	stopped := held(judging, state.Stopped, state.Held)
	drop := func(id engine.JobID) engine.DropJob { return engine.DropJob{Job: id, Proc: proc0} }
	decide(t, []row{
		{"a stopped card's exit check", at(stopped).job(exitJob(runA, 0), alive()), drop(exitJob(runA, 0))},
		{"a cancelled card's exit check", at(held(judging, state.Cancelled, state.Closed)).job(exitJob(runA, 0), alive()),
			drop(exitJob(runA, 0))},
		{"a moved card's exit check, from the run before the move", at(idleCard()).job(exitJob(runA, 0), alive()),
			drop(exitJob(runA, 0))},
		{"a card waiting on a person keeps no job", at(held(idleCard(), state.AwaitingHuman, state.Held)).job(enterJob(1, 0), exited(exitWith(0))),
			drop(enterJob(1, 0))},
		{"an exit check of an earlier run", at(judging).job(exitJob(runB, 0), exited(exitWith(0))), drop(exitJob(runB, 0))},
		{"an enter pass of an earlier slot", at(afterFailures(1)).job(enterJob(1, 0), exited(exitWith(0))), drop(enterJob(1, 0))},
		{"the claimed slot's passes once the run started", at(agentCard(started(a))).job(enterJob(1, 0), exited(exitWith(0))),
			drop(enterJob(1, 0))},
		{"a job whose supervisor died", at(stopped).job(exitJob(runA, 0), dead()), drop(exitJob(runA, 0))},
		{"a job that never started", at(stopped).job(exitJob(runA, 0), launchBy(now.Add(-10*time.Second))),
			engine.DropJob{Job: exitJob(runA, 0)}},
		{"the first stale job in key, phase, entry, index order",
			at(stopped).job(exitJob(runA, 1), alive()).job(exitJob(runA, 0), dead()).job(enterJob(1, 0), exited(exitWith(0))),
			drop(enterJob(1, 0))},
		{"row 0 before row 1", at(withOrphan(stopped, started(run(runB, me)))).run(runB, exited(exitWith(0))).job(exitJob(runA, 0), alive()),
			drop(exitJob(runA, 0))},
		{"near miss: a stale job still starting falls to row 2", at(stopped).job(exitJob(runA, 0), launchBy(now.Add(20*time.Second))),
			engine.Nothing{}},
		{"near miss: the judged run's exit check falls to row 9", at(judging).job(exitJob(runA, 0), alive()),
			engine.WaitCheck{Job: exitJob(runA, 0), Max: machine.InlineLeft}},
		{"near miss: the next slot's enter check falls to row 15", at(idleCard()).job(enterJob(1, 0), alive()),
			engine.WaitCheck{Job: enterJob(1, 0), Max: machine.InlineLeft}},
		{"near miss: a checks-only step's exit check under the slot falls to row 18",
			at(idleCard()).inStep(checksOnly).job(enterJob(1, 0), exited(exitWith(0))).job(exitJob(slot(1), 0), alive()),
			engine.WaitCheck{Job: exitJob(slot(1), 0), Max: machine.InlineLeft}},
	})
}

func TestRow01CloseOrphan(t *testing.T) {
	a := started(run(runA, me))
	claimedOnly := run(runA, me)
	stoppedExit := contract.Exit{Code: 143, Signal: "term", Stopped: true, EndedAt: stamp.Of(now.Add(-time.Second))}
	moved := withOrphan(idleCard(), claimedOnly)
	decide(t, []row{
		{"a stopped run left exit.json", at(withOrphan(card(state.Stopped, state.Held), a)).run(runA, exited(stoppedExit)),
			engine.CloseOrphan{Run: a, Outcome: "stopped", Proc: proc0, Exit: &stoppedExit}},
		{"a cancelled run's supervisor died", at(withOrphan(card(state.Cancelled, state.Closed), a)).run(runA, dead()),
			engine.CloseOrphan{Run: a, Outcome: "cancelled", Proc: proc0}},
		{"a moved claim never started and its LaunchBy passed", at(moved).run(runA, launchBy(now.Add(-10*time.Second))),
			engine.CloseOrphan{Run: claimedOnly, Outcome: "superseded"}},
		{"a stale claim has no run directory at all", at(moved),
			engine.CloseOrphan{Run: claimedOnly, Outcome: "superseded"}},
		{"a started run whose directory is gone", at(withOrphan(idleCard(), a)),
			engine.CloseOrphan{Run: a, Outcome: "superseded", Proc: contract.Proc{Supervisor: supervisor,
				Agent: event.ProcID{PID: agentProc.PID}, StartedAt: proc0.StartedAt, Deadline: proc0.Deadline}}},
		{"a stopped run still running is signalled again", at(withOrphan(card(state.Stopped, state.Held), a)).run(runA, alive()),
			engine.Backstop{Run: a, Proc: proc0}},
		{"near miss: another checkout's orphan falls to row 2",
			at(withOrphan(card(state.Stopped, state.Held), started(run(runA, other)))).run(runA, exited(stoppedExit)),
			engine.Nothing{}},
		{"near miss: a launch that may still start falls to row 15", at(moved).run(runA, launchBy(now.Add(-2*time.Second))),
			engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}},
		{"near miss: the Active run is no orphan and falls to row 5", at(agentCard(a)).run(runA, exited(exitWith(0))),
			engine.Finish{Run: a, Outcome: "done", Exit: exitWith(0)}},
	})
}

func TestRow02HeldAndClosedCardsWait(t *testing.T) {
	tampered := withActive(card(state.AwaitingHuman, state.Held), started(run(runA, me)))
	tampered.Reason = state.ReasonLogTampered
	rows := []row{
		{"awaiting_human with log_tampered and a finished run", at(tampered).run(runA, exited(exitWith(0))), engine.Nothing{}},
		{"near miss: interrupted falls to row 11", at(interruptedCard(run(runA, me), 0)),
			engine.Launch{Slot: slot(2), Entry: 1, Agent: routed.Agents[1], Attempt: 1, ResumeOf: ptr(runA), Resume: "t1",
				Timeout: limits.Timeout}},
	}
	for _, sp := range []struct {
		s state.Status
		p state.Phase
	}{{state.Cancelled, state.Closed}, {state.Done, state.Closed}, {state.Failed, state.Held},
		{state.Stopped, state.Held}, {state.AwaitingHuman, state.Held}} {
		rows = append(rows, row{string(sp.s), at(card(sp.s, sp.p)), engine.Nothing{}})
	}
	decide(t, rows)
}

func TestRow03Adopt(t *testing.T) {
	a := run(runA, me)
	execFailed := proc0
	execFailed.Agent = event.ProcID{}
	decide(t, []row{
		{"proc.json, supervisor alive", at(claimedCard(a)).run(runA, alive()), engine.Adopt{Run: a, Proc: proc0}},
		{"proc.json, run already over", at(claimedCard(a)).run(runA, exited(exitWith(1))), engine.Adopt{Run: a, Proc: proc0}},
		{"proc.json of an exec failure", at(claimedCard(a)).run(runA, engine.RunFacts{Proc: &execFailed, Exit: ptr(exitWith(127))}),
			engine.Adopt{Run: a, Proc: execFailed}},
		{"another checkout's claim", at(claimedCard(run(runA, other))).run(runA, alive()), engine.Nothing{}},
		{"near miss: no proc.json after LaunchBy falls to row 4", at(claimedCard(a)).run(runA, launchBy(now.Add(-10*time.Second))),
			engine.LoseLaunch{Run: a}},
	})
}

func TestRow04LoseLaunch(t *testing.T) {
	a := run(runA, me)
	decide(t, []row{
		{"LaunchBy passed", at(claimedCard(a)).run(runA, launchBy(now.Add(-10*time.Second))), engine.LoseLaunch{Run: a}},
		{"crashed before spec.json", at(claimedCard(a)), engine.LoseLaunch{Run: a}},
		{"near miss: before LaunchBy", at(claimedCard(a)).run(runA, launchBy(now.Add(20*time.Second))), engine.Nothing{}},
		{"near miss: a late supervisor may still be writing proc.json", at(claimedCard(a)).run(runA, launchBy(now.Add(-2*time.Second))),
			engine.Nothing{}},
	})
}

func TestRow05Finish(t *testing.T) {
	a := started(run(runA, me))
	timedOut := contract.Exit{Code: 143, Signal: "term", TimedOut: true, EndedAt: proc0.Deadline.Add(time.Second)}
	stoppedEarly := contract.Exit{Code: 143, Signal: "term", Stopped: true, EndedAt: stamp.Of(now.Add(-time.Second))}
	overdue := deadline(a, now.Add(-5*time.Minute))
	timeout := proc0.Deadline.WallClock().Sub(proc0.StartedAt.WallClock()).Milliseconds()
	// The supervisor's two wall reads disagree with its monotonic duration.
	steppedBack := contract.Exit{Code: 143, Signal: "term", Stopped: true, DurationMs: ptr(timeout + 60_000),
		EndedAt: proc0.Deadline.Add(-time.Minute)}
	steppedForward := contract.Exit{Code: 143, Signal: "term", Stopped: true, DurationMs: ptr(timeout - 1),
		EndedAt: proc0.Deadline.Add(time.Minute)}
	onTheDot := contract.Exit{Code: 143, Signal: "term", Stopped: true, DurationMs: ptr(timeout), EndedAt: proc0.Deadline}
	ownLateExit := contract.Exit{Code: 0, DurationMs: ptr(timeout + 60_000), EndedAt: proc0.Deadline.Add(time.Second)}
	rows := []row{
		{"exited on its own after its deadline", at(agentCard(a)).run(runA, exited(ownLateExit)),
			engine.Finish{Run: a, Outcome: "done", Exit: ownLateExit}},
		{"backstopped, wall clock stepped back", at(agentCard(a)).run(runA, exited(steppedBack)),
			engine.Finish{Run: a, Outcome: "timeout", Exit: steppedBack}},
		{"stopped by hand, wall clock stepped forward", at(agentCard(a)).run(runA, exited(steppedForward)),
			engine.Finish{Run: a, Outcome: "stopped", Exit: steppedForward}},
		{"stopped exactly at the timeout", at(agentCard(a)).run(runA, exited(onTheDot)),
			engine.Finish{Run: a, Outcome: "timeout", Exit: onTheDot}},
		{"timed out", at(agentCard(a)).run(runA, exited(timedOut)), engine.Finish{Run: a, Outcome: "timeout", Exit: timedOut}},
		{"stopped by hand before its deadline", at(agentCard(a)).run(runA, exited(stoppedEarly)),
			engine.Finish{Run: a, Outcome: "stopped", Exit: stoppedEarly}},
		{"stopped with no duration_ms stays stopped, however late the wall clock says", at(agentCard(overdue)).run(runA, exited(stoppedEarly)),
			engine.Finish{Run: overdue, Outcome: "stopped", Exit: stoppedEarly}},
		{"another checkout's run", at(agentCard(started(run(runA, other)))).run(runA, exited(exitWith(0))), engine.Nothing{}},
		{"near miss: dead without exit.json falls to row 6", at(agentCard(a)).run(runA, dead()),
			engine.Interrupt{Run: a, Proc: proc0}},
	}
	for code, outcome := range map[int]string{0: "done", 75: "not_yet", 76: "needs_human", 1: "failed", 127: "failed"} {
		rows = append(rows, row{fmt.Sprintf("exit %d", code), at(agentCard(a)).run(runA, exited(exitWith(code))),
			engine.Finish{Run: a, Outcome: outcome, Exit: exitWith(code)}})
	}
	decide(t, rows)
}

func TestRow06Interrupt(t *testing.T) {
	a := started(run(runA, me))
	decide(t, []row{
		{"supervisor dead, no exit.json", at(agentCard(a)).run(runA, dead()), engine.Interrupt{Run: a, Proc: proc0}},
		{"run directory gone: the run_started record stands in for proc.json", at(agentCard(a)),
			engine.Interrupt{Run: a, Proc: contract.Proc{Supervisor: supervisor, Agent: event.ProcID{PID: agentProc.PID},
				StartedAt: proc0.StartedAt, Deadline: proc0.Deadline}}},
		{"near miss: alive falls to row 8", at(agentCard(a)).run(runA, alive()), engine.Nothing{}},
	})
}

func TestRow07Backstop(t *testing.T) {
	limit := machine.KillGrace + 60*time.Second
	a := started(run(runA, me))
	decide(t, []row{
		{"alive past deadline, kill grace and a minute", at(agentCard(a)).run(runA, aliveWithDeadline(monoNow.Add(-limit-time.Second))),
			engine.Backstop{Run: a, Proc: procWithDeadline(monoNow.Add(-limit - time.Second))}},
		{"near miss: just before the limit falls to row 8", at(agentCard(a)).run(runA, aliveWithDeadline(monoNow.Add(-limit+time.Second))), engine.Nothing{}},
		{"near miss: no deadline falls to row 8", at(agentCard(a)).run(runA, aliveWithDeadline(proc.Instant{})), engine.Nothing{}},
	})
}

func TestRow08RunningAgentWaits(t *testing.T) {
	a := run(runA, me)
	decide(t, []row{
		{"alive within its deadline", at(agentCard(started(a))).run(runA, alive()), engine.Nothing{}},
		{"near miss: once ended and folded to phase exit, row 9", at(exitCard(a)),
			engine.RunCheck{Job: exitJob(runA, 0), Check: routed.Exit[0], Timeout: limits.CheckTimeout, Run: ptr(ended(a, "done"))}},
	})
}

func TestRow09ExitChecks(t *testing.T) {
	a := run(runA, me)
	last := ptr(ended(a, "done"))
	review := routed.Exit[0]
	start := func(i int) engine.RunCheck {
		return engine.RunCheck{Job: exitJob(runA, i), Check: routed.Exit[i], Timeout: limits.CheckTimeout, Run: last}
	}
	record := func(res event.CheckRun) engine.RecordCheck {
		return engine.RecordCheck{Job: exitJob(runA, 0), ForRun: ptr(runA), Result: res}
	}
	timedOut := contract.Exit{Code: 143, Signal: "term", TimedOut: true, EndedAt: stamp.Of(now.Add(-time.Second))}
	staleRun := withStale(start(0), proc0)
	decide(t, []row{
		{"no job yet", at(exitCard(a)), start(0)},
		{"the first check passed: the next one", at(exitCard(a, 0)), start(1)},
		{"job starting", at(exitCard(a)).job(exitJob(runA, 0), launchBy(now.Add(20*time.Second))),
			engine.WaitCheck{Job: exitJob(runA, 0), Max: machine.InlineLeft}},
		{"job running with inline budget left", at(exitCard(a)).job(exitJob(runA, 0), alive()),
			engine.WaitCheck{Job: exitJob(runA, 0), Max: machine.InlineLeft}},
		{"job running, inline budget spent", at(exitCard(a)).job(exitJob(runA, 0), alive()).with(func(x *in) { x.env.InlineLeft = 0 }),
			engine.Yield{}},
		{"pass", at(exitCard(a)).job(exitJob(runA, 0), exited(exitWith(0))), record(pass(review.Check, 0))},
		{"fail", at(exitCard(a)).job(exitJob(runA, 0), exited(exitWith(1))), record(result(review.Check, 0, "fail", 1))},
		{"76", at(exitCard(a)).job(exitJob(runA, 0), exited(exitWith(76))), record(result(review.Check, 0, "needs_human", 76))},
		{"timed out", at(exitCard(a)).job(exitJob(runA, 0), exited(timedOut)), record(result(review.Check, 0, "fail", 143))},
		{"75 from a job this tick started", at(exitCard(a)).job(exitJob(runA, 0), exited(exitWith(75))).with(launched(exitJob(runA, 0))),
			engine.Yield{}},
		{"75 from a job an earlier tick started runs again", at(exitCard(a)).job(exitJob(runA, 0), exited(exitWith(75))), start(0)},
		{"supervisor died: start over", at(exitCard(a)).job(exitJob(runA, 0), dead()), staleRun},
		{"launch lost: start over", at(exitCard(a)).job(exitJob(runA, 0), launchBy(now.Add(-10*time.Second))), start(0)},
		{"another checkout's run", at(exitCard(run(runA, other))), engine.Nothing{}},
		{"near miss: all passed falls to row 10", at(exitCard(a, 0, 1)), engine.Advance{To: "validate"}},
		// take moved the card here after another checkout ran it: nothing is left to run there.
		{"another checkout's run, all passed, taken here", at(exitCard(run(runA, other), 0, 1)), engine.Advance{To: "validate"}},
		{"another checkout's run, all passed, not taken here", at(exitCard(run(runA, other), 0, 1)).with(func(x *in) {
			x.env.Checkout = "a third checkout"
		}), engine.Nothing{}},
	})
}

func withStale(rc engine.RunCheck, p contract.Proc) engine.RunCheck {
	rc.Stale = &p
	return rc
}

// TestOkOnNeedsHumanRunsEveryExitCheck: the card an `ok` on an agent's needs_human leaves
// in the exit phase carries no pass from an earlier run (the fold clears it at the claim),
// so Decide starts at exit check 0 and, once it passes, goes on to check 1.
func TestOkOnNeedsHumanRunsEveryExitCheck(t *testing.T) {
	a := run(runA, me)
	decide(t, []row{
		{"no check passed for this run: check 0 first", at(exitCard(a)),
			engine.RunCheck{Job: exitJob(runA, 0), Check: routed.Exit[0], Timeout: limits.CheckTimeout, Run: ptr(ended(a, "done"))}},
		{"check 0 passed for this run: check 1 next", at(exitCard(a, 0)),
			engine.RunCheck{Job: exitJob(runA, 1), Check: routed.Exit[1], Timeout: limits.CheckTimeout, Run: ptr(ended(a, "done"))}},
	})
}

func TestRow10AfterExitChecks(t *testing.T) {
	a := run(runA, me)
	gated, last, gatedLast, gatedChecks := routed, routed, routed, checksOnly
	gated.Gate, gatedLast.Gate, gatedChecks.Gate = "human", "human", "human"
	last.Next, gatedLast.Next = "", ""
	approved := func(c state.Card) state.Card { c.GateApproved = true; return c }
	checksPassed := card(state.Running, state.Exit)
	checksPassed.ExitPassed = []int{0}
	decide(t, []row{
		{"next step", at(exitCard(a, 1, 0)), engine.Advance{To: "validate"}},
		{"human gate", at(exitCard(a, 0, 1)).inStep(gated), engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonGate}},
		{"human gate approved", at(approved(exitCard(a, 0, 1))).inStep(gated), engine.Advance{To: "validate"}},
		{"human gate approved on the last step", at(approved(exitCard(a, 0, 1))).inStep(gatedLast), engine.Done{}},
		{"human gate of a checks-only step approved", at(approved(checksPassed)).inStep(gatedChecks), engine.Advance{To: "ship"}},
		{"near miss: approval while the flow is outdated holds", at(approved(exitCard(a, 0, 1))).inStep(gated).with(func(x *in) {
			x.env.Flow.Local.Tree = treeB
		}), flowOutdated},
		{"last step", at(exitCard(a, 0, 1)).inStep(last), engine.Done{}},
		{"near miss: one check left falls back to row 9", at(exitCard(a, 1)),
			engine.RunCheck{Job: exitJob(runA, 0), Check: routed.Exit[0], Timeout: limits.CheckTimeout, Run: ptr(ended(a, "done"))}},
	})
}

func TestRow11Resume(t *testing.T) {
	c := interruptedCard(run(runA, me), 1)
	c.Attempts = 1
	noToken := interruptedCard(run(runA, me), 0)
	noToken.LastRun.ResumeToken = ""
	decide(t, []row{
		{"resume with the token", at(c), engine.Launch{Slot: slot(2), Entry: 1, Agent: routed.Agents[1], Attempt: 2,
			ResumeOf: ptr(runA), Resume: "t1", Timeout: limits.Timeout}},
		{"resume without a token", at(noToken), engine.Launch{Slot: slot(2), Entry: 1, Agent: routed.Agents[1], Attempt: 1,
			ResumeOf: ptr(runA), Timeout: limits.Timeout}},
		{"another checkout's run", at(interruptedCard(run(runA, other), 0)), engine.Nothing{}},
		{"near miss: resumes used up falls to row 12", at(interruptedCard(run(runA, me), 2)),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonResumesExhausted}},
	})
}

func TestRow12ResumesExhausted(t *testing.T) {
	none := limits
	none.MaxResumes = 0
	decide(t, []row{
		{"max_resumes reached", at(interruptedCard(run(runA, me), 2)),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonResumesExhausted}},
		{"max_resumes 0", at(interruptedCard(run(runA, me), 0)).with(func(x *in) { x.lim = none }),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonResumesExhausted}},
		{"another checkout's run", at(interruptedCard(run(runA, other), 2)),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonResumesExhausted}},
		{"near miss: one resume left is row 11", at(interruptedCard(run(runA, me), 1)),
			engine.Launch{Slot: slot(2), Entry: 1, Agent: routed.Agents[1], Attempt: 1, ResumeOf: ptr(runA), Resume: "t1",
				Timeout: limits.Timeout}},
	})
}

func TestRow13AttemptsExhausted(t *testing.T) {
	checkFailed := afterFailures(3)
	checkFailed.Detail, checkFailed.Feedback = "", &state.Feedback{From: runB, Source: "check:review", Text: "fix X"}
	agentFailed := afterFailures(3)
	agentFailed.Detail, agentFailed.Feedback = "timeout", &state.Feedback{From: runB, Source: "check:review", Text: "fix X"}
	failedOn := limits
	failedOn.OnExhausted = "failed"
	checksFailed := idleCard()
	checksFailed.Attempts, checksFailed.Feedback = 1, &state.Feedback{From: runB, Source: "check:lint", Text: "lint says no"}
	withFeedback := afterFailures(1)
	withFeedback.Detail, withFeedback.Feedback = "", &state.Feedback{From: runB, Source: "check:review", Text: "fix X"}
	decide(t, []row{
		{"last failure a check", at(checkFailed),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonAttemptsExhausted, Detail: "fix X"}},
		{"last failure the agent", at(agentFailed),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonAttemptsExhausted, Detail: "timeout"}},
		{"on_exhausted failed", at(agentFailed).with(func(x *in) { x.lim = failedOn }),
			engine.Park{Status: state.Failed, Reason: engine.ReasonAttemptsExhausted, Detail: "timeout"}},
		{"checks-only step with feedback: rerunning the same check is pointless", at(checksFailed).inStep(checksOnly),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonAttemptsExhausted, Detail: "lint says no"}},
		{"near miss: an attempt left falls to row 15", at(afterFailures(2)),
			engine.RunCheck{Job: enterJob(3, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout, Run: afterFailures(2).LastRun}},
		{"near miss: feedback in a step with agents goes to the next launch", at(withFeedback),
			engine.RunCheck{Job: enterJob(2, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout, Run: withFeedback.LastRun}},
	})
}

func TestDecideParksOnStalls(t *testing.T) {
	plain := board.Step{ID: "fix", Agents: []board.AgentEntry{{Name: "fixer"}}}
	stalled := func(n int) state.Card {
		c := idleCard()
		c.Launches, c.Stalls, c.StallSummary = n, n, "CI pending"
		return c
	}
	spent := stalled(3)
	spent.Attempts, spent.Detail = 3, "failed"
	failedOn := limits
	failedOn.OnExhausted = "failed"
	park := engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonNotYetRepeated, Detail: "CI pending"}
	decide(t, []row{
		{"2 stalls launch", at(stalled(2)).inStep(plain),
			engine.Launch{Slot: slot(3), Agent: plain.Agents[0], Attempt: 1, Timeout: limits.Timeout}},
		{"3 stalls park", at(stalled(3)).inStep(plain), park},
		{"on a paused board", at(stalled(3)).inStep(plain).with(pause), park},
		{"whatever on_exhausted says", at(stalled(3)).inStep(plain).with(func(x *in) { x.lim = failedOn }), park},
		{"row 13 wins with the attempts used up", at(spent).inStep(plain),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonAttemptsExhausted, Detail: "failed"}},
	})
}

// Row 14a: a 75 from an agent run this tick launched waits for the next tick.
func TestDecideAgent75WaitsForTheNextTick(t *testing.T) {
	plain := board.Step{ID: "fix", Agents: []board.AgentEntry{{Name: "fixer"}}}
	after := func(outcome string, stalls int) state.Card {
		c := idleCard()
		c.Launches, c.Stalls = stalls, stalls
		last := ended(run(runA, me), outcome)
		c.LastRun = &last
		return c
	}
	launchedRun := func(ids ...string) func(*in) {
		return func(x *in) {
			x.env.LaunchedRuns = map[string]bool{}
			for _, id := range ids {
				x.env.LaunchedRuns[id] = true
			}
		}
	}
	isLaunch := func(a engine.Action) bool { _, ok := a.(engine.Launch); return ok }
	for _, r := range []struct {
		name string
		in   in
		want func(engine.Action) bool
	}{
		{"75 from a run this tick launched", at(after("not_yet", 1)).inStep(plain).with(launchedRun(runA)),
			func(a engine.Action) bool { return a == engine.Yield{} }},
		{"75 from a run an earlier tick launched", at(after("not_yet", 1)).inStep(plain), isLaunch},
		{"75 from another run launched this tick", at(after("not_yet", 1)).inStep(plain).with(launchedRun("other")), isLaunch},
		{"failed from a run this tick launched", at(after("failed", 0)).inStep(plain).with(launchedRun(runA)), isLaunch},
		{"done from a run this tick launched", at(after("done", 0)).inStep(plain).with(launchedRun(runA)), isLaunch},
		{"paused board", at(after("not_yet", 1)).inStep(plain).with(launchedRun(runA)).with(pause),
			func(a engine.Action) bool { return a == engine.NoRoom{} }},
		{"third stall parks even when launched this tick", at(after("not_yet", 3)).inStep(plain).with(launchedRun(runA)),
			func(a engine.Action) bool {
				p, ok := a.(engine.Park)
				return ok && p.Reason == engine.ReasonNotYetRepeated
			}},
	} {
		t.Run(r.name, func(t *testing.T) {
			got := engine.Decide(r.in.card, r.in.step, r.in.lim, r.in.facts, r.in.env)
			if !r.want(got) {
				t.Errorf("got %s", show(got))
			}
		})
	}
}

func TestRow14WIPPerCheckout(t *testing.T) {
	running := func(n, wip int) func(*in) { return func(x *in) { x.env.SlotsTaken, x.env.WIP = n, wip } }
	start := engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}
	decide(t, []row{
		{"wip 1, one card running here", at(idleCard()).with(running(1, 1)), engine.NoRoom{Short: true}},
		{"a checks-only step waits too", at(idleCard()).inStep(checksOnly).with(running(1, 1)), engine.NoRoom{Short: true}},
		{"wip 2, two running here", at(idleCard()).with(running(2, 2)), engine.NoRoom{Short: true}},
		{"near miss: wip 2, one running here falls to row 15", at(idleCard()).with(running(1, 2)), start},
		{"near miss: none running falls to row 15", at(idleCard()), start},
	})
}

// TestRunningCardTakesRoomOnlyWhereItIsHeld: a card counts toward a checkout's wip only
// while that checkout holds it, by its run or, with no run, by its consent.
func TestRunningCardTakesRoomOnlyWhereItIsHeld(t *testing.T) {
	const other = "another checkout"
	noRun := card(state.Running, state.Exit)
	elsewhere := card(state.Running, state.Exit)
	elsewhere.Consent.Checkout = other
	stepScope := card(state.Running, state.Exit)
	stepScope.Consent.Scope, stepScope.Consent.Epoch = "step", "an older epoch"
	ownRun := card(state.Running, state.Agent)
	ownRun.Active = &state.Run{ID: "r1", Checkout: me}
	otherRun := card(state.Running, state.Agent)
	otherRun.Active = &state.Run{ID: "r1", Checkout: other}
	otherLast := card(state.Running, state.Exit)
	otherLast.LastRun = &state.Run{ID: "r1", Checkout: other}
	idle := card(state.Idle, state.Enter)
	for _, r := range []struct {
		name string
		c    state.Card
		want bool
	}{
		{"no run, consent here", noRun, true},
		{"no run, consent in another checkout", elsewhere, false},
		{"no run, step consent of an older epoch", stepScope, false},
		{"active run here", ownRun, true},
		{"active run in another checkout", otherRun, false},
		{"last run in another checkout", otherLast, false},
		{"idle card", idle, false},
	} {
		t.Run(r.name, func(t *testing.T) {
			if got := engine.RunsHere(r.c, me); got != r.want {
				t.Errorf("runsHere = %v, want %v", got, r.want)
			}
		})
	}
}

func TestRow14GatesOnlyWhatStartsAProcess(t *testing.T) {
	taken := func(x *in) { x.env.SlotsTaken = 1 }
	entered := at(idleCard()).job(enterJob(1, 0), exited(exitWith(0)))
	routedAll := entered.job(whenJob(1, 0, 0), exited(exitWith(0)))
	two := routed
	two.Enter = []board.CheckRef{{Check: "pr-exists"}, {Check: "ci"}}
	decide(t, []row{
		{"a failed enter result is recorded", at(idleCard()).job(enterJob(1, 0), exited(exitWith(1))).with(taken),
			engine.RecordCheck{Job: enterJob(1, 0), Result: result("pr-exists", 0, "fail", 1)}},
		{"a needs_human enter result is recorded", at(idleCard()).job(enterJob(1, 0), exited(exitWith(76))).with(taken),
			engine.RecordCheck{Job: enterJob(1, 0), Result: result("pr-exists", 0, "needs_human", 76)}},
		{"a needs_human when result is recorded", entered.job(whenJob(1, 0, 0), exited(exitWith(76))).with(taken),
			engine.RecordCheck{Job: whenJob(1, 0, 0), Result: result("touches-frontend", 0, "needs_human", 76)}},
		{"passed checks wait to launch", routedAll.with(taken), engine.NoRoom{Short: true}},
		{"near miss: passed checks launch in a free slot", routedAll,
			engine.Launch{Slot: slot(1), Entry: 0, Agent: routed.Agents[0], Attempt: 1, Timeout: limits.Timeout,
				Enter: []event.CheckRun{pass("pr-exists", 0)}, When: []event.CheckRun{pass("touches-frontend", 0)}}},
		{"a running check is waited for", at(idleCard()).job(enterJob(1, 0), alive()).with(taken),
			engine.WaitCheck{Job: enterJob(1, 0), Max: machine.InlineLeft}},
		{"a 75 does not run again", at(idleCard()).job(enterJob(1, 0), exited(exitWith(75))).with(taken), engine.NoRoom{Short: true}},
		{"a dead job does not run again", at(idleCard()).job(enterJob(1, 0), dead()).with(taken), engine.NoRoom{Short: true}},
		{"the next check does not start", entered.inStep(two).with(taken), engine.NoRoom{Short: true}},
	})
}

func TestRow15EnterChecks(t *testing.T) {
	retried := afterFailures(1)
	start := engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}
	decide(t, []row{
		{"no job yet", at(idleCard()), start},
		{"the check sees the epoch's last run", at(retried),
			engine.RunCheck{Job: enterJob(2, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout, Run: retried.LastRun}},
		{"job running", at(idleCard()).job(enterJob(1, 0), alive()), engine.WaitCheck{Job: enterJob(1, 0), Max: machine.InlineLeft}},
		{"fail", at(idleCard()).job(enterJob(1, 0), exited(exitWith(1))),
			engine.RecordCheck{Job: enterJob(1, 0), Result: result("pr-exists", 0, "fail", 1)}},
		{"76", at(idleCard()).job(enterJob(1, 0), exited(exitWith(76))),
			engine.RecordCheck{Job: enterJob(1, 0), Result: result("pr-exists", 0, "needs_human", 76)}},
		{"75 from a job this tick started", at(idleCard()).job(enterJob(1, 0), exited(exitWith(75))).with(launched(enterJob(1, 0))),
			engine.Yield{}},
		{"75 from a job an earlier tick started runs again", at(idleCard()).job(enterJob(1, 0), exited(exitWith(75))), start},
		{"near miss: passed falls to row 16", at(idleCard()).job(enterJob(1, 0), exited(exitWith(0))),
			engine.RunCheck{Job: whenJob(1, 0, 0), Check: routed.Agents[0].When[0], Timeout: limits.CheckTimeout}},
	})
}

func TestRow16WhenRouting(t *testing.T) {
	allWhen := routed
	allWhen.Agents = []board.AgentEntry{
		{Name: "fixer-ui", When: []board.CheckRef{{Check: "touches-frontend"}, {Check: "has-storybook"}}},
		{Name: "fixer-api", When: []board.CheckRef{{Check: "touches-backend"}}},
	}
	entered := at(idleCard()).job(enterJob(1, 0), exited(exitWith(0)))
	decide(t, []row{
		{"first entry's when", entered, engine.RunCheck{Job: whenJob(1, 0, 0), Check: routed.Agents[0].When[0],
			Timeout: limits.CheckTimeout}},
		{"when running, budget spent", entered.job(whenJob(1, 0, 0), alive()).with(func(x *in) { x.env.InlineLeft = 0 }),
			engine.Yield{}},
		{"75 from a job this tick started", entered.job(whenJob(1, 0, 0), exited(exitWith(75))).with(launched(whenJob(1, 0, 0))),
			engine.Yield{}},
		{"75 from a job an earlier tick started runs again", entered.job(whenJob(1, 0, 0), exited(exitWith(75))),
			engine.RunCheck{Job: whenJob(1, 0, 0), Check: routed.Agents[0].When[0], Timeout: limits.CheckTimeout}},
		{"a when check needs a human", entered.job(whenJob(1, 0, 0), exited(exitWith(76))),
			engine.RecordCheck{Job: whenJob(1, 0, 0), Result: result("touches-frontend", 0, "needs_human", 76)}},
		{"a failed when skips the rest of its entry", entered.inStep(allWhen).job(whenJob(1, 0, 0), exited(exitWith(1))),
			engine.RunCheck{Job: whenJob(1, 1, 0), Check: allWhen.Agents[1].When[0], Timeout: limits.CheckTimeout}},
		{"no entry matched", entered.inStep(allWhen).job(whenJob(1, 0, 0), exited(exitWith(1))).job(whenJob(1, 1, 0), exited(exitWith(2))),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonNoAgentMatched,
				Detail: "fixer-ui: touches-frontend exited 1\nfixer-api: touches-backend exited 2"}},
		{"near miss: routing decided falls to row 17", entered.job(whenJob(1, 0, 0), exited(exitWith(0))),
			engine.Launch{Slot: slot(1), Entry: 0, Agent: routed.Agents[0], Attempt: 1, Timeout: limits.Timeout,
				Enter: []event.CheckRun{pass("pr-exists", 0)}, When: []event.CheckRun{pass("touches-frontend", 0)}}},
	})
}

func TestRow17Launch(t *testing.T) {
	entered := at(idleCard()).job(enterJob(1, 0), exited(exitWith(0)))
	third := afterFailures(2)
	bare := board.Step{ID: "fix", Agents: []board.AgentEntry{{Name: "fixer"}}, Gate: "none"}
	decide(t, []row{
		{"first entry matched", entered.job(whenJob(1, 0, 0), exited(exitWith(0))),
			engine.Launch{Slot: slot(1), Entry: 0, Agent: routed.Agents[0], Attempt: 1, Timeout: limits.Timeout,
				Enter: []event.CheckRun{pass("pr-exists", 0)}, When: []event.CheckRun{pass("touches-frontend", 0)}}},
		{"first entry missed, the fallback runs", entered.job(whenJob(1, 0, 0), exited(exitWith(1))),
			engine.Launch{Slot: slot(1), Entry: 1, Agent: routed.Agents[1], Attempt: 1, Timeout: limits.Timeout,
				Enter: []event.CheckRun{pass("pr-exists", 0)}, When: []event.CheckRun{result("touches-frontend", 0, "fail", 1)}}},
		{"third attempt", at(third).job(enterJob(3, 0), exited(exitWith(0))).job(whenJob(3, 0, 0), exited(exitWith(1))),
			engine.Launch{Slot: slot(3), Entry: 1, Agent: routed.Agents[1], Attempt: 3, Timeout: limits.Timeout,
				Enter: []event.CheckRun{pass("pr-exists", 0)}, When: []event.CheckRun{result("touches-frontend", 0, "fail", 1)}}},
		{"no checks at all", at(idleCard()).inStep(bare),
			engine.Launch{Slot: slot(1), Entry: 0, Agent: bare.Agents[0], Attempt: 1, Timeout: limits.Timeout}},
		{"near miss: a step without agents falls to row 18", at(idleCard()).inStep(checksOnly).job(enterJob(1, 0), exited(exitWith(0))),
			engine.RunCheck{Job: exitJob(slot(1), 0), Check: checksOnly.Exit[0], Timeout: limits.CheckTimeout}},
	})
}

func TestRow18ChecksOnlyStep(t *testing.T) {
	entered := at(idleCard()).inStep(checksOnly).job(enterJob(1, 0), exited(exitWith(0)))
	passedAll := idleCard()
	passedAll.ExitPassed = []int{0}
	decide(t, []row{
		{"exit check after the enter checks, keyed by the slot", entered,
			engine.RunCheck{Job: exitJob(slot(1), 0), Check: checksOnly.Exit[0], Timeout: limits.CheckTimeout}},
		{"exit pass is recorded for no run", entered.job(exitJob(slot(1), 0), exited(exitWith(0))),
			engine.RecordCheck{Job: exitJob(slot(1), 0), Result: pass("lint", 0)}},
		{"exit fail is recorded for no run", entered.job(exitJob(slot(1), 0), exited(exitWith(1))),
			engine.RecordCheck{Job: exitJob(slot(1), 0), Result: result("lint", 0, "fail", 1)}},
		{"all exit checks passed", at(passedAll).inStep(checksOnly).job(enterJob(1, 0), exited(exitWith(0))),
			engine.Advance{To: "ship"}},
		{"near miss: enter check not passed is row 15", at(idleCard()).inStep(checksOnly),
			engine.RunCheck{Job: enterJob(1, 0), Check: checksOnly.Enter[0], Timeout: limits.CheckTimeout}},
	})
}

func TestFirstMatchWins(t *testing.T) {
	exhausted := afterFailures(3)
	busy := func(x *in) { x.env.SlotsTaken = 1 }
	b := run(runB, me)
	orphanFirst := withOrphan(claimedCard(b), started(run(runA, me)))
	decide(t, []row{
		{"row 1 before row 3", at(orphanFirst).run(runA, exited(exitWith(0))).run(runB, alive()),
			engine.CloseOrphan{Run: started(run(runA, me)), Outcome: "superseded", Proc: proc0, Exit: ptr(exitWith(0))}},
		{"row 13 before row 14", at(exhausted).with(busy),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonAttemptsExhausted, Detail: "failed"}},
		{"row 13 before row 15", at(exhausted),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonAttemptsExhausted, Detail: "failed"}},
		{"row 14 before row 15", at(idleCard()).with(busy), engine.NoRoom{Short: true}},
		{"row 15 before row 17", at(idleCard()).job(whenJob(1, 0, 0), exited(exitWith(0))),
			engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}},
	})
}

func TestBoardChanged(t *testing.T) {
	gone := board.Step{}
	parked := engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonBoardChanged, Detail: "step fix is not on the board"}
	renamed := routed
	renamed.Agents = []board.AgentEntry{routed.Agents[0], {Name: "fixer-v2"}}
	shortened := routed
	shortened.Agents = routed.Agents[:1]
	a := started(run(runA, me))
	decide(t, []row{
		{"the interrupted run's entry was removed", at(interruptedCard(run(runA, me), 0)).inStep(shortened),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonBoardChanged,
				Detail: "step fix has no agent fixer at entry 1 to resume run " + runA}},
		{"idle in a step the board lost", at(idleCard()).inStep(gone), parked},
		{"exit checks of a step the board lost", at(exitCard(run(runA, me))).inStep(gone), parked},
		{"interrupted in a step the board lost", at(interruptedCard(run(runA, me), 0)).inStep(gone), parked},
		{"the interrupted run's agent left its entry", at(interruptedCard(run(runA, me), 0)).inStep(renamed),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonBoardChanged,
				Detail: "step fix has no agent fixer at entry 1 to resume run " + runA}},
		{"a pause does not hold that park back", at(interruptedCard(run(runA, me), 0)).inStep(renamed).with(pause),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonBoardChanged,
				Detail: "step fix has no agent fixer at entry 1 to resume run " + runA}},
		{"a run still finishes without its step", at(agentCard(a)).inStep(gone).run(runA, exited(exitWith(0))),
			engine.Finish{Run: a, Outcome: "done", Exit: exitWith(0)}},
	})
}

func TestEveryStatusAndPhaseHasARule(t *testing.T) {
	statuses, phases := constsOf(t, "Status"), constsOf(t, "Phase")
	if len(statuses) < 8 || len(phases) < 6 {
		t.Fatalf("read %d statuses and %d phases from internal/state", len(statuses), len(phases))
	}
	for _, s := range statuses {
		for _, p := range phases {
			for _, c := range []state.Card{card(state.Status(s), state.Phase(p)), interruptedLike(s, p)} {
				t.Run(s+"/"+p, func(t *testing.T) {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("Decide panicked: %v", r)
						}
					}()
					if a := engine.Decide(c, routed, limits, engine.Facts{Now: now}, machine); a == nil {
						t.Fatal("Decide returned no action")
					}
				})
			}
		}
	}
}

func interruptedLike(s, p string) state.Card {
	c := withActive(card(state.Status(s), state.Phase(p)), started(run(runA, me)))
	last := ended(run(runB, me), "done")
	c.LastRun = &last
	return c
}

func TestAStatusOrRunningPhaseWithoutARulePanics(t *testing.T) {
	for _, c := range []state.Card{card("paused", state.Enter), card(state.Running, "review")} {
		t.Run(string(c.Status)+"/"+string(c.Phase), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("Decide did not panic")
				}
			}()
			engine.Decide(c, routed, limits, engine.Facts{Now: now}, machine)
		})
	}
}

// constsOf reads the values of internal/state's constants of type typ, so a value
// added there is checked here without editing this test.
func constsOf(t *testing.T, typ string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "state", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				v := spec.(*ast.ValueSpec)
				if id, ok := v.Type.(*ast.Ident); !ok || id.Name != typ {
					continue
				}
				for _, val := range v.Values {
					s, err := strconv.Unquote(val.(*ast.BasicLit).Value)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, s)
				}
			}
		}
	}
	return out
}

const wsDir = "/work/trees/card"

// hooked is a checkout whose board has a workspace hook; ws is the directory it
// prepared for the card, "" for none yet.
func hooked(ws string) func(*in) {
	return func(x *in) { x.env.Workspaces, x.facts.Workspace = true, ws }
}

func TestRowWWorkspaceBeforeTheFirstJob(t *testing.T) {
	a := run(runA, me)
	prepare := engine.PrepareWorkspace{Timeout: limits.CheckTimeout}
	bare := board.Step{ID: "fix", Agents: []board.AgentEntry{{Name: "fixer"}}, Gate: "none"}
	decide(t, []row{
		{"an enter check prepares the workspace first", at(idleCard()).with(hooked("")), prepare},
		{"so does a launch with no checks", at(idleCard()).inStep(bare).with(hooked("")), prepare},
		{"so does an exit check", at(exitCard(a)).with(hooked("")), prepare},
		{"so does a resume", at(interruptedCard(a, 0)).with(hooked("")), prepare},
		{"a prepared card's check runs in it", at(idleCard()).with(hooked(wsDir)),
			engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout, Workspace: wsDir}},
		{"a prepared card's agent runs in it", at(idleCard()).inStep(bare).with(hooked(wsDir)),
			engine.Launch{Slot: slot(1), Entry: 0, Agent: bare.Agents[0], Attempt: 1, Timeout: limits.Timeout, Workspace: wsDir}},
		{"waiting on a running check prepares nothing", at(idleCard()).job(enterJob(1, 0), alive()).with(hooked("")),
			engine.WaitCheck{Job: enterJob(1, 0), Max: machine.InlineLeft}},
		{"near miss: no hook, the check runs in the project", at(idleCard()),
			engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}},
		{"near miss: a recorded workspace is unused once the hook is gone", at(idleCard()).with(func(x *in) { x.facts.Workspace = wsDir }),
			engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}},
	})
}

func TestRow02EndedCardReleasesItsWorkspace(t *testing.T) {
	release := engine.ReleaseWorkspace{Dir: wsDir, Timeout: limits.CheckTimeout}
	orphan := withOrphan(card(state.Cancelled, state.Closed), started(run(runA, me)))
	rows := []row{
		{"an orphan closes before the release", at(orphan).run(runA, exited(exitWith(0))).with(hooked(wsDir)),
			engine.CloseOrphan{Run: started(run(runA, me)), Outcome: "cancelled", Proc: proc0, Exit: ptr(exitWith(0))}},
		{"released even after the hook left the board", at(card(state.Done, state.Closed)).with(func(x *in) { x.facts.Workspace = wsDir }),
			release},
		{"near miss: nothing prepared, nothing to release", at(card(state.Done, state.Closed)).with(hooked("")), engine.Nothing{}},
	}
	for _, sp := range []struct {
		s    state.Status
		p    state.Phase
		want engine.Action
	}{{state.Cancelled, state.Closed, release}, {state.Done, state.Closed, release}, {state.Failed, state.Held, release},
		{state.Stopped, state.Held, engine.Nothing{}}, {state.AwaitingHuman, state.Held, engine.Nothing{}}} {
		rows = append(rows, row{string(sp.s), at(card(sp.s, sp.p)).with(hooked(wsDir)), sp.want})
	}
	decide(t, rows)
}
