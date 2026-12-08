package stamp_test

import (
	"encoding/json"
	"testing"
	"time"

	"berimbau/internal/stamp"
)

func TestWallJSONMatchesTime(t *testing.T) {
	for name, at := range map[string]time.Time{
		"zero":     {},
		"utc":      time.Date(2026, 12, 4, 9, 8, 7, 123456789, time.UTC),
		"offset":   time.Date(2026, 12, 4, 9, 8, 7, 0, time.FixedZone("x", -(3*3600+1800))),
		"time.Now": time.Now(),
	} {
		want, err := json.Marshal(at)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(stamp.Of(at))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s: marshal = %s, %v, want %s", name, got, err, want)
		}
		var back stamp.Wall
		if err := json.Unmarshal(got, &back); err != nil || !back.Equal(stamp.Of(at)) {
			t.Errorf("%s: unmarshal = %v, %v, want %v", name, back, err, at)
		}
	}
}

func TestWallJSONRejectsGarbage(t *testing.T) {
	for _, in := range []string{`"x"`, `42`} {
		var w stamp.Wall
		if err := json.Unmarshal([]byte(in), &w); err == nil {
			t.Errorf("unmarshal %s = %v, want an error", in, w)
		}
	}
	var w stamp.Wall
	if err := json.Unmarshal([]byte(`null`), &w); err != nil || !w.IsZero() {
		t.Errorf("unmarshal null = %v, %v, want zero and no error", w, err)
	}
}

func TestWallOmitzero(t *testing.T) {
	got, err := json.Marshal(struct {
		At stamp.Wall `json:"at,omitzero"`
	}{})
	if err != nil || string(got) != `{}` {
		t.Fatalf("marshal = %s, %v, want {}", got, err)
	}
}
