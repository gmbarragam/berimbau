package engine_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/store"
)

// backedUp is a filled board's backup and the pages it was made of.
func backedUp(t *testing.T) (engine.BackedUp, map[string]string) {
	t.Helper()
	p := copyProject(t)
	p.fill(t)
	b, err := p.engine().Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return b, dump(t, p.pages)
}

func ready() error { return nil }

// failing refuses the page at path; it is safe for concurrent writers.
type failing struct {
	store.Pages
	path string
}

func (f *failing) Create(ctx context.Context, n store.NewPage) error {
	if n.Path == f.path {
		return store.ErrUnavailable
	}
	return f.Pages.Create(ctx, n)
}

func TestRestoreWritesEveryEvent(t *testing.T) {
	b, want := backedUp(t)
	if b.Cards != 2 || len(b.Unfinished) != 1 || len(b.Running) != 0 {
		t.Errorf("cards %d, unfinished %v, running %v", b.Cards, b.Unfinished, b.Running)
	}
	p := copyProject(t)
	for _, wantWritten := range []int{len(want), 0} {
		r, err := p.engine().Restore(ctx, b.File, ready)
		if err != nil || r.Restored != wantWritten || r.Already != len(want)-wantWritten {
			t.Fatalf("%+v, %v; want %d restored", r, err, wantWritten)
		}
		if got := dump(t, p.pages); !maps.Equal(got, want) {
			t.Fatalf("the restored pages differ: %d, want %d", len(got), len(want))
		}
	}
}

func TestBackupNamesARunningCard(t *testing.T) {
	p := copyProject(t)
	c := p.add(t, "a card", "")
	p.claim(t, c)
	b, err := p.engine().Backup(ctx)
	if err != nil || !slices.Equal(b.Running, []string{c.ID}) {
		t.Errorf("running %v, %v; want %s", b.Running, err, c.ID)
	}
}

func TestRestoreFinishesWhatAFailureLeft(t *testing.T) {
	b, want := backedUp(t)
	p := copyProject(t)
	whole := p.deps.Pages
	p.deps.Pages = &failing{Pages: whole, path: b.Pages[len(b.Pages)/2].Path}
	r, err := p.engine().Restore(ctx, b.File, ready)
	if !errors.Is(err, store.ErrUnavailable) || !strings.Contains(err.Error(), "run the same command to go on") {
		t.Fatalf("%+v, %v", r, err)
	}
	if left := len(dump(t, p.pages)); left != r.Restored || left == len(want) {
		t.Fatalf("%d pages there, %d reported, %d in the backup", left, r.Restored, len(want))
	}
	p.deps.Pages = whole
	if _, err := p.engine().Restore(ctx, b.File, ready); err != nil {
		t.Fatal(err)
	}
	if got := dump(t, p.pages); !maps.Equal(got, want) {
		t.Errorf("the restored pages differ: %d, want %d", len(got), len(want))
	}
}

// TestRestoreRefusesBeforeWriting: each refusal leaves the board as it was.
func TestRestoreRefusesBeforeWriting(t *testing.T) {
	stop := errors.New("not registered")
	for _, tc := range []struct {
		name, want string
		spoil      func(t *testing.T, p *project, b *engine.BackedUp)
		ready      func() error
	}{
		{"a board with a card", "already has events the backup does not", func(t *testing.T, p *project, _ *engine.BackedUp) { p.add(t, "mine", "") }, ready},
		{"another body at a path", "already holds another page", func(t *testing.T, p *project, b *engine.BackedUp) {
			n := b.Pages[0]
			n.Body += "\nmore"
			if err := p.pages.Create(ctx, n); err != nil {
				t.Fatal(err)
			}
		}, ready},
		{"another identity", "set identity = ", func(_ *testing.T, _ *project, b *engine.BackedUp) { b.Identity = "github:bia" }, ready},
		{"a page that is not an event", "the backup's notes.md", func(_ *testing.T, _ *project, b *engine.BackedUp) { b.Pages[0].Path = "notes.md" }, ready},
		{"a page twice", "names a page twice", func(_ *testing.T, _ *project, b *engine.BackedUp) { b.Pages = append(b.Pages, b.Pages[0]) }, ready},
		{"not registered", stop.Error(), func(*testing.T, *project, *engine.BackedUp) {}, func() error { return stop }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := backedUp(t)
			p := copyProject(t)
			tc.spoil(t, p, &b)
			before := dump(t, p.pages)
			if _, err := p.engine().Restore(ctx, b.File, tc.ready); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
			if after := dump(t, p.pages); !maps.Equal(after, before) {
				t.Errorf("%d pages before, %d after", len(before), len(after))
			}
		})
	}
}

func TestBackupRefusesATeamBoard(t *testing.T) {
	b, _ := backedUp(t)
	p := copyProject(t)
	p.deps.Config.Store.Kind = "ai-memory"
	if _, err := p.engine().Backup(ctx); err == nil || !strings.Contains(err.Error(), "ai-memory backup") {
		t.Errorf("backup: %v", err)
	}
	if _, err := p.engine().Restore(ctx, b.File, ready); err == nil || !strings.Contains(err.Error(), "ai-memory backup") {
		t.Errorf("restore: %v", err)
	}
}
