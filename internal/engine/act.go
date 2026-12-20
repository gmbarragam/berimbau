package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/page"
	"berimbau/internal/proc"
	"berimbau/internal/spantrace"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
	"berimbau/internal/supervise"
)

// launchWindow is how long a supervisor may take to start before it refuses to.
const launchWindow = 30 * time.Second

// maxOutput is the tail of a check's stdout a check_result stores.
const maxOutput = 32 << 10

const pollEvery = 20 * time.Millisecond

const (
	stdoutLog = "stdout.log"
	stderrLog = "stderr.log"
)

// actName is the span name of an Action. An Action it does not know panics, like act.
func actName(a Action) spantrace.Name {
	switch a.(type) {
	case DropJob:
		return spantrace.ActDropJob
	case CloseOrphan:
		return spantrace.ActCloseOrphan
	case Adopt:
		return spantrace.ActAdopt
	case LoseLaunch:
		return spantrace.ActLoseLaunch
	case Finish:
		return spantrace.ActFinish
	case Interrupt:
		return spantrace.ActInterrupt
	case Backstop:
		return spantrace.ActBackstop
	case RunCheck:
		return spantrace.ActRunCheck
	case PrepareWorkspace:
		return spantrace.ActPrepareWorkspace
	case ReleaseWorkspace:
		return spantrace.ActReleaseWorkspace
	case WaitCheck:
		return spantrace.ActWaitCheck
	case RecordCheck:
		return spantrace.ActRecordCheck
	case Advance:
		return spantrace.ActAdvance
	case Done:
		return spantrace.ActDone
	case Land:
		return spantrace.ActLand
	case Park:
		return spantrace.ActPark
	case Launch:
		return spantrace.ActLaunch
	}
	panic(fmt.Sprintf("engine: no act name for %T", a))
}

func (t *ticker) act(ctx context.Context, c state.Card, a Action, ct *CardTick) error {
	ctx, sp := spantrace.Start(ctx, actName(a))
	defer sp.End()
	switch a := a.(type) {
	case DropJob:
		return dropJob(t.jobDir(c.ID, a.Job), a.Proc)
	case CloseOrphan:
		ctx, settle := spantrace.Start(ctx, spantrace.RunSettle)
		defer settle.End()
		if err := killGroup(a.Proc); err != nil {
			return err
		}
		d, text, err := t.runEnded(c, a.Run, a.Outcome, a.Exit, ct)
		if err != nil {
			return err
		}
		c, err := t.delivered(ctx, c, a.Run.ID, &d)
		if err != nil {
			return err
		}
		return t.append(ctx, t.event(c, endKind(d), &a.Run.ID, d, text))
	case Adopt:
		return t.adopt(ctx, c, a, ct)
	case LoseLaunch:
		token, hint := resumedFrom(c, a.Run)
		d := event.InterruptedData{Reason: event.LaunchLost, Agent: a.Run.Agent, ResumeHex: opaque(a.Run.ID, "resume_token", token, ct)}
		text := textOf("resume", hint)
		if why := t.launchError(c.ID, a.Run.ID); why != "" {
			if text == nil {
				text = map[string]string{}
			}
			text["detail"] = why
		}
		return t.append(ctx, t.event(c, event.Interrupted, &a.Run.ID, d, text))
	case Finish:
		ctx, settle := spantrace.Start(ctx, spantrace.RunSettle)
		defer settle.End()
		d, text, err := t.runEnded(c, a.Run, a.Outcome, &a.Exit, ct)
		if err != nil {
			return err
		}
		d.SameHead = t.sameHead(ctx, c.ID, a.Run.ID, ct)
		c, err := t.delivered(ctx, c, a.Run.ID, &d)
		if err != nil {
			return err
		}
		return t.append(ctx, t.event(c, endKind(d), &a.Run.ID, d, text))
	case Interrupt:
		return t.interrupt(ctx, c, a, ct)
	case Backstop:
		return supervise.Signal(t.runDir(c.ID, a.Run.ID), a.Proc)
	case RunCheck:
		return t.runCheck(ctx, c, a)
	case PrepareWorkspace:
		return t.prepareWorkspace(ctx, c, a, ct)
	case ReleaseWorkspace:
		return t.releaseWorkspace(ctx, c, a, ct)
	case WaitCheck:
		return t.waitCheck(ctx, c, a)
	case RecordCheck:
		return t.recordCheck(ctx, c, a)
	case Advance:
		st, _ := t.e.d.Board.Step(a.To)
		d := event.StepEnteredData{From: c.Step, Cause: c.Head, StepOwner: st.Owner, Role: st.Role}
		ev := t.log.NewEvent(c.ID, c.Head, event.StepEntered, a.To, nil, d, nil)
		ev.Base = c.Base()
		return t.append(ctx, ev)
	case Done:
		return t.append(ctx, t.event(c, event.CardDone, nil, event.CardDoneData{}, nil))
	case Land:
		return t.land(ctx, c, a)
	case Park:
		d := event.ParkedData{Status: string(a.Status), Reason: a.Reason}
		return t.append(ctx, t.event(c, event.Parked, nil, d, textOf("detail", a.Detail)))
	case Launch:
		return t.launch(ctx, c, a, ct)
	}
	panic(fmt.Sprintf("engine: no act for %T", a))
}

func (t *ticker) event(c state.Card, k event.Kind, run *string, data any, text map[string]string) event.Event {
	ev := t.log.NewEvent(c.ID, c.Head, k, c.Step, run, data, text)
	ev.Base = c.Base()
	return ev
}

func (t *ticker) append(ctx context.Context, ev event.Event) error {
	t.at("before " + string(ev.Kind))
	return t.log.Append(ctx, ev)
}

// launch claims the slot and starts the run, up to the supervisor. The next turn of the card's loop
// sees proc.json and adopts the run, the same way a tick that crashed here would.
func (t *ticker) launch(ctx context.Context, c state.Card, a Launch, ct *CardTick) error {
	ctx, sp := spantrace.Start(ctx, spantrace.RunLaunch)
	defer sp.End()
	argv, _, err := t.e.d.Board.Agent(a.Agent.Name)
	if err != nil {
		return err
	}
	run := t.log.IDs.New(c.Head)
	claim := t.event(c, event.Claimed, &run, event.ClaimedData{Slot: a.Slot, Agent: a.Agent.Name, Entry: a.Entry,
		Attempt: a.Attempt, ResumeOf: a.ResumeOf, Enter: a.Enter, When: a.When, Steers: steerIDs(fed(c.Steers))}, nil)
	t.at("before claimed")
	// Counted before the claim, so a launch that fails from here on keeps its units: the
	// claim may be in the log. Only a stale claim gives them back.
	prev := t.slots[c.ID]
	t.slots[c.ID] = slot{runningSlot, t.e.weight(c.Step)}
	if _, err := t.log.Claim(ctx, claim); err != nil {
		return err
	}
	t.at("after claimed")
	after, err := t.fold(ctx, c.ID)
	if err != nil {
		return err
	}
	if after.Active == nil || after.Active.ID != run {
		t.slots[c.ID] = prev
		return errStaleClaim
	}
	if err := os.RemoveAll(t.jobsDir(c.ID, a.Slot)); err != nil {
		return err
	}

	dir := t.runDir(c.ID, run)
	in := contract.EnvInput{RunID: run, RunDir: dir, Workspace: a.Workspace, Attempt: a.Attempt, Resume: a.Resume,
		IsolatedHome: a.Agent.IsolatedHome, Allow: t.e.d.Config.Env["agent:"+a.Agent.Name]}
	in.Steer = filepath.Join(dir, steerDir)
	in.Allowed = after.AllowedPaths()
	if err := os.MkdirAll(in.Steer, 0o755); err != nil {
		return err
	}
	if b, ok := t.feedback(c, a.Timeout); ok {
		in.Feedback = filepath.Join(dir, "feedback.txt")
		if err := os.WriteFile(in.Feedback, b, 0o600); err != nil {
			return err
		}
	}
	if a.Agent.IsolatedHome {
		if err := os.MkdirAll(filepath.Join(dir, contract.HomeDir), 0o700); err != nil {
			return err
		}
	}
	spec, err := t.prepare(c, dir, a.Agent.Params, in, argv, a.Timeout)
	if err != nil {
		return err
	}
	if t.e.d.Repo != nil {
		h := contract.Head{Dir: spec.Dir, Head: t.headOf(ctx, spec.Dir, run, ct)}
		if err := contract.WriteHead(dir, h); err != nil {
			return err
		}
	}
	t.at("materialized")
	if _, err := supervise.Launch(t.e.d.Supervisor, dir, spec); err != nil {
		t.recordLaunchError(dir, err)
		return err
	}
	if t.ranHere[c.ID] == nil {
		t.ranHere[c.ID] = map[string]bool{}
	}
	t.ranHere[c.ID][run] = true
	t.at("launched")
	return nil
}

// recordLaunchError keeps why the supervisor did not start, for the interrupted event a
// later tick writes when it finds the claim lost. It is best effort: without the file the
// event has no detail.
func (t *ticker) recordLaunchError(dir string, err error) {
	_ = os.WriteFile(filepath.Join(dir, contract.LaunchErrFile), []byte(err.Error()), 0o600)
}

// launchError is what recordLaunchError kept for run, or "".
func (t *ticker) launchError(card, run string) string {
	b, err := os.ReadFile(filepath.Join(t.runDir(card, run), contract.LaunchErrFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// headOf is the HEAD commit at dir, "" without one or when git fails, which warns.
func (t *ticker) headOf(ctx context.Context, dir, run string, ct *CardTick) string {
	head, err := t.e.d.Repo.HeadOf(ctx, dir)
	if err != nil {
		ct.warn("run %s: cannot read HEAD in %s: %v", run, dir, err)
		return ""
	}
	return head
}

// sameHead reports whether the HEAD where run started is the one head.json recorded at
// its launch. Unknown, without that file, is false.
func (t *ticker) sameHead(ctx context.Context, card, run string, ct *CardTick) bool {
	if t.e.d.Repo == nil {
		return false
	}
	h, err := contract.ReadHead(t.runDir(card, run))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			ct.warn("run %s: %v", run, err)
		}
		return false
	}
	return t.headOf(ctx, h.Dir, run, ct) == h.Head
}

// feedback is what the next agent reads in BERIMBAU_FEEDBACK, and whether it has any:
// why the card came back, the pending steer messages, then the note of a last run that
// timed out. The note goes last because a runner keeps the tail of a long feedback. limit
// is the step's time limit.
//
// Why the card came back is the full local output of the check behind c.Feedback, or the
// stdout the event stored when this checkout has no file for it (see recordCheck).
func (t *ticker) feedback(c state.Card, limit time.Duration) ([]byte, bool) {
	var out []byte
	if f := c.Feedback; f != nil {
		out = feedbackText(t.runs, c.ID, *f)
	}
	if len(c.Steers) > 0 {
		if len(out) > 0 {
			out = append(bytes.TrimRight(out, "\n"), "\n\n"...)
		}
		out = append(out, "A person sent these messages about this card:\n"...)
		for _, s := range fed(c.Steers) {
			out = fmt.Appendf(out, "\n%s\n", strings.TrimSpace(s.Text))
		}
	}
	// The timed-out run's work is only in the checkout that ran it.
	r := c.LastRun
	if r == nil || r.Ended == nil || r.Ended.Outcome != string(contract.ClassTimeout) || r.Checkout != t.e.d.Actor.Checkout {
		return out, c.Feedback != nil || len(out) > 0
	}
	if len(out) > 0 {
		out = append(bytes.TrimRight(out, "\n"), "\n\n"...)
	}
	return fmt.Appendf(out, "The last attempt (run %s) was stopped at its time limit of %s. "+
		"What it changed is still in the work tree, committed or not: "+
		"run git status and git diff first, and continue from there.\n", r.ID, shortDuration(limit)), true
}

// shortDuration is d without the zero units time.Duration prints: 20m, not 20m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// prepare writes what every agent and check run reads, card.md, params.toml and
// approvals.json, and returns the spec that runs argv, in the card's workspace when it
// has one and in the project otherwise.
func (t *ticker) prepare(c state.Card, dir string, params map[string]any, in contract.EnvInput, argv []string, timeout time.Duration) (contract.Spec, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return contract.Spec{}, err
	}
	var p bytes.Buffer
	if err := toml.NewEncoder(&p).Encode(params); err != nil {
		return contract.Spec{}, err
	}
	in.Project, in.CardID, in.Step, in.Timeout, in.Config = t.e.d.Root, c.ID, c.Step, timeout, t.e.d.Config.Path
	in.Card = filepath.Join(t.cardDir(c.ID), "card.md")
	in.Repo, in.RepoRemote, in.RepoTest = t.repoOf(c)
	in.Params, in.Approvals = filepath.Join(dir, "params.toml"), filepath.Join(dir, "approvals.json")
	approvals, err := approvalsJSON(c.Approvals)
	if err != nil {
		return contract.Spec{}, err
	}
	for path, data := range map[string][]byte{in.Card: []byte(cardText(c)), in.Params: p.Bytes(), in.Approvals: approvals} {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return contract.Spec{}, err
		}
	}
	mono, err := proc.Now()
	if err != nil {
		return contract.Spec{}, err
	}
	return contract.Spec{
		Argv: argv, Dir: cmp.Or(in.Workspace, t.e.d.Root), Env: contract.Env(in, os.LookupEnv),
		Timeout: timeout, Grace: t.e.d.Config.KillGrace, LaunchBy: stamp.Of(t.now().Add(launchWindow)), LaunchByMono: mono.Add(launchWindow),
		Stdout: stdoutLog, Stderr: stderrLog,
		Contain: contract.Contain{Tasks: t.e.d.Config.RunTasksMax, CPUPercent: t.e.d.Config.RunCPUPercent},
	}, nil
}

// cardText is card.md: the title, then the body after a blank line when there is one.
func cardText(c state.Card) string {
	if c.Body == "" {
		return c.Title + "\n"
	}
	return c.Title + "\n\n" + c.Body
}

// approvalsJSON is approvals.json: the card's approvals, already pruned by its epoch
// resets, each with its fingerprint decoded so a check compares it byte for byte.
func approvalsJSON(as []state.Approval) ([]byte, error) {
	out := make([]contract.Approval, len(as))
	for i, a := range as {
		fp, err := event.FromHex(a.FingerprintHex)
		if err != nil {
			return nil, err
		}
		out[i] = contract.Approval{Event: a.Event, Step: a.Step, By: a.By, At: a.At, Run: a.Run, Fingerprint: fp}
	}
	b, err := json.Marshal(out)
	return append(b, '\n'), err
}

func (t *ticker) adopt(ctx context.Context, c state.Card, a Adopt, ct *CardTick) error {
	kind := event.RunStarted
	if a.Run.ResumeOf != nil {
		kind = event.Resumed
	}
	_, sha, err := t.e.d.Board.Agent(a.Run.Agent)
	if err != nil {
		ct.warn("run %s: no agent_sha256: %v", a.Run.ID, err)
	}
	d := event.RunStartedData{Agent: a.Run.Agent, AgentSHA256: sha, Attempt: a.Run.Attempt, ResumeOf: a.Run.ResumeOf,
		Supervisor: a.Proc.Supervisor, PGID: a.Proc.PGID(), StartedAt: a.Proc.StartedAt, Deadline: a.Proc.Deadline}
	return t.append(ctx, t.event(c, kind, &a.Run.ID, d, nil))
}

func (t *ticker) interrupt(ctx context.Context, c state.Card, a Interrupt, ct *CardTick) error {
	ctx, settle := spantrace.Start(ctx, spantrace.RunSettle)
	defer settle.End()
	if err := killGroup(a.Proc); err != nil {
		return err
	}
	meta, err := t.meta(c.ID, a.Run, ct)
	if err != nil {
		return err
	}
	token, hint := meta.ResumeToken, meta.Resume
	if token == "" {
		token, hint = resumedFrom(c, a.Run)
	}
	d := event.InterruptedData{Reason: "supervisor_dead", Agent: a.Run.Agent, ResumeHex: opaque(a.Run.ID, "resume_token", token, ct)}
	return t.append(ctx, t.event(c, event.Interrupted, &a.Run.ID, d, textOf("resume", hint)))
}

// resumedFrom is the resume token and hint of the run r resumed. A run that leaves
// none of its own passes them on, so a lost resume does not lose the session.
func resumedFrom(c state.Card, r state.Run) (token, hint string) {
	if l := c.LastRun; r.ResumeOf != nil && l != nil && l.ID == *r.ResumeOf {
		return l.ResumeToken, l.ResumeHint
	}
	return "", ""
}

// endKind is the kind that records the end of a run whose record is d.
func endKind(d event.RunEndedData) event.Kind {
	if d.Outcome == event.OutcomeLimited {
		return event.RunLimited
	}
	return event.RunEnded
}

// runEnded is the run record of r, c's run, from its exit (nil when it left none) and
// meta.json. A refusal that says when an agent can run has the outcome limited.
func (t *ticker) runEnded(c state.Card, r state.Run, outcome string, ex *contract.Exit, ct *CardTick) (event.RunEndedData, map[string]string, error) {
	meta, err := t.meta(c.ID, r, ct)
	if err != nil {
		return event.RunEndedData{}, nil, err
	}
	if outcome == string(contract.ClassNeedsHuman) && c.Limits < maxUsageWaits && waitsFor(meta.NotBefore, t.now().Unix()) {
		outcome = event.OutcomeLimited
	}
	d := event.RunEndedData{Outcome: outcome, Agent: r.Agent, Attempt: r.Attempt, EndedAt: stamp.Of(t.now())}
	if s := r.Started; s != nil {
		d.AgentSHA256, d.StartedAt = s.AgentSHA256, s.StartedAt
	}
	if ex != nil {
		d.ExitCode, d.Signal, d.EndedAt = ex.Code, ex.Signal, ex.EndedAt
		d.DurationMs = ex.Ms(d.StartedAt)
	} else {
		d.DurationMs = contract.WallMs(d.StartedAt, d.EndedAt)
	}
	if u := meta.Usage; u != nil {
		usage := safeUsage(*u)
		d.Usage = &usage
	}
	if len(meta.Models) > event.MaxModels {
		ct.warn("run %s: meta.json has %d models; the first %d were stored", r.ID, len(meta.Models), event.MaxModels)
	}
	for _, u := range meta.Models[:min(len(meta.Models), event.MaxModels)] {
		d.Models = append(d.Models, safeUsage(u))
	}
	d.FeedbackUnread = meta.FeedbackUnread
	d.ResumeHex = opaque(r.ID, "resume_token", meta.ResumeToken, ct)
	d.FingerprintHex = opaque(r.ID, "fingerprint", meta.Fingerprint, ct)
	text := map[string]string{
		"resume":    meta.Resume,
		"summary":   capText(meta.Text.Summary, maxRunText),
		"decisions": capText(meta.Text.Decisions, maxRunText),
		"changes":   capText(meta.Text.Changes, maxRunText),
		"card":      capText(meta.Text.Card, maxCardText),
	}
	if ex != nil && ex.Err != "" && text["summary"] == "" {
		text["summary"] = ex.Err // a failure the supervisor named, such as the task limit
	}
	maps.DeleteFunc(text, func(_, v string) bool { return v == "" })
	return d, text, nil
}

// Caps on the free text a run leaves in meta.json, in bytes.
const (
	maxRunText  = 8 << 10
	maxCardText = 64 << 10
)

// capText makes s valid UTF-8 and keeps its head up to max bytes, cut at a rune
// boundary, marking the cut.
func capText(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n[truncated]"
}

// safeUsage keeps u's numbers and drops a model name that could not travel in the
// envelope and a role that is not one of Usage's.
func safeUsage(u event.Usage) event.Usage {
	if page.SafeName(u.Model) != nil {
		u.Model = ""
	}
	if u.Role != event.RoleScribe {
		u.Role = ""
	}
	return u
}

// meta is the run's meta.json. One that cannot be read is reported and left out of
// the record, since the agent's run itself is over.
//
// A meta.json that is not a regular file is an error: the card parks (see refused).
func (t *ticker) meta(card string, r state.Run, ct *CardTick) (contract.Meta, error) {
	m, err := contract.ReadMeta(t.runDir(card, r.ID))
	if errors.Is(err, contract.ErrNotRegular) {
		return contract.Meta{}, err
	}
	if err != nil {
		ct.warn("run %s: %v; recorded without it", r.ID, err)
		return contract.Meta{}, nil
	}
	return m, nil
}

func opaque(run, name, raw string, ct *CardTick) string {
	h, dropped := event.OpaqueHex(raw)
	if dropped {
		ct.warn("run %s: meta.json %s is over %d bytes, so it was not stored", run, name, event.MaxOpaque)
	}
	return h
}

func textOf(name, s string) map[string]string {
	if s == "" {
		return nil
	}
	return map[string]string{name: s}
}

// killGroup kills what is left of p's agent group, under the guard against a reused
// pid. A zero Proc kills nothing.
func killGroup(p contract.Proc) error {
	return supervise.Reap(p)
}

func (t *ticker) runCheck(ctx context.Context, c state.Card, a RunCheck) error {
	if a.Stale != nil {
		if err := killGroup(*a.Stale); err != nil {
			return err
		}
	}
	dir := t.jobDir(c.ID, a.Job)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	argv, err := t.e.d.Board.Check(a.Check.Check)
	if err != nil {
		return err
	}
	in := contract.EnvInput{JobDir: dir, Workspace: a.Workspace, Allow: t.e.d.Config.Env["check:"+a.Check.Check]}
	if r := a.Run; r != nil {
		in.RunID, in.RunDir = r.ID, t.runDir(c.ID, r.ID)
	}
	spec, err := t.prepare(c, dir, a.Check.Params, in, argv, a.Timeout)
	if err != nil {
		return err
	}
	// Counted before the job starts: Launch writes spec.json first, so a supervisor that
	// fails leaves a job that holds the card's units. A running card holds them already.
	if c.Status == state.Idle {
		t.slots[c.ID] = slot{checkingSlot, t.e.weight(c.Step)}
	}
	_, sp := spantrace.Start(ctx, spantrace.Check)
	err = t.timed("launch", func() error { _, err := supervise.Launch(t.e.d.Supervisor, dir, spec); return err })
	sp.End()
	if err != nil {
		return err
	}
	if t.launched[c.ID] == nil {
		t.launched[c.ID] = map[JobID]bool{}
	}
	t.launched[c.ID][a.Job] = true
	t.at("check launched")
	return nil
}

// waitCheck waits for the job to end, up to a.Max, and counts the time against the
// tick's inline budget. It holds neither lock while it waits, since it only reads the
// job directory, which the check's own supervisor writes: a command can take the
// project lock meanwhile. It takes both back with no wait. If it cannot, the tick is
// over (errLockLost); else it recounts the other boards and rebuilds the slots, and the
// card's next refold sees what commands wrote.
func (t *ticker) waitCheck(ctx context.Context, c state.Card, a WaitCheck) error {
	if a.Max <= 0 {
		return nil
	}
	t.locks.release()
	t.at("check wait")
	waiting, sp := spantrace.Start(ctx, spantrace.Check)
	err := t.timed("waitCheck", func() error { return t.pollCheck(waiting, c, a) })
	sp.End()
	if lerr := t.afterWait(ctx, 0); lerr != nil {
		return lerr
	}
	return err
}

func (t *ticker) pollCheck(ctx context.Context, c state.Card, a WaitCheck) error {
	dir := t.jobDir(c.ID, a.Job)
	began := time.Now()
	defer func() { t.waited += time.Since(began) }()
	for end := began.Add(a.Max); time.Now().Before(end); {
		rf, err := readRun(dir, event.ProcID{})
		if err != nil {
			return err
		}
		mono, err := proc.Now()
		if err != nil {
			return err
		}
		if l := lifeOf(rf, Facts{Now: t.now(), Mono: mono}); l != starting && l != alive {
			if rf.Exit != nil {
				spantrace.Current(ctx).Add(spantrace.Exit, int64(rf.Exit.Code))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
	return nil
}

// recordCheck writes the job's result as check_result, then drops the job. A result
// other than pass keeps the job's stdout then stderr in a local feedback file named
// after the event, written first, and stores only the stdout's tail.
//
// The next agent gets the local file, so it sees the check's full, unredacted output:
// the stored copy is redacted by the server and would lose the very lines about a
// secret. Stderr never reaches the store, since it can carry an email or home paths
// that the server's sanitizer leaves alone.
func (t *ticker) recordCheck(ctx context.Context, c state.Card, a RecordCheck) error {
	dir := t.jobDir(c.ID, a.Job)
	failed := a.Result.Outcome != outcomePass
	var text map[string]string
	var output []byte
	if failed {
		stdout, err := readLog(filepath.Join(dir, stdoutLog))
		if err != nil {
			return err
		}
		stderr, err := readLog(filepath.Join(dir, stderrLog))
		if err != nil {
			return err
		}
		output = append(stdout, stderr...)
		text = textOf("output", tail(string(stdout), maxOutput))
	}
	d := event.CheckResultData{Phase: string(a.Job.Phase), Entry: a.Job.Entry, ForRun: a.ForRun, CheckRun: a.Result}
	ev := t.event(c, event.CheckResult, a.ForRun, d, text)
	if failed {
		path := feedbackFile(t.runs, c.ID, ev.ID)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, output, 0o600); err != nil {
			return err
		}
	}
	if err := t.append(ctx, ev); err != nil {
		return err
	}
	t.at("after check_result")
	return removeJob(dir)
}

// land ends the card with the job's result and the first line it printed, then drops
// the job. As in recordCheck, stderr never reaches the store. A crash before the event
// reads exit.json again; after it, row 0 drops the job.
func (t *ticker) land(ctx context.Context, c state.Card, a Land) error {
	dir := t.jobDir(c.ID, a.Job)
	stdout, err := readLog(filepath.Join(dir, stdoutLog))
	if err != nil {
		return err
	}
	line, _, _ := strings.Cut(string(stdout), "\n")
	d := event.CardDoneData{Landed: &a.Result}
	if err := t.append(ctx, t.event(c, event.CardDone, a.ForRun, d, textOf("output", tail(line, maxOutput)))); err != nil {
		return err
	}
	t.at("after card_done")
	return removeJob(dir)
}

// dropJob stops what is left of a job, through its supervisor so it writes exit.json,
// then removes the job's directory.
func dropJob(dir string, p contract.Proc) error {
	if err := supervise.Signal(dir, p); err != nil {
		return err
	}
	return removeJob(dir)
}

func removeJob(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	os.Remove(filepath.Dir(dir)) // the key's directory, once its last job is gone
	return nil
}

// feedbackText is the local file of why the card came back, or the text its event
// stored when there is none, or none that can be read.
func feedbackText(runs, card string, f state.Feedback) []byte {
	b, err := contract.ReadRegular(feedbackFile(runs, card, f.From), contract.MaxLog)
	if err != nil {
		return []byte(f.Text)
	}
	return b
}

func readLog(path string) ([]byte, error) {
	b, err := contract.ReadRegular(path, contract.MaxLog)
	if errors.Is(err, fs.ErrNotExist) {
		return []byte{}, nil
	}
	return b, err
}

// tail is the last n bytes of s, starting at a whole rune.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// supervisors is the Signaler that stops a run through its supervisor.
type supervisors struct{ runs string }

func (s supervisors) Signal(card string, r state.Run) error {
	dir := filepath.Join(s.runs, card, r.ID)
	p, err := contract.ReadProc(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		p = procOf(r, RunFacts{})
	case err != nil:
		return err
	}
	return supervise.Signal(dir, p)
}
