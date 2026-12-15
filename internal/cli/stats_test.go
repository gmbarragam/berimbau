package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// statsJSON is the --json of stats.
type statsJSON struct {
	Since  string           `json:"since"`
	From   string           `json:"from"`
	To     string           `json:"to"`
	Boards []map[string]any `json:"boards"`
}

func statsOf(t *testing.T, r *repo, args ...string) statsJSON {
	t.Helper()
	var s statsJSON
	if err := json.Unmarshal([]byte(r.ok(append([]string{"stats", "--json"}, args...)...)), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// statsBoard is a board with three cards: one stopped, one cancelled, one moved.
func statsBoard(t *testing.T) *repo {
	t.Helper()
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	r.publish()
	ids := map[string]string{}
	for _, title := range []string{"a", "b", "c"} {
		r.ok("add", "--no-take", title)
	}
	out := r.ok("status", "--json")
	var st struct {
		Cards []struct{ ID, Title string } `json:"cards"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	for _, c := range st.Cards {
		ids[c.Title] = c.ID
	}
	r.ok("stop", ids["a"], "pause")
	r.ok("cancel", ids["b"], "not needed")
	r.ok("move", ids["c"], "build", "skip the plan")
	return r
}

func TestStatsDefaultsToSevenDays(t *testing.T) {
	if !isolate(t) {
		return
	}
	r := statsBoard(t)
	if s := statsOf(t, r); s.Since != "168h0m0s" {
		t.Fatalf("since %q", s.Since)
	}
}

func TestStatsSinceAcceptsDays(t *testing.T) {
	if !isolate(t) {
		return
	}
	r := statsBoard(t)
	for arg, want := range map[string]string{"7d": "168h0m0s", "72h": "72h0m0s", "1d": "24h0m0s"} {
		if s := statsOf(t, r, "--since", arg); s.Since != want {
			t.Errorf("--since %s: since %q, want %q", arg, s.Since, want)
		}
	}
}

func TestStatsSinceRejectsZeroNegativeGarbage(t *testing.T) {
	r := statsBoard(t)
	for _, v := range []string{"0", "0h", "0d", "-5h", "-1d", "soon", "d", ""} {
		out, errOut, code := r.run("stats", "--since", v)
		if code != 1 || out != "" || !strings.Contains(errOut, "usage: berimbau stats [--since <duration>] [--json]") {
			t.Errorf("--since %q: exit %d, stdout %q, stderr %q", v, code, out, errOut)
		}
	}
}

// pages lists every file under the store, with its size.
func storeFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			fi, _ := d.Info()
			out = append(out, p+" "+fi.ModTime().String()+" "+string(rune(fi.Size())))
		}
		return nil
	})
	slices.Sort(out)
	return out
}

func TestStatsWritesNoEvent(t *testing.T) {
	r := statsBoard(t)
	cfg := os.Getenv("BERIMBAU_CONFIG")
	before := [][]string{storeFiles(t, filepath.Dir(cfg)), storeFiles(t, r.root)}
	r.ok("stats")
	r.ok("stats", "--json", "--since", "1d")
	after := [][]string{storeFiles(t, filepath.Dir(cfg)), storeFiles(t, r.root)}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("files changed:\n%v\n%v", before, after)
	}
}

func TestStatsJSONShape(t *testing.T) {
	r := statsBoard(t)
	s := statsOf(t, r)
	if len(s.Boards) != 1 {
		t.Fatalf("%d boards", len(s.Boards))
	}
	var keys []string
	for k := range s.Boards[0] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"attempts_exhausted", "auto_merges", "cancelled", "cards_with_runs", "created", "done",
		"max_runs_per_card", "moves", "path", "rejections", "reverts", "runs", "stops"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	b := s.Boards[0]
	if b["path"] != r.root || b["created"] != 3.0 || b["cancelled"] != 1.0 || b["moves"] != 1.0 || b["stops"] != 1.0 ||
		b["rejections"] != 0.0 || b["done"] != 0.0 || b["runs"] != 0.0 {
		t.Fatalf("counts %v", b)
	}
	if rs, ok := b["reverts"].([]any); !ok || len(rs) != 0 {
		t.Fatalf("reverts %v", b["reverts"])
	}
	from, err1 := time.Parse(time.RFC3339, s.From)
	to, err2 := time.Parse(time.RFC3339, s.To)
	if err1 != nil || err2 != nil || to.Sub(from) != 7*24*time.Hour {
		t.Fatalf("window %s .. %s", s.From, s.To)
	}
}

func TestStatsNoBoardsRegistered(t *testing.T) {
	r := newRepo(t)
	if out := r.ok("stats"); out != "no boards registered (berimbau init registers one)\n" {
		t.Fatalf("output %q", out)
	}
}

func TestStatsText(t *testing.T) {
	r := statsBoard(t)
	lines := strings.Split(strings.TrimRight(r.ok("stats", "--since", "72h"), "\n"), "\n")
	if !strings.HasPrefix(lines[1], "window: ") || !strings.HasSuffix(lines[1], " (72h0m0s)") {
		t.Fatalf("window line %q", lines[1])
	}
	lines[1] = "window: <from> .. <to> (72h0m0s)"
	want := []string{r.root, "window: <from> .. <to> (72h0m0s)", "created: 3", "done: 0", "cancelled: 1",
		"runs: 0 over 0 cards (mean 0.0, max 0)", "rejections: 0", "moves: 1", "stops: 1", "attempts exhausted: 0",
		"reverts of auto-merges: 0 of 0 auto-merges"}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("output:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestStatsRevertsUnknownKeepsTheCounts(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	r.publish()
	r.ok("add", "--no-take", "a")
	r.git("update-ref", "-d", "refs/heads/main") // no commit left to read
	out := r.ok("stats")
	if !strings.Contains(out, "created: 1\n") || !strings.Contains(out, "reverts: unknown (no main branch)\n") {
		t.Fatalf("output:\n%s", out)
	}
	if b := statsOf(t, r).Boards[0]; b["created"] != 1.0 || b["reverts_error"] != "no main branch" {
		t.Fatalf("%v", b)
	}
}

func TestStatsMissingBoardDoesNotStopOthers(t *testing.T) {
	rs := two(t)
	if err := os.RemoveAll(filepath.Join(rs[0].root, ".berimbau")); err != nil {
		t.Fatal(err)
	}
	out := rs[1].ok("stats")
	if !strings.Contains(out, rs[0].root+": missing") || !strings.Contains(out, rs[1].root+"\nwindow:") {
		t.Fatalf("output:\n%s", out)
	}
	s := statsOf(t, rs[1])
	if s.Boards[0]["missing"] != true || s.Boards[1]["created"] != 1.0 {
		t.Fatalf("%v", s.Boards)
	}
}

func TestWindowOverTwoBoardsKeptApart(t *testing.T) {
	rs := two(t)
	rs[1].ok("add", "--no-take", "second card in b")
	s := statsOf(t, rs[1])
	if len(s.Boards) != 2 || s.Boards[0]["path"] != rs[0].root || s.Boards[0]["created"] != 1.0 ||
		s.Boards[1]["path"] != rs[1].root || s.Boards[1]["created"] != 2.0 {
		t.Fatalf("%v", s.Boards)
	}
}

func TestStatsStoreUnavailableExits3(t *testing.T) {
	rs := two(t)
	bad := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(bad, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "other.toml")
	write(t, cfg, "identity = \"github:ana\"\nmachine = \"laptop\"\n[store]\nroot = \""+bad+"\"\n", 0o644)
	reg := registry(t)
	reg.Boards[0].Config = cfg
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	out, _, code := rs[1].run("stats")
	if code != 3 || !strings.Contains(out, rs[0].root+": error") || !strings.Contains(out, rs[1].root+"\nwindow:") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestStatsHelp(t *testing.T) {
	r := newRepo(t)
	a, _, _ := r.run("help", "stats")
	b, _, _ := r.run("stats", "--help")
	if a == "" || a != b || !strings.HasPrefix(a, "usage: berimbau stats [--since <duration>] [--json]") {
		t.Fatalf("help stats:\n%s\nstats --help:\n%s", a, b)
	}
}
