package engine_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/spantrace"
)

func TestHookSpanHasExit(t *testing.T) {
	b := newBench(t, wsBoard, map[string]string{"ws": "exit 3", "agents/work": "true", "checks/look": "true", "checks/made": "true"})
	b.newCard("")
	dir := t.TempDir()
	t.Setenv("BERIMBAU_TRACE", dir)
	spantrace.Reset()
	t.Cleanup(spantrace.Reset)
	b.tick()
	spantrace.Flush()
	paths, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	hooks := 0
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), ".berimbau") {
			t.Errorf("a trace file holds a path of the board")
		}
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var s struct {
				Name  string           `json:"name"`
				Attrs map[string]int64 `json:"attrs"`
			}
			if err := json.Unmarshal([]byte(l), &s); err != nil {
				t.Fatalf("line %q: %v", l, err)
			}
			if s.Name != string(spantrace.Hook) {
				continue
			}
			hooks++
			if s.Attrs[string(spantrace.Exit)] != 3 {
				t.Errorf("hook exit = %d, want 3", s.Attrs[string(spantrace.Exit)])
			}
		}
	}
	if hooks == 0 {
		t.Error("no hook span")
	}
}
