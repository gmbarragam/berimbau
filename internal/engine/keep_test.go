package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

const keptBoard = `[[step]]
id = "fix"
enter = [{ check = "ready" }]
agents = [{ name = "no", when = [{ check = "never" }] }, { name = "ok", when = [{ check = "ready" }] }]
exit = [{ check = "ready" }, { check = "twice" }]
`

func TestCheckExitIsKept(t *testing.T) {
	t.Parallel()
	b := newBench(t, keptBoard, map[string]string{"agents/ok": "true", "agents/no": "true",
		"checks/ready": "true", "checks/never": "exit 1",
		"checks/twice": `[ -e "$OUT/a" ] || { : > "$OUT/a"; exit 75; }; [ -e "$OUT/b" ] || { : > "$OUT/b"; exit 1; }`})
	id := b.newCard("").ID
	b.until(id, "done", is(state.Done))

	h, err := (&eventlog.Log{Pages: b.deps.Pages}).Load(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, r := range h.Records {
		switch r.Kind {
		case event.Claimed:
			want = append(want, r.ID+"-enter-0.json", r.ID+"-when-0.json", r.ID+"-when-1.json")
		case event.CheckResult:
			index := "0"
			if strings.Contains(string(r.Data), `"check":"twice"`) {
				index = "1"
			}
			want = append(want, r.ID+"-exit-"+index+".json")
		}
	}
	dir := filepath.Join(b.root, ".berimbau", "runs", id, "checks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
		ex, err := contract.ReadKept(filepath.Join(dir, e.Name()))
		if err != nil || ex.Resources == nil {
			t.Errorf("%s: err %v, resources %+v", e.Name(), err, ex.Resources)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("records %v, want %v", got, want)
	}
}

func TestKeptCheckRecordFailureOnlyWarns(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"lint\"\nexit = [{ check = \"ready\" }]\n", map[string]string{"checks/ready": "true"})
	id := b.newCard("").ID
	// A file where the records' directory goes.
	runs := filepath.Join(b.root, ".berimbau", "runs", id)
	if err := os.MkdirAll(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, "checks"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var warned bool
	for range 20 {
		for _, ct := range b.tick().Cards {
			if ct.Err != nil {
				t.Fatal(ct.Err)
			}
			warned = warned || strings.Contains(strings.Join(ct.Warnings, "\n"), "resource numbers are lost")
		}
		if warned {
			break
		}
	}
	b.until(id, "done", is(state.Done))
	if !warned {
		t.Error("no warning")
	}
}
