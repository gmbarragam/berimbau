package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const docsLine = "docs check: the README has no usage section"

// lessonsJSON is the --json of lessons.
type lessonsJSON struct {
	Since  string           `json:"since"`
	From   string           `json:"from"`
	To     string           `json:"to"`
	Boards []map[string]any `json:"boards"`
}

func lessonsOf(t *testing.T, r *repo, args ...string) lessonsJSON {
	t.Helper()
	var s lessonsJSON
	if err := json.Unmarshal([]byte(r.ok(append([]string{"lessons", "--json"}, args...)...)), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// lessonsBoard is a board whose docs check always fails, with three cards parked for a
// person and rejected: two with reasons that differ only in a card id and a sha, one
// quoting the check's output. It returns the repo and the card ids.
func lessonsBoard(t *testing.T) (*repo, []string) {
	t.Helper()
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	r.put(".berimbau/board.toml", "[defaults]\nmax_attempts = 1\non_exhausted = \"awaiting_human\"\n\n"+
		"[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\nexit = [{ check = \"docs\" }]\n")
	r.put(".berimbau/agents/ok", "#!/bin/sh\ntrue\n")
	r.put(".berimbau/checks/docs", "#!/bin/sh\necho '"+docsLine+"'\nexit 1\n")
	r.commit("the board")
	r.ok("update", "--yes")
	var ids []string
	for _, title := range []string{"a", "b", "c"} {
		var c struct{ ID string }
		if err := json.Unmarshal([]byte(r.ok("add", title, "--json")), &c); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	r.ok("tick")
	// The first tick only launches. The docs check has failed, and left the output that
	// marks a group as caught, once a tick has run after the agents ended.
	nothingLeft(t, filepath.Join(r.root, ".berimbau", "runs"))
	r.ok("tick")
	r.ok("back", ids[0], "card "+ids[0]+" failed at 4157a24: missing documentation")
	r.ok("back", ids[1], "card "+ids[1]+" failed at eb55bd4: missing documentation")
	r.ok("back", ids[2], "it said: "+docsLine)
	return r, ids
}

// pairOrder reads first and last of the first group and requires them to be a and b in
// either order.
func pairOrder(t *testing.T, groups any, a, b string) (string, string) {
	t.Helper()
	gs, _ := groups.([]any)
	if len(gs) == 0 {
		t.Fatalf("no groups: %v", groups)
	}
	g, _ := gs[0].(map[string]any)
	f, _ := g["first"].(string)
	l, _ := g["last"].(string)
	if !(f == a && l == b) && !(f == b && l == a) {
		t.Fatalf("first %s last %s, want %s and %s", f, l, a, b)
	}
	return f, l
}

func TestLessonsNoBoards(t *testing.T) {
	r := newRepo(t)
	if out := r.ok("lessons"); out != "no boards registered (berimbau init registers one)\n" {
		t.Fatalf("output %q", out)
	}
	if out := r.ok("lessons", "--json"); !strings.Contains(out, `"boards": []`) {
		t.Fatalf("output %q", out)
	}
}

func TestLessonsJSONShape(t *testing.T) {
	if !isolate(t) {
		return
	}
	r, ids := lessonsBoard(t)
	s := lessonsOf(t, r, "--since", "72h")
	if s.Since != "72h0m0s" || len(s.Boards) != 1 || s.Boards[0]["path"] != r.root {
		t.Fatalf("%+v", s)
	}
	// first and last follow the event ids of the two rejections, which are minted in
	// separate processes and do not sort in the order the test ran them: take the
	// order from the output and check it is one of the two.
	first, last := pairOrder(t, s.Boards[0]["groups"], ids[0], ids[1])
	sha := map[string]string{ids[0]: "4157a24", ids[1]: "eb55bd4"}
	want := []any{
		map[string]any{"count": 2.0, "first": first, "last": last, "checks": []any{}, "caught": false,
			"kinds": map[string]any{"rejected": 2.0}, "sample": "card " + first + " failed at " + sha[first] + ": missing documentation"},
		map[string]any{"count": 1.0, "first": ids[2], "last": ids[2], "checks": []any{"docs"}, "caught": true,
			"kinds": map[string]any{"rejected": 1.0}, "sample": "it said: " + docsLine},
	}
	if got := s.Boards[0]["groups"]; !reflect.DeepEqual(got, any(want)) {
		t.Fatalf("groups:\n%v\nwant:\n%v", got, want)
	}
}

func TestLessonsTextShowsNextCheck(t *testing.T) {
	if !isolate(t) {
		return
	}
	r, ids := lessonsBoard(t)
	out := r.ok("lessons", "--since", "72h")
	first, last := ids[0], ids[1]
	if !strings.Contains(out, "first "+first[:8]+" last "+last[:8]) {
		first, last = last, first
	}
	for _, want := range []string{
		"2 x  first " + first[:8] + " last " + last[:8] + "  no check  next check\n",
		"1 x  first " + ids[2][:8] + " last " + ids[2][:8] + "  caught by docs\n  it said: " + docsLine + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "next check") != 1 {
		t.Fatalf("output:\n%s", out)
	}
}

func TestLessonsMarkdownCheckCatches(t *testing.T) {
	if !isolate(t) {
		return
	}
	r, _ := lessonsBoard(t)
	toml, err := os.ReadFile(filepath.Join(r.root, ".berimbau", "board.toml"))
	if err != nil {
		t.Fatal(err)
	}
	r.put(".berimbau/board.toml", "runner = \"fake\"\n"+string(toml))
	r.put(".berimbau/runners/fake", "#!/bin/sh\ntrue\n")
	if err := os.Remove(filepath.Join(r.root, ".berimbau", "checks", "docs")); err != nil {
		t.Fatal(err)
	}
	r.put(".berimbau/checks/docs.md", "Is the README complete?\n")
	if out := r.ok("lessons"); !strings.Contains(out, "caught by docs\n") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestLessonsBoardTomlDoesNotLoad(t *testing.T) {
	if !isolate(t) {
		return
	}
	r, _ := lessonsBoard(t)
	r.put(".berimbau/board.toml", "not toml")
	out, _, code := r.run("lessons")
	if code != 1 || !strings.Contains(out, r.root+": error: board:") {
		t.Fatalf("exit %d, output:\n%s", code, out)
	}
}

func TestLessonsNoGroups(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	if out := r.ok("lessons"); !strings.Contains(out, "no repeated reasons\n") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestLessonsMissingBoard(t *testing.T) {
	rs := two(t)
	if err := os.RemoveAll(filepath.Join(rs[0].root, ".berimbau")); err != nil {
		t.Fatal(err)
	}
	out := rs[1].ok("lessons")
	if !strings.Contains(out, rs[0].root+": missing") || !strings.Contains(out, rs[1].root+"\nwindow:") {
		t.Fatalf("output:\n%s", out)
	}
	s := lessonsOf(t, rs[1])
	if s.Boards[0]["missing"] != true || s.Boards[1]["groups"] == nil {
		t.Fatalf("%v", s.Boards)
	}
}

func TestLessonsBadSince(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	for _, v := range []string{"0", "x"} {
		out, errOut, code := r.run("lessons", "--since", v)
		if code != 1 || out != "" || !strings.Contains(errOut, "usage: berimbau lessons [--since <duration>] [--json]") {
			t.Errorf("--since %q: exit %d, stdout %q, stderr %q", v, code, out, errOut)
		}
	}
}

func TestLessonsWritesNothing(t *testing.T) {
	if !isolate(t) {
		return
	}
	r, _ := lessonsBoard(t)
	cfg := os.Getenv("BERIMBAU_CONFIG")
	before := [][]string{storeFiles(t, filepath.Dir(cfg)), storeFiles(t, r.root)}
	r.ok("lessons")
	r.ok("lessons", "--json", "--since", "1d")
	after := [][]string{storeFiles(t, filepath.Dir(cfg)), storeFiles(t, r.root)}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("files changed:\n%v\n%v", before, after)
	}
}

func TestLessonsHelp(t *testing.T) {
	r := newRepo(t)
	a, _, _ := r.run("help", "lessons")
	b, _, _ := r.run("lessons", "--help")
	if a == "" || a != b || !strings.HasPrefix(a, "usage: berimbau lessons [--since <duration>] [--json]") {
		t.Fatalf("help lessons:\n%s\nlessons --help:\n%s", a, b)
	}
	if o, _, _ := r.run("help"); !strings.Contains(o, "berimbau lessons [--since <duration>] [--json]") {
		t.Fatalf("overview:\n%s", o)
	}
}
