package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// runsView is a card with one ended run per pair of outcome and summary.
func runsView(t *testing.T, ended ...[2]string) engine.View {
	t.Helper()
	v := engine.View{Card: state.Card{ID: "card1", Step: "build", Status: state.Idle, Body: "the body"}}
	add := func(k event.Kind, run string, data any, text map[string]string) {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		e := event.Event{ID: fmt.Sprintf("%026d", len(v.Records)+1), Card: "card1", Kind: k, Step: "build", Data: raw}
		if run != "" {
			e.Run = &run
		}
		record := eventlog.Record{Event: e}
		record.Text = text
		v.Records = append(v.Records, record)
	}
	add(event.CardCreated, "", event.CardCreatedData{Step: "build"}, map[string]string{"title": "t"})
	for i, r := range ended {
		add(event.RunEnded, fmt.Sprintf("run%d", i), event.RunEndedData{Outcome: r[0], Attempt: i + 1,
			DurationMs: int64(i+1) * 1000}, map[string]string{"summary": r[1]})
	}
	return v
}

func threeRuns(t *testing.T, last string) engine.View {
	return runsView(t, [2]string{"done", "first"}, [2]string{"timeout", ""}, [2]string{"needs_human", last})
}

func cardOut(t *testing.T, v engine.View, width int) string {
	t.Helper()
	var b strings.Builder
	if err := cardText(&b, v, width); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// runsSection is the lines under "runs:".
func runsSection(t *testing.T, out string) []string {
	t.Helper()
	_, rest, ok := strings.Cut(out, "\nruns:\n")
	if !ok {
		t.Fatalf("no runs section:\n%s", out)
	}
	section, _, _ := strings.Cut(rest, "\n\n")
	return strings.Split(section, "\n")
}

func TestCardTextRuns(t *testing.T) {
	out := cardOut(t, threeRuns(t, "which port?"), 0)
	want := []string{
		"  build  attempt 1  done         1s  first",
		"  build  attempt 2  timeout      2s",
		"  build  attempt 3  needs_human  3s  which port?",
	}
	if got := runsSection(t, out); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("runs:\n got %q\nwant %q", got, want)
	}
	if body, runs, events := strings.Index(out, "the body"), strings.Index(out, "\nruns:\n"), strings.Index(out, "\nevents:\n"); body > runs || runs > events {
		t.Errorf("runs is not between the body and events:\n%s", out)
	}
}

func TestCardTextRunsCutToWidth(t *testing.T) {
	long := strings.Repeat("é€", 250)
	v := runsView(t, [2]string{"done", long}, [2]string{"timeout", long})
	for _, line := range runsSection(t, cardOut(t, v, 40)) {
		if n := utf8.RuneCountInString(line); n > 40 {
			t.Errorf("%d runes: %q", n, line)
		}
		if !strings.HasPrefix(line, "  build") || !strings.HasSuffix(line, "…") {
			t.Errorf("lost its indent or its …: %q", line)
		}
	}
	for _, line := range runsSection(t, cardOut(t, v, 200)) {
		if n := utf8.RuneCountInString(line); n != 200 {
			t.Errorf("a wide terminal is filled: %d runes: %q", n, line)
		}
	}
	for _, line := range runsSection(t, cardOut(t, v, 0)) {
		if n := strings.Count(line, "é") + strings.Count(line, "€") + strings.Count(line, "…"); n != maxAgentLine {
			t.Errorf("summary of %d runes, want %d: %q", n, maxAgentLine, line)
		}
	}
	runsSection(t, cardOut(t, v, 1))
}

func TestCardTextRunsCleansAgentText(t *testing.T) {
	lines := runsSection(t, cardOut(t, runsView(t, [2]string{"done", "a\tb\x1b[31mc"}), 0))
	if len(lines) != 1 || strings.IndexFunc(lines[0], unicode.IsControl) >= 0 || !strings.HasSuffix(lines[0], "ab[31mc") {
		t.Errorf("runs: %q", lines)
	}
}

func TestCardTextNoRuns(t *testing.T) {
	if out := cardOut(t, runsView(t), 0); strings.Contains(out, "runs:") {
		t.Errorf("a card with no runs has a section:\n%s", out)
	}
}

func TestCardJSONRuns(t *testing.T) {
	long := strings.Repeat("x", 3*maxAgentLine)
	decode := func(v engine.View) map[string]any {
		var b strings.Builder
		if err := render(&b, v, true); err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		if err := json.Unmarshal([]byte(b.String()), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := decode(threeRuns(t, long))
	got, err := json.Marshal(out["runs"])
	if err != nil {
		t.Fatal(err)
	}
	// Marshal sorts a map's keys.
	want := `[{"attempt":1,"duration_ms":1000,"outcome":"done","step":"build","summary":"first"},` +
		`{"attempt":2,"duration_ms":2000,"outcome":"timeout","step":"build","summary":""},` +
		`{"attempt":3,"duration_ms":3000,"outcome":"needs_human","step":"build","summary":"` + long + `"}]`
	if string(got) != want {
		t.Errorf("runs:\n got %s\nwant %s", got, want)
	}
	for _, key := range []string{"events", "skipped", "body", "id"} {
		if _, ok := out[key]; !ok {
			t.Errorf("card --json lost %q", key)
		}
	}
	if runs, ok := decode(runsView(t))["runs"].([]any); !ok || len(runs) != 0 {
		t.Errorf("a card with no runs: runs = %#v, want []", runs)
	}
}
