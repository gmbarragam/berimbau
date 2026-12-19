package lessons_test

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/lessons"
	"berimbau/internal/stamp"
	"berimbau/internal/stats"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

var window = stats.Since(now, 72*time.Hour)

var seq int

// rec is one record of card at t, by a human who is the store's author.
func rec(card string, k event.Kind, t time.Time, data any, text map[string]string) eventlog.Record {
	seq++
	raw := json.RawMessage("{}")
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	return eventlog.Record{Event: event.Event{
		ID: fmt.Sprintf("e%04d", seq), TS: stamp.Of(t), Card: card, Kind: k,
		Actor: event.Actor{Kind: event.ActorHuman, ID: "github:ana"}, Data: raw, Text: text,
	}, Author: "ana"}
}

func hist(card string, rs ...eventlog.Record) eventlog.History {
	return eventlog.History{Card: card, Records: rs}
}

func reason(card string, k event.Kind, t time.Time, text string) eventlog.Record {
	return rec(card, k, t, nil, map[string]string{"reason": text})
}

func runEnded(card, outcome string, t time.Time) eventlog.Record {
	return rec(card, event.RunEnded, t, map[string]any{"outcome": outcome}, nil)
}

func approved(card string, t time.Time, note string) eventlog.Record {
	return rec(card, event.Approved, t, nil, map[string]string{"note": note})
}

var in = now.Add(-time.Hour)

func texts(rs []lessons.Reason) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Text)
	}
	return out
}

func TestCollectEmpty(t *testing.T) {
	if rs := lessons.Collect(nil, window); len(rs) != 0 {
		t.Fatalf("%v", rs)
	}
	if gs := lessons.Cluster(nil); len(gs) != 0 {
		t.Fatalf("%v", gs)
	}
}

func TestCollectKinds(t *testing.T) {
	hs := []eventlog.History{
		hist("a", reason("a", event.Rejected, in, "rej"), reason("a", event.Moved, in, "mov"),
			reason("a", event.Stopped, in, "stp"), reason("a", event.Cancelled, in, "can"),
			reason("a", event.Rejected, in, "")),
		hist("b", runEnded("b", "needs_human", in), approved("b", in, "answer")),
		hist("c", runEnded("c", "done", in), approved("c", in, "plain gate")),
		// needs_human, then a check result: no longer the latest
		hist("d", runEnded("d", "needs_human", in), rec("d", event.CheckResult, in, nil, nil), approved("d", in, "late")),
		// a second approved after the answer is a plain gate
		hist("e", runEnded("e", "needs_human", in), approved("e", in, "first"), approved("e", in, "second")),
		hist("f", runEnded("f", "needs_human", in), reason("f", event.Rejected, in, "no")),
	}
	got := texts(lessons.Collect(hs, window))
	want := []string{"rej", "mov", "stp", "can", "answer", "first", "no"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCollectWindow(t *testing.T) {
	hs := []eventlog.History{hist("a",
		reason("a", event.Rejected, window.From.Add(-time.Second), "before"),
		reason("a", event.Rejected, window.From, "at from"),
		reason("a", event.Rejected, window.To.Add(time.Second), "after to"),
	)}
	got := texts(lessons.Collect(hs, window))
	if want := []string{"at from", "after to"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCollectPeopleOnly(t *testing.T) {
	engine := reason("a", event.Rejected, in, "engine")
	engine.Actor = event.Actor{Kind: event.ActorEngine, ID: "engine"}
	other := reason("a", event.Rejected, in, "other human")
	other.Actor = event.Actor{Kind: event.ActorHuman, ID: "github:bob"}
	ok := reason("a", event.Rejected, in, "author")
	got := texts(lessons.Collect([]eventlog.History{hist("a", engine, other, ok)}, window))
	if want := []string{"author"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCollectDedupesEventID(t *testing.T) {
	r := reason("a", event.Rejected, in, "once")
	rs := lessons.Collect([]eventlog.History{hist("a", r), hist("a", r)}, window)
	if len(rs) != 1 {
		t.Fatalf("%v", rs)
	}
}

func TestNormalize(t *testing.T) {
	card := "01j9x3k4m5n6p7q8r9s0t1v2w3"
	for _, c := range []struct{ in, want string }{
		{"Missing DOC", "missing doc"},
		{"at a1b2c3d4e5f6 now", "at <sha> now"},
		{"card " + card + " failed", "card <card> failed"},
		{"branch card/" + card[:8] + " failed", "branch <card> failed"},
		{"see internal/x/y.go:12 now", "see <path> now"},
		{"3 tests failed", "<n> tests failed"},
		{"  a \t b  \n\n  c  ", "a b\nc"},
		{"deadbeef facade", "deadbeef facade"},
		{"", ""},
	} {
		if got := lessons.Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// card is a 26-character card id ending in the two characters id.
func card(id string) string { return "01j9x3k4m5n6p7q8r9s0t1v2" + id }

func reasons(texts ...string) []lessons.Reason {
	var rs []lessons.Reason
	for i, s := range texts {
		rs = append(rs, lessons.Reason{Card: fmt.Sprint("c", i), Kind: event.Rejected, Text: s, ID: fmt.Sprintf("e%02d", i)})
	}
	return rs
}

func TestGroupDifferOnlyInIDAndSha(t *testing.T) {
	rs := reasons("card "+card("ab")+" failed at 4157a24: missing doc", "card "+card("xy")+" failed at eb55bd4: missing doc")
	gs := lessons.Cluster(rs)
	if len(gs) != 1 || gs[0].Count != 2 || gs[0].First != "c0" || gs[0].Last != "c1" || gs[0].Caught() {
		t.Fatalf("%+v", gs)
	}
}

func TestGroupDifferent(t *testing.T) {
	gs := lessons.Cluster(reasons("the docs are missing", "wrong colour on the button"))
	if len(gs) != 2 || gs[0].Count != 1 || gs[1].Count != 1 {
		t.Fatalf("%+v", gs)
	}
}

func TestGroupSharedLine(t *testing.T) {
	gs := lessons.Cluster(reasons("first thing\nthe same long line here\nx", "other\nthe same long line here"))
	if len(gs) != 1 {
		t.Fatalf("shared long line: %+v", gs)
	}
	gs = lessons.Cluster(reasons("alpha\nshort", "beta\nshort"))
	if len(gs) != 2 {
		t.Fatalf("shared short line: %+v", gs)
	}
}

func TestGroupTokenOverlap(t *testing.T) {
	// 3 shared of 5 in all: 0.6
	if gs := lessons.Cluster(reasons("a b c d", "a b c e")); len(gs) != 1 {
		t.Fatalf("0.6: %+v", gs)
	}
	// 3 shared of 6 in all: 0.5
	if gs := lessons.Cluster(reasons("a b c d", "a b c e f")); len(gs) != 2 {
		t.Fatalf("under: %+v", gs)
	}
	if gs := lessons.Cluster(reasons("a b", "a b")); len(gs) != 2 {
		t.Fatalf("two tokens: %+v", gs)
	}
}

func TestGroupOrderDeterministic(t *testing.T) {
	rs := reasons("one thing went wrong here", "other thing broke entirely now", "one thing went wrong here",
		"zzz qqq www", "other thing broke entirely now", "one thing went wrong here")
	want := lessons.Cluster(rs)
	if want[0].Count != 3 || want[1].Count != 2 || want[2].Count != 1 {
		t.Fatalf("not sorted by count: %+v", want)
	}
	for i := range 20 {
		sh := append([]lessons.Reason(nil), rs...)
		rand.New(rand.NewSource(int64(i))).Shuffle(len(sh), func(a, b int) { sh[a], sh[b] = sh[b], sh[a] })
		if got := lessons.Cluster(sh); !reflect.DeepEqual(got, want) {
			t.Fatalf("shuffle %d: %+v != %+v", i, got, want)
		}
	}
	tie := lessons.Cluster(reasons("bbb bbb bbb", "aaa aaa aaa"))
	if tie[0].Key != "aaa aaa aaa" {
		t.Fatalf("tie not by key: %+v", tie)
	}
}

func fail(check, out string) eventlog.Record {
	return rec("x", event.CheckResult, in, map[string]any{"check": check, "outcome": "fail"}, map[string]string{"output": out})
}

func TestMarkQuotesCheckFailure(t *testing.T) {
	gs := lessons.Cluster(reasons("tests broke: --- FAIL: TestThing (0.01s) again"))
	lessons.Mark(gs, []lessons.Failure{{Check: "tests", Text: "ok\n--- FAIL: TestThing (0.02s)\n"}})
	if !gs[0].Caught() || !reflect.DeepEqual(gs[0].Checks, []string{"tests"}) {
		t.Fatalf("%+v", gs[0])
	}
}

func TestMarkNoCheck(t *testing.T) {
	gs := lessons.Cluster(reasons("tests broke: --- FAIL: TestThing (0.01s) again"))
	lessons.Mark(gs, []lessons.Failure{{Check: "tests", Text: "something else entirely"}})
	if gs[0].Caught() {
		t.Fatalf("%+v", gs[0])
	}
}

func TestMarkIgnoresUnknownCheck(t *testing.T) {
	hs := []eventlog.History{hist("x", fail("gone", "--- FAIL: TestThing (0.02s)"),
		rec("x", event.CheckResult, in, map[string]any{"check": "tests", "outcome": "pass"}, map[string]string{"output": "--- FAIL: TestThing (0.02s)"}),
		fail("tests", ""))}
	if fs := lessons.Failures(hs, []string{"tests"}); len(fs) != 0 {
		t.Fatalf("%+v", fs)
	}
	fs := lessons.Failures([]eventlog.History{hist("x", fail("tests", "boom boom boom"))}, []string{"tests"})
	if len(fs) != 1 || fs[0].Check != "tests" {
		t.Fatalf("%+v", fs)
	}
}

func TestMarkIgnoresShortLines(t *testing.T) {
	gs := lessons.Cluster(reasons("it said FAIL and 12 3 4 5 6 7 8 9 and /a/b /c/d"))
	lessons.Mark(gs, []lessons.Failure{{Check: "tests", Text: "FAIL\n12 3 4 5 6 7 8 9\n/a/b /c/d"}})
	if gs[0].Caught() {
		t.Fatalf("%+v", gs[0])
	}
}

func TestFailuresNotWindowBound(t *testing.T) {
	old := rec("x", event.CheckResult, now.Add(-90*24*time.Hour), map[string]any{"check": "tests", "outcome": "fail"}, map[string]string{"output": "old failure output"})
	if fs := lessons.Failures([]eventlog.History{hist("x", old)}, []string{"tests"}); len(fs) != 1 {
		t.Fatalf("%+v", fs)
	}
}

func TestFixtureStore(t *testing.T) {
	old := now.Add(-30 * 24 * time.Hour)
	hs := []eventlog.History{
		hist("a", reason("a", event.Rejected, in, "card "+card("ab")+" failed at 4157a24: missing doc line")),
		hist("b", reason("b", event.Rejected, in, "card "+card("xy")+" failed at eb55bd4: missing doc line")),
		hist("c", fail("tests", "building\n--- FAIL: TestWidget (0.31s)\nFAIL"),
			reason("c", event.Rejected, in, "see: --- FAIL: TestWidget (1.50s)")),
		hist("d", reason("d", event.Rejected, old, "card "+card("ma")+" failed at 4157a24: missing doc line")),
	}
	gs := lessons.Cluster(lessons.Collect(hs, window))
	lessons.Mark(gs, lessons.Failures(hs, []string{"tests"}))
	if len(gs) != 2 {
		t.Fatalf("%+v", gs)
	}
	if gs[0].Count != 2 || gs[0].Caught() || gs[0].First != "a" || gs[0].Last != "b" {
		t.Fatalf("repeated group: %+v", gs[0])
	}
	if gs[1].Count != 1 || !reflect.DeepEqual(gs[1].Checks, []string{"tests"}) || !strings.Contains(gs[1].Sample, "TestWidget") {
		t.Fatalf("caught group: %+v", gs[1])
	}
}

// BenchmarkMark is a board with many groups and long check outputs. The cost must follow
// the failures' text, not that times the groups.
func BenchmarkMark(b *testing.B) {
	var rs []lessons.Reason
	for i := range 100 {
		word := strings.Repeat(string(rune('a'+i%26)), 4+i/26)
		rs = append(rs, lessons.Reason{Card: "c", ID: fmt.Sprintf("%03d", i), Kind: event.Rejected, Text: word + " is wrong in " + word + "ly"})
	}
	gs := lessons.Cluster(rs)
	output := strings.Repeat("ok  \tberimbau/internal/engine\t12.3s\n", 200)
	fs := slices.Repeat([]lessons.Failure{{Check: "tests", Text: output}}, 20)
	b.ReportMetric(float64(len(gs)), "groups")
	for b.Loop() {
		lessons.Mark(gs, fs)
	}
}
