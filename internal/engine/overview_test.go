package engine_test

import (
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
)

// overview is Overview's views by card id.
func (b *bench) overview(mine bool) map[string]engine.View {
	b.t.Helper()
	o, err := b.engine().Overview(ctx, mine)
	if err != nil {
		b.t.Fatal(err)
	}
	out := map[string]engine.View{}
	for _, v := range o.Cards {
		out[v.Card.ID] = v
	}
	return out
}

func TestOverviewShortUniqueUnderMine(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\n", nil)
	mine := b.newCard("").ID
	hidden, err := engine.Open(b.deps).New(ctx, "not taken", "")
	if err != nil {
		t.Fatal(err)
	}
	shared := 0
	for mine[shared] == hidden.ID[shared] {
		shared++
	}
	views := b.overview(true)
	if len(views) != 1 {
		t.Fatalf("--mine lists %d cards", len(views))
	}
	short := views[mine].Short
	if len(short) != max(8, shared+1) || !strings.HasPrefix(mine, short) {
		t.Fatalf("Short = %q of %s, hidden %s", short, mine, hidden.ID)
	}
	if v, err := b.engine().Card(ctx, short); err != nil || v.Card.ID != mine {
		t.Fatalf("card %s = %q, %v", short, v.Card.ID, err)
	}
}

func TestOverviewShortOfRoom(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\n", map[string]string{"agents/wait": oneByOne})
	release(t, b)
	b.deps.Config.ReserveAfter = wait(0)
	running := b.newCard("").ID
	b.tick()
	one, two := b.newCard("").ID, b.newCard("").ID
	held, err := engine.Open(b.deps).New(ctx, "not taken", "")
	if err != nil {
		t.Fatal(err)
	}
	b.want("running idle idle idle", running, one, two, held.ID)
	for _, id := range []string{running, one, two, held.ID} {
		write(t, b.waitingFile(id), stampText(time.Now().Add(-time.Hour))+"\n")
	}
	views := b.overview(false)
	for id, want := range map[string]struct{ short, reserves bool }{
		one: {true, true}, two: {true, false}, running: {}, held.ID: {},
	} {
		if v := views[id]; v.ShortOfRoom != want.short || (v.ReservedSince != nil) != want.reserves {
			t.Errorf("card %s (%s): ShortOfRoom %v, ReservedSince %v, want %+v", id, v.Card.Status, v.ShortOfRoom, v.ReservedSince, want)
		}
	}
}
