package cli

import (
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/lessons"
	"berimbau/internal/stats"
)

func TestLessonsTextListsNextChecksFirstWithinACount(t *testing.T) {
	// As lessons.Cluster orders them: by count, most first, then by key.
	groups := []lessons.Group{
		{Count: 3, Sample: "a", Checks: []string{"tests"}},
		{Count: 2, Sample: "b", Checks: []string{"tests"}},
		{Count: 2, Sample: "c"},
		{Count: 1, Sample: "d"},
	}
	var out strings.Builder
	if err := renderLessons(&out, []boardLessons{{path: "p", groups: groups}}, stats.Window{}, time.Hour, false); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(out.String(), "\n") {
		if s, ok := strings.CutPrefix(l, "  "); ok {
			got = append(got, s)
		}
	}
	if want := []string{"a", "c", "b", "d"}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
