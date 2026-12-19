package engine_test

import (
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/page"
	"berimbau/internal/store/filestore"
)

// cardBench is a board of three cards whose store a fresh engine reads through a List
// counter: no warm Memo, no vouching Stamp.
func cardBench(t *testing.T, redact bool) (*bench, *countedPages, []string) {
	t.Helper()
	b := newBench(t, oneSlowStep, map[string]string{"agents/wait": waiting})
	var cardIDs []string
	for i := range 3 {
		c, err := engine.Open(b.deps).New(ctx, "card "+string(rune('a'+i)), "")
		if err != nil {
			t.Fatal(err)
		}
		cardIDs = append(cardIDs, c.ID)
	}
	counted := &countedPages{Pages: b.files}
	if redact {
		// What ai-memory does to a page: it redacts it on the way in, and its Pages
		// carry no Stamp the engine could vouch with.
		counted.Pages = &filestore.Store{Root: filepath.Join(b.root, ".berimbau", "store"), Author: "github:ana", Scrub: page.Scrub}
	}
	b.deps.Pages = counted
	return b, counted, cardIDs
}

func TestCardListsOnce(t *testing.T) {
	t.Parallel()
	b, counted, cards := cardBench(t, false)
	v, err := b.engine().Card(ctx, cards[1])
	if err != nil {
		t.Fatal(err)
	}
	if v.Card.ID != cards[1] || counted.list != 1 {
		t.Fatalf("Card(%s) = %s with %d List calls, want 1", cards[1], v.Card.ID, counted.list)
	}
}

func TestCardListsOnceByPrefix(t *testing.T) {
	t.Parallel()
	b, counted, cards := cardBench(t, false)
	prefix := cards[2][:len(cards[2])-1]
	for _, other := range cards[:2] {
		if strings.HasPrefix(other, prefix) {
			t.Skip("ids share the longest prefix")
		}
	}
	v, err := b.engine().Card(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if v.Card.ID != cards[2] || counted.list != 1 {
		t.Fatalf("Card(%s) = %s with %d List calls, want 1", prefix, v.Card.ID, counted.list)
	}
}

func TestCardListsOnceAiMemory(t *testing.T) {
	t.Parallel()
	b, counted, cards := cardBench(t, true)
	v, err := b.engine().Card(ctx, cards[0])
	if err != nil {
		t.Fatal(err)
	}
	if v.Card.ID != cards[0] || counted.list != 1 {
		t.Fatalf("Card on a redacting store = %s with %d List calls, want 1", v.Card.ID, counted.list)
	}
}

func TestCardErrorsListOnce(t *testing.T) {
	t.Parallel()
	b, counted, cards := cardBench(t, false)
	common := 0
	for common < len(cards[0]) && cards[0][common] == cards[1][common] {
		common++
	}
	ambiguous := cards[0][:common]
	for _, c := range []struct {
		ref   string
		want  string
		lists int
	}{
		{"nomatch", `no card "nomatch"`, 1},
		{ambiguous, `card "` + ambiguous + `" is ambiguous: `, 1},
		{"  ", "no card given", 0},
	} {
		counted.list = 0
		_, err := b.engine().Card(ctx, c.ref)
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("Card(%q) error = %v, want %q", c.ref, err, c.want)
		}
		if counted.list != c.lists {
			t.Errorf("Card(%q) made %d List calls, want %d", c.ref, counted.list, c.lists)
		}
	}
}
