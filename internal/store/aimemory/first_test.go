package aimemory

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFirstAcrossAClockStep: the server lists versions by created_at, its wall clock.
// After a clock step back, a later version (here a forged overwrite) lists as the
// oldest. First must still return the version that replaced nothing.
func TestFirstAcrossAClockStep(t *testing.T) {
	const (
		real   = "01a24c28-0f34-75d0-ab40-4243185b4206"
		forged = "01a24c28-1056-75d0-ab40-425396b315bd"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch {
		case strings.Contains(r.URL.Path, "/pages/"):
			out = map[string]any{"id": forged, "path": "p.md", "kind": "berimbau.test", "pinned": true,
				"created_at": "2026-12-06T16:20:23.476254Z", "updated_at": "2026-12-06T16:20:15.766319Z",
				"body_markdown": "# forged\n"}
		case r.URL.Query().Get("to") == real:
			out = map[string]any{"diff": map[string]any{"from": nil, "to": map[string]any{"id": real},
				"status": "changed", "hunks": []any{map[string]any{"lines": []any{
					map[string]any{"op": "+", "text": "# A"}, map[string]any{"op": "+", "text": "body"}}}}}}
		case r.URL.Query().Get("to") == forged:
			out = map[string]any{"diff": map[string]any{"from": map[string]any{"id": real}, "to": map[string]any{"id": forged},
				"status": "changed", "hunks": []any{}}}
		default: // newest first by created_at: the forged one stepped back 8 s
			out = map[string]any{"total": 2, "versions": []any{
				map[string]any{"id": real, "title": "A", "created_at": "2026-12-06T16:20:23.476254Z", "body_chars": 9},
				map[string]any{"id": forged, "title": "forged", "created_at": "2026-12-06T16:20:15.766319Z", "body_chars": 9},
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	s := &Store{URL: srv.URL, Workspace: "w", Project: "p", Key: "aim_test"}
	v, err := s.First(t.Context(), "p.md")
	if err != nil || v.ID != real || v.Body != "# A\nbody\n" {
		t.Fatalf("First = %+v, %v; want version %s with body %q", v, err, real, "# A\nbody\n")
	}
}
