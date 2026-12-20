package page

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/stamp"
)

const (
	card = "01kbz7aaaaaaaaaaaaaaaaaaaa"
	run  = "01kbz8bbbbbbbbbbbbbbbbbbbb"
)

var (
	ts    = stamp.Of(time.Date(2026, 12, 3, 14, 2, 11, 123456789, time.UTC))
	runID = run
	// A SHA-256 repository's tree and a SHA-1 commit: the two lengths git ids take.
	tree   = "4b825dc642cb6eb9a060e54bf8d69288fbee49044b825dc642cb6eb9a060e54b"
	commit = "e83c5163316f89bfbde7d9ab23ca2e25604af290"
)

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// sample returns an event of kind k with every field and text section filled.
func sample(k event.Kind, text string) event.Event {
	checks := []event.CheckRun{{Check: "lint", Index: 0, Outcome: "pass", Code: 0, Ms: 12}}
	data := map[event.Kind]any{
		event.CardCreated: event.CardCreatedData{Step: "fix", StepOwner: "github:ana"},
		event.StepEntered: event.StepEnteredData{From: "plan", Cause: "01kbz8cccccccccccccccccccc", StepOwner: "github:ana"},
		event.Moved:       event.MovedData{From: "plan", To: "fix", StepOwner: "github:ana"},
		event.Claimed: event.ClaimedData{Slot: "3-1", Agent: "coder", Entry: 0, Attempt: 2, ResumeOf: &runID,
			Enter: checks, When: checks},
		event.RunStarted: event.RunStartedData{Agent: "coder", AgentSHA256: strings.Repeat("ab", 32), Attempt: 1,
			Supervisor: event.ProcID{PID: 4242, Start: "3f0c9b1e-7a52-4d0e-9a6b-1c2d3e4f5a6b:123456789"},
			PGID:       4243, StartedAt: ts, Deadline: ts.Add(time.Hour)},
		event.Resumed: event.RunStartedData{Agent: "coder", Attempt: 1, ResumeOf: &runID, StartedAt: ts, Deadline: ts},
		event.RunEnded: event.RunEndedData{Outcome: "failed", ExitCode: 137, Signal: "kill", Agent: "coder",
			Attempt: 2, StartedAt: ts, EndedAt: ts.Add(time.Minute), DurationMs: 60000,
			Usage:     &event.Usage{TokensIn: 10, TokensOut: 20, CacheRead: 3, CacheWrite: 4, Cost: 0.25, Model: "opus"},
			ResumeHex: "7431", FingerprintHex: "00ff"},
		event.RunLimited: event.RunEndedData{Outcome: event.OutcomeLimited},
		event.CheckResult: event.CheckResultData{Phase: "exit", Entry: 0, ForRun: &runID,
			CheckRun: event.CheckRun{Check: "review", Index: 1, Outcome: "fail", Code: 1, Ms: 84120}},
		event.Interrupted: event.InterruptedData{Reason: "supervisor_dead", Agent: "coder", ResumeHex: "7431"},
		event.Parked:      event.ParkedData{Status: "awaiting_human", Reason: "attempts_exhausted"},
		event.CardDone:    event.CardDoneData{},
		event.Stopped:     event.StoppedData{Run: &runID},
		event.Cancelled:   event.CancelledData{},
		event.Steered:     event.SteeredData{Run: runID},
		event.Allowed:     event.AllowedData{Paths: []string{".berimbau/checks/tests"}},
		event.Taken:       event.TakenData{Scope: "card", Flow: tree, Epoch: card},
		event.Approved:    event.ApprovedData{Epoch: card, Run: &runID, FingerprintHex: "00ff"},
		event.Rejected:    event.RejectedData{Epoch: card, From: "review", To: "plan", StepOwner: "github:ana"},
		event.Assigned:    event.AssignedData{To: "github:ana", Scope: "step", Epoch: card},
		event.FlowVersionSet: event.FlowVersionSetData{Tree: tree, Commit: commit, Prev: strings.Repeat("ab", 20),
			MinEngine: "0.2.0"},
	}[k]
	id := "01kbz8q4aaaaaaaaaaaaaaaaaa"
	if k == event.CardCreated {
		id = card
	}
	e := event.Event{
		ID: id, TS: ts, Card: card, Kind: k, Step: "fix", Run: &runID,
		Actor:  event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop", Checkout: "a7d73cf459c3585b"},
		Engine: "0.1.0", Flow: "9f2c1e0d", Data: mustJSON(data), Text: map[string]string{},
	}
	if k.People() {
		e.Actor.Kind, e.Actor.ID = event.ActorHuman, "github:ana"
	}
	if k.Board() {
		e.Card, e.Step, e.Run = "", "", nil
	}
	for _, name := range event.TextNames(k) {
		e.Text[name] = name + ": " + text
	}
	return e
}

func mustEncode(t *testing.T, e event.Event) Page {
	t.Helper()
	p, err := Encode(e)
	if err != nil {
		t.Fatalf("Encode %s: %v", e.Kind, err)
	}
	return p
}

func envelopeOf(t *testing.T, e event.Event) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRoundTripEveryKind(t *testing.T) {
	for _, k := range event.Kinds() {
		e := sample(k, "line one\n\n```go\nx := 1\n```\ntrailing  \n")
		p := mustEncode(t, e)
		got, err := Decode(p.Path, p.Body)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if again := mustEncode(t, got); again.Body != p.Body || !reflect.DeepEqual(again, p) {
			t.Errorf("%s: re-encoded page differs\n%s\n---\n%s", k, p.Body, again.Body)
		}
		if !reflect.DeepEqual(got.Text, e.Text) && len(e.Text) > 0 {
			t.Errorf("%s: text = %q, want %q", k, got.Text, e.Text)
		}
	}
}

func TestEncodeShapesThePage(t *testing.T) {
	p := mustEncode(t, sample(event.RunEnded, "x"))
	want := Page{
		Path:     "cards/" + card + "/events/01kbz8q4aaaaaaaaaaaaaaaaaa.md",
		Kind:     "berimbau.run_ended",
		Abstract: "run_ended fix attempt 2 failed",
		Tier:     "semantic",
		Tags:     []string{"berimbau", "card:" + card, "step:fix", "run:" + run},
		Pinned:   true,
	}
	p.Body = ""
	if !reflect.DeepEqual(p, want) {
		t.Errorf("page = %+v\nwant   %+v", p, want)
	}
	c := mustEncode(t, sample(event.Claimed, "x"))
	if c.Path != "cards/"+card+"/claims/3-1.md" || c.Abstract != "claimed fix by laptop" {
		t.Errorf("claim page = %s, %q", c.Path, c.Abstract)
	}
	if first := strings.SplitN(c.Body, "\n", 2)[0]; first != "# claimed · fix · 01kbz8q4aaaaaaaaaaaaaaaaaa" {
		t.Errorf("H1 = %q", first)
	}
}

func TestEncodeShapesPeopleAndBoardPages(t *testing.T) {
	const id = "01kbz8q4aaaaaaaaaaaaaaaaaa"
	cardTags := []string{"berimbau", "card:" + card, "step:fix", "run:" + run}
	for _, c := range []struct {
		kind               event.Kind
		path, h1, abstract string
		tags               []string
	}{
		{event.Taken, EventPath(card, id), "# taken · fix · " + id, "taken fix by laptop consent card", cardTags},
		{event.Approved, EventPath(card, id), "# approved · fix · " + id, "approved fix by github:ana", cardTags},
		{event.Rejected, EventPath(card, id), "# rejected · review · " + id, "rejected review to plan by github:ana", cardTags},
		{event.Assigned, EventPath(card, id), "# assigned · fix · " + id, "assigned step to github:ana", cardTags},
		{event.FlowVersionSet, "board/events/" + id + ".md", "# flow_version_set · board · " + id,
			"flow_version_set 4b825dc642cb min_engine 0.2.0", []string{"berimbau", "board"}},
	} {
		p := mustEncode(t, sample(c.kind, "x"))
		if h1 := strings.SplitN(p.Body, "\n", 2)[0]; p.Path != c.path || h1 != c.h1 || p.Abstract != c.abstract ||
			!reflect.DeepEqual(p.Tags, c.tags) {
			t.Errorf("%s: path %s, H1 %q, abstract %q, tags %q", c.kind, p.Path, h1, p.Abstract, p.Tags)
		}
	}
	e := sample(event.Assigned, "x")
	e.Data = mustJSON(event.AssignedData{Scope: "card"})
	if p := mustEncode(t, e); p.Abstract != "assigned card to none" {
		t.Errorf("clearing assignment: abstract %q", p.Abstract)
	}
}

func TestParsePathBoardLayout(t *testing.T) {
	const id = "01kbz8q4aaaaaaaaaaaaaaaaaa"
	if c, claim, name, ok := ParsePath(BoardEventPath(id)); !ok || c != "" || claim || name != id {
		t.Errorf("board path = %q %v %q %v, want card \"\" and name %s", c, claim, name, ok, id)
	}
	for _, path := range []string{EventPath(card, id), ClaimPath(card, "3-1")} {
		if c, _, _, ok := ParsePath(path); !ok || c != card {
			t.Errorf("%s parsed as card %q, %v: a card path is never a board path", path, c, ok)
		}
	}
	for _, path := range []string{"board/events/x/y.md", "board/claims/" + id + ".md", "cards//events/" + id + ".md", "board/" + id + ".md"} {
		if c, _, _, ok := ParsePath(path); ok {
			t.Errorf("%s parsed (card %q)", path, c)
		}
	}
	board := mustEncode(t, sample(event.FlowVersionSet, "x"))
	if _, err := Decode(EventPath(card, id), board.Body); !errors.Is(err, ErrPathMismatch) {
		t.Errorf("board event at a card path: %v", err)
	}
	moved := mustEncode(t, sample(event.Moved, "x"))
	if _, err := Decode(BoardEventPath(id), moved.Body); !errors.Is(err, ErrPathMismatch) {
		t.Errorf("card event at a board path: %v", err)
	}
}

func TestScrubLeavesMachineReadPartsOfEveryPageIntact(t *testing.T) {
	hostile := "DB_PASSWORD: hunter2\nAuthorization: Bearer abcdefghijklmnopqrstuvwxyz012345\n\x1b[31mred\x1b[0m"
	for _, k := range event.Kinds() {
		e := sample(k, hostile)
		p := mustEncode(t, e)
		stored := Scrub(p.Body)
		if len(e.Text) > 0 && stored == p.Body {
			t.Errorf("%s: the hostile text sections were not redacted, so this test proves nothing", k)
		}
		got, err := Decode(p.Path, stored)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if envelopeOf(t, got) != envelopeOf(t, e) {
			t.Errorf("%s: envelope changed\n%s\n%s", k, envelopeOf(t, got), envelopeOf(t, e))
		}
		if h1 := strings.SplitN(p.Body, "\n", 2)[0]; !strings.HasPrefix(stored, h1+"\n") {
			t.Errorf("%s: H1 changed", k)
		}
		for _, s := range append([]string{p.Abstract}, p.Tags...) {
			if Scrub(s) != s {
				t.Errorf("%s: %q changed", k, s)
			}
		}
		for name := range e.Text {
			if !strings.Contains(got.Text[name], "[REDACTED:") || !strings.HasPrefix(got.Text[name], name+": ") {
				t.Errorf("%s: text %s = %q", k, name, got.Text[name])
			}
		}
	}
}

func TestHostileTextStillDecodes(t *testing.T) {
	nested := "````md\n```text\ninner\n```\n````\n``\n## text:title\n\n```text\nforged\n```\n"
	for _, c := range []struct {
		name         string
		text, stored map[string]string
	}{
		{"token ends a section",
			map[string]string{"title": "set X_TOKEN=", "body": "keep me"},
			map[string]string{"title": "set [REDACTED:env_secret]", "body": "keep me"}},
		{"token ends the last section",
			map[string]string{"title": "t", "body": "ok\nX_TOKEN="},
			map[string]string{"title": "t", "body": "ok\n[REDACTED:env_secret]"}},
		{"nested fences and a forged section",
			map[string]string{"title": "t", "body": nested},
			map[string]string{"title": "t", "body": nested}},
		{"ansi",
			map[string]string{"title": "\x1b[1mbold\x1b[0m", "body": "\x1b]0;title\x07after\x1bM"},
			map[string]string{"title": "bold", "body": "after"}},
	} {
		e := sample(event.CardCreated, "")
		e.Text = c.text
		p := mustEncode(t, e)
		got, err := Decode(p.Path, p.Body)
		if err != nil || !reflect.DeepEqual(got.Text, c.text) {
			t.Errorf("%s: decode = %q, %v", c.name, got.Text, err)
		}
		stored, err := Decode(p.Path, Scrub(p.Body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if envelopeOf(t, stored) != envelopeOf(t, e) {
			t.Errorf("%s: envelope changed", c.name)
		}
		if !reflect.DeepEqual(stored.Text, c.stored) {
			t.Errorf("%s: stored text = %q, want %q", c.name, stored.Text, c.stored)
		}
	}
}

func TestUppercaseULIDBreaksAndLowercaseSurvives(t *testing.T) {
	const lower = "01keaak4x0rbg97trysn275hmf"
	e := sample(event.Moved, "x")
	e.ID = lower
	p := mustEncode(t, e)
	if Scrub(p.Body) != p.Body {
		t.Fatal("a lowercase ULID page was rewritten")
	}
	if _, err := Decode(p.Path, Scrub(p.Body)); err != nil {
		t.Fatal(err)
	}

	upper := strings.ToUpper(lower)
	upperPath := strings.ReplaceAll(p.Path, lower, upper)
	stored := Scrub(strings.ReplaceAll(p.Body, lower, upper))
	if !strings.Contains(stored, "[REDACTED:meta_token]") {
		t.Fatalf("uppercase ULID in the 01KEAA window survived: %s", stored)
	}
	if _, err := Decode(upperPath, stored); err == nil {
		t.Error("a page whose id the sanitizer redacted decoded")
	}
	e.ID = upper
	if _, err := Encode(e); err == nil {
		t.Error("Encode accepted an uppercase ULID")
	}
}

func TestEncodeRefusesAStepTheSanitizerRewrites(t *testing.T) {
	e := sample(event.RunEnded, "x")
	e.Step = "task-breakdown-and-plan"
	_, err := Encode(e)
	if err == nil {
		t.Fatal("Encode accepted step task-breakdown-and-plan")
	}
	for _, want := range []string{"the H1", "the envelope", `tag "step:task-breakdown-and-plan"`, "the abstract",
		`api_key rule matches "sk-breakdown-and-plan"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

func TestOpaqueTokensRoundTripThroughHexAndScrub(t *testing.T) {
	tokens := []string{
		"eyJhbGciOiJIUzI1NiJ9.eyJzZXNzaW9uIjoiYWJjZGVmIn0.c2lnbmF0dXJlLXZhbHVlLWhlcmU",
		"eyJzZXNzaW9uIjogIjNmMGM5YjFlLTdhNTItNGQwZS05YTZiLTFjMmQzZTRmNWE2YiIsICJ0dXJuIjogN30=",
		"SESSION_KEY=3f0c9b1e;turn=7",
		"session-token: 3f0c9b1e7a524d0e",
	}
	for _, tok := range tokens {
		if Scrub(tok) == tok {
			t.Fatalf("%q survives Scrub as is, so it does not test the hex path", tok)
		}
		h, dropped := event.OpaqueHex(tok)
		if dropped {
			t.Fatal("dropped")
		}
		for _, k := range []event.Kind{event.RunEnded, event.Interrupted} {
			e := sample(k, "")
			e.Text = map[string]string{"resume": tok}
			var d map[string]any
			_ = json.Unmarshal(e.Data, &d)
			d["resume_hex"] = h
			if k == event.RunEnded {
				d["fingerprint_hex"] = h
			}
			e.Data = mustJSON(d)
			p := mustEncode(t, e)
			got, err := Decode(p.Path, Scrub(p.Body))
			if err != nil {
				t.Fatal(err)
			}
			var back struct {
				ResumeHex      string `json:"resume_hex"`
				FingerprintHex string `json:"fingerprint_hex"`
			}
			_ = json.Unmarshal(got.Data, &back)
			for _, hx := range []string{back.ResumeHex, back.FingerprintHex} {
				if hx == "" && k == event.Interrupted {
					continue
				}
				if raw, err := event.FromHex(hx); err != nil || raw != tok {
					t.Errorf("%s: %q came back as %q, %v", k, tok, raw, err)
				}
			}
		}
	}
}

func TestLintAcceptsEveryDataStruct(t *testing.T) {
	for _, k := range event.Kinds() {
		d, _ := event.NewData(k)
		if err := Lint(d); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

func TestLintRefuses(t *testing.T) {
	type inner struct {
		Key string `json:"api_key"`
	}
	for name, c := range map[string]struct {
		v    any
		want string
	}{
		"token key": {struct {
			T string `json:"resume_token"`
		}{}, "resume_token"},
		"credentials key": {struct {
			C int `json:"db_credentials"`
		}{}, "_credentials"},
		"key behind nil ptr": {struct {
			P *inner `json:"p"`
		}{}, "api_key"},
		"key in empty slice": {struct {
			S []inner `json:"s"`
		}{}, "api_key"},
		"map": {struct {
			M map[string]int `json:"m"`
		}{}, "map"},
		"uppercase value":    {event.MovedData{From: "Plan", To: "fix"}, `"Plan"`},
		"free text value":    {event.ParkedData{Status: "failed", Reason: "it broke"}, `"it broke"`},
		"uppercase hex":      {event.InterruptedData{ResumeHex: "ABCD"}, "resume_hex"},
		"hex over the cap":   {event.InterruptedData{ResumeHex: strings.Repeat("00", event.MaxOpaque+1)}, "resume_hex"},
		"bad value in slice": {event.ClaimedData{Enter: []event.CheckRun{{Check: "a b"}}}, "enter[0].check"},
		"bad embedded value": {event.CheckResultData{CheckRun: event.CheckRun{Outcome: "FAIL"}}, "data.outcome"},
	} {
		if err := Lint(c.v); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %s", name, err, c.want)
		}
	}
}

func TestDecodeChecksThePath(t *testing.T) {
	p := mustEncode(t, sample(event.Moved, "x"))
	other := "cards/" + card + "/events/01kbz8q4bbbbbbbbbbbbbbbbbb.md"
	if _, err := Decode(other, p.Body); !errors.Is(err, ErrPathMismatch) {
		t.Errorf("wrong id: %v", err)
	}
	if _, err := Decode("cards/"+card+"/claims/3-1.md", p.Body); !errors.Is(err, ErrPathMismatch) {
		t.Errorf("event at a claim path: %v", err)
	}
	c := mustEncode(t, sample(event.Claimed, "x"))
	if _, err := Decode("cards/"+card+"/claims/3-2.md", c.Body); !errors.Is(err, ErrPathMismatch) {
		t.Errorf("wrong slot: %v", err)
	}
	if _, err := Decode("notes/x.md", p.Body); !errors.Is(err, ErrUnknownLayout) {
		t.Errorf("foreign path: %v", err)
	}
	if _, err := Decode(p.Path, "# just prose"); !errors.Is(err, ErrUndecodable) {
		t.Errorf("no envelope: %v", err)
	}
}

func TestDecodeKeepsUnknownKindsAndFields(t *testing.T) {
	p := mustEncode(t, sample(event.Moved, "x"))
	body := strings.Replace(p.Body, `"kind":"moved"`, `"kind":"card_edited"`, 1)
	body = strings.Replace(body, `"to":"fix"`, `"to":"fix","by":"octo"`, 1)
	got, err := Decode(p.Path, body)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != event.CardEdited || !strings.Contains(string(got.Data), `"by":"octo"`) {
		t.Errorf("kind %s, data %s", got.Kind, got.Data)
	}
}

func TestSafeName(t *testing.T) {
	if err := SafeName("fix"); err != nil {
		t.Errorf("fix: %v", err)
	}
	err := SafeName("task-breakdown-and-plan")
	if err == nil || !strings.Contains(err.Error(), `"ta[REDACTED:api_key]"`) || !strings.Contains(err.Error(), "sk-breakdown-and-plan") {
		t.Errorf("task-breakdown-and-plan: %v", err)
	}
	if err := SafeName("Fix"); err == nil || !strings.Contains(err.Error(), "must match") {
		t.Errorf("Fix: %v", err)
	}
}
