package cli_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStatusShowsReservation: status marks the one card that reserves, under it and in
// --json, and no other.
func TestStatusShowsReservation(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	config := func(extra string) {
		write(t, filepath.Join(p.root, "config.toml"), "identity = \"github:ana\"\nmachine = \"laptop\"\n"+extra, 0o644)
	}
	mustRun := func(args ...string) string {
		t.Helper()
		out, errOut, code := p.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
		}
		return out
	}
	mustRun("update", "--yes")
	var untaken, first, second card
	p.ok(&untaken, "add", "--no-take", "not taken")
	p.ok(&first, "add", "--no-take", "first")
	p.ok(&second, "add", "--no-take", "second")
	mustRun("take", first.ID)
	mustRun("take", second.ID)
	waits := func(id string, since time.Time) {
		write(t, filepath.Join(p.root, ".berimbau", "runs", id, "waiting-since"), since.UTC().Format(time.RFC3339Nano)+"\n", 0o644)
	}

	// reserved asserts which card is marked, by both outputs, with and without --mine.
	reserved := func(when, id string, since time.Time) {
		t.Helper()
		for _, args := range [][]string{{"status"}, {"status", "--mine"}} {
			var got struct{ Cards []map[string]any }
			p.ok(&got, args...)
			var marked []string
			for _, c := range got.Cards {
				if at, ok := c["reserved_since"]; ok {
					marked = append(marked, c["id"].(string))
					if want := since.UTC().Format(time.RFC3339); at != want {
						t.Fatalf("%s: %v reserved_since = %v, want %s", when, args, at, want)
					}
				}
			}
			out := mustRun(args...)
			if id == "" {
				if len(marked) != 0 || strings.Contains(out, "reserved since") {
					t.Fatalf("%s: %v marks %v\n%s", when, args, marked, out)
				}
				continue
			}
			lines := strings.Split(out, "\n")
			// The rows are newest first, and the ids are cut: the marked card is the one whose
			// row is above the line.
			want := "      waiting for room (reserved since " + since.Local().Format("15:04") + ")"
			at := slices.Index(lines, want)
			if !slices.Equal(marked, []string{id}) || strings.Count(out, "reserved since") != 1 || at < 1 ||
				!strings.HasPrefix(id, strings.Fields(lines[at-1])[0]) {
				t.Fatalf("%s: %v marks %v, want %s with %q\n%s", when, args, marked, id, want, out)
			}
		}
	}

	hourAgo := time.Now().Add(-time.Hour)
	reserved("nothing waits", "", time.Time{})
	waits(first.ID, time.Now())
	reserved("before the deadline", "", time.Time{})
	waits(first.ID, hourAgo)
	waits(second.ID, hourAgo)
	reserved("two past the deadline", first.ID, hourAgo.Add(10*time.Minute))
	// A card not taken here is held, so what is left of its wait reserves nothing.
	waits(untaken.ID, hourAgo)
	reserved("a leftover file of an untaken card", first.ID, hourAgo.Add(10*time.Minute))
	config("reserve_after = \"0\"\n")
	reserved("strict", first.ID, hourAgo)
	config("reserve_after = \"off\"\n")
	reserved("off", "", time.Time{})
	config("")
	mustRun("stop", first.ID)
	mustRun("stop", second.ID)
	reserved("stopped cards with leftover files", "", time.Time{})
}
