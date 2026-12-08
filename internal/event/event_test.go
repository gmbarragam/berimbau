package event

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"berimbau/internal/stamp"
)

func valid() Event {
	id := "01kbz7aaaaaaaaaaaaaaaaaaaa"
	return Event{
		ID: id, TS: stamp.Of(time.Date(2026, 12, 3, 14, 2, 11, 0, time.UTC)), Card: id, Kind: CardCreated, Step: "fix",
		Actor:  Actor{Kind: ActorHuman, ID: "github:octo", Machine: "laptop"},
		Engine: "0.1.0", Flow: "9f2c", Data: json.RawMessage(`{"step":"fix"}`),
		Text: map[string]string{"title": "T", "body": "B"},
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(valid()); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		edit func(*Event)
		want string
	}{
		"uppercase id":     {func(e *Event) { e.ID = strings.ToUpper(e.ID); e.Card = e.ID }, "lowercase ULID"},
		"step charset":     {func(e *Event) { e.Step = "Fix" }, "step"},
		"reserved kind":    {func(e *Event) { e.Kind = CardEdited }, "reserved"},
		"unknown kind":     {func(e *Event) { e.Kind = "nope" }, "unknown kind"},
		"unknown data key": {func(e *Event) { e.Data = json.RawMessage(`{"step":"fix","x":1}`) }, "unknown field"},
		"data not object":  {func(e *Event) { e.Data = nil }, "JSON object"},
		"unknown text":     {func(e *Event) { e.Text["output"] = "x" }, `text section "output"`},
		"actor kind":       {func(e *Event) { e.Actor.Kind = "robot" }, "actor kind"},
		"actor checkout":   {func(e *Event) { e.Actor.Checkout = "/home/ana/proj" }, "actor checkout"},
		"card not own id":  {func(e *Event) { e.Card = "01kbz7bbbbbbbbbbbbbbbbbbbb" }, "own id"},
		"run not a ulid":   {func(e *Event) { r := "run-1"; e.Run = &r }, "run"},
	} {
		e := valid()
		e.Text = map[string]string{"title": "T"}
		c.edit(&e)
		if err := Validate(e); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, c.want)
		}
	}
}

func TestEveryWritableKindHasDataAndOnlyReservedOnesDoNot(t *testing.T) {
	for _, k := range Kinds() {
		if _, ok := NewData(k); !ok || k.Reserved() {
			t.Errorf("%s: writable kinds need a data struct", k)
		}
	}
	for _, k := range []Kind{MemberAdded, CardEdited} {
		if k.Writable() || !k.Reserved() {
			t.Errorf("%s must be reserved", k)
		}
	}
}

func boardEvent() Event {
	return Event{
		ID: "01kbz7aaaaaaaaaaaaaaaaaaaa", TS: stamp.Of(time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)), Kind: FlowVersionSet,
		Actor:  Actor{Kind: ActorHuman, ID: "github:octo", Machine: "laptop"},
		Engine: "0.1.0", Flow: "9f2c", Data: json.RawMessage(`{"tree":"ab","commit":"cd","prev":"","min_engine":""}`),
	}
}

func TestValidateBoardAndCardKinds(t *testing.T) {
	if err := Validate(boardEvent()); err != nil {
		t.Fatalf("a board event with no card, step or run: %v", err)
	}
	run := "01kbz7bbbbbbbbbbbbbbbbbbbb"
	for name, edit := range map[string]func(*Event){
		"board kind with a card": func(e *Event) { e.Card = "01kbz7cccccccccccccccccccc" },
		"board kind with a step": func(e *Event) { e.Step = "fix" },
		"board kind with a run":  func(e *Event) { e.Run = &run },
	} {
		e := boardEvent()
		edit(&e)
		if err := Validate(e); err == nil || !strings.Contains(err.Error(), "board kind") {
			t.Errorf("%s: err = %v, want a board-kind refusal", name, err)
		}
	}
	for _, k := range []Kind{Taken, Approved, Rejected, Assigned, Moved} {
		e := valid()
		e.Kind, e.Card, e.Text = k, "", nil
		e.Data = json.RawMessage(`{}`)
		if err := Validate(e); err == nil || !strings.Contains(err.Error(), "card") {
			t.Errorf("%s without a card: err = %v, want a card refusal", k, err)
		}
	}
}

func TestOpaqueHex(t *testing.T) {
	tok := "SESSION_KEY=3f0c9b1e;turn=7"
	h, dropped := OpaqueHex(tok)
	if dropped || !IsHex(h) {
		t.Fatalf("OpaqueHex(%q) = %q, %v", tok, h, dropped)
	}
	if back, err := FromHex(h); err != nil || back != tok {
		t.Errorf("FromHex = %q, %v", back, err)
	}
	if h, dropped := OpaqueHex(strings.Repeat("x", MaxOpaque)); dropped || h == "" {
		t.Error("a value at the cap must be kept")
	}
	if h, dropped := OpaqueHex(strings.Repeat("x", MaxOpaque+1)); !dropped || h != "" {
		t.Error("a value over the cap must be dropped and flagged")
	}
	if _, err := FromHex("ABCD"); err == nil {
		t.Error("uppercase hex must be refused")
	}
}

func TestRunEndedBeforeStepFiveStillDecodes(t *testing.T) {
	old := `{"outcome":"done","exit_code":0,"signal":"","agent":"a","agent_sha256":"","attempt":1,` +
		`"started_at":"2026-12-03T10:00:00Z","ended_at":"2026-12-03T10:01:00Z","duration_ms":60000,"usage":null,` +
		`"resume_hex":"","fingerprint_hex":""}`
	d, err := DecodeData(RunEnded, json.RawMessage(old))
	if err != nil {
		t.Fatal(err)
	}
	if r := d.(*RunEndedData); r.Outcome != "done" || r.Models != nil {
		t.Fatalf("old run_ended = %+v", r)
	}
	e := valid()
	e.Kind, e.Run, e.Data = RunEnded, &e.ID, json.RawMessage(old)
	e.Text = map[string]string{"resume": "r", "summary": "s", "decisions": "d", "changes": "c", "card": "k"}
	if err := Validate(e); err != nil {
		t.Fatalf("run_ended with every step-5 section: %v", err)
	}
	e.Text = map[string]string{"session": "x"}
	if err := Validate(e); err == nil {
		t.Fatal("run_ended accepted a text section outside its set")
	}
}

func TestUsageRole(t *testing.T) {
	var old, scribe Usage
	if err := json.Unmarshal([]byte(`{"tokens_in":1,"cost":0.5,"model":"m"}`), &old); err != nil || old.Role != "" {
		t.Fatalf("usage without role = %+v, %v", old, err)
	}
	if err := json.Unmarshal([]byte(`{"tokens_in":1,"cost":0.5,"model":"m","role":"scribe"}`), &scribe); err != nil || scribe.Role != RoleScribe {
		t.Fatalf("scribe usage = %+v, %v", scribe, err)
	}
	if b, _ := json.Marshal(old); strings.Contains(string(b), "role") {
		t.Errorf("the agent's own row writes a role: %s", b)
	}
}
