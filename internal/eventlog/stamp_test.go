package eventlog_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"berimbau/internal/eventlog"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

const (
	cardA = "cards/01m9a7vtjbhrwnxgfzdqx0we01/events/01m9a8q9dq4km23a4ynw000001.md"
	cardB = "cards/01m9a7vtjbhrwnxgfzdqx0we02/events/01m9a8q9dq4km23a4ynw000002.md"
	claim = "cards/01m9a7vtjbhrwnxgfzdqx0we01/claims/1.md"
)

// stamped counts reads over a file store and vouches for stamp, which the test moves.
type stamped struct {
	store.Pages
	stamp              string
	stampErr, fail     error
	failLatest         bool
	lists, latest, all int
}

func (s *stamped) Stamp(context.Context) (string, bool, error) { return s.stamp, true, s.stampErr }

func (s *stamped) List(ctx context.Context) ([]store.Summary, error) {
	s.lists++
	s.all++
	if s.fail != nil && !s.failLatest {
		return nil, s.fail
	}
	return s.Pages.List(ctx)
}

func (s *stamped) Latest(ctx context.Context, path string) (store.Version, error) {
	s.latest++
	s.all++
	if s.fail != nil && s.failLatest {
		return store.Version{}, s.fail
	}
	return s.Pages.Latest(ctx, path)
}

type plain struct{ store.Pages } // hides Stamp

func put(t *testing.T, p store.Pages, path string) {
	t.Helper()
	if err := p.Create(context.Background(), store.NewPage{Path: path, Body: "# not an event\n"}); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (*stamped, *eventlog.Log) {
	s := &stamped{Pages: &filestore.Store{Root: t.TempDir()}, stamp: "1"}
	put(t, s, cardA)
	return s, &eventlog.Log{Pages: s, Memo: &eventlog.Memo{}}
}

func snapshot(t *testing.T, l *eventlog.Log) eventlog.Snapshot {
	t.Helper()
	snap, err := l.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func pagesIn(snap eventlog.Snapshot) (n int) {
	for _, h := range snap.Cards {
		n += len(h.Records) + len(h.Skipped)
	}
	return n
}

func TestQuietTickReadsNoPages(t *testing.T) {
	s, l := setup(t)
	first := snapshot(t, l)
	s.all = 0
	for range 2 {
		got := snapshot(t, l)
		if pagesIn(got) != pagesIn(first) || s.all != 0 {
			t.Fatalf("quiet read: %d pages, %d store calls", pagesIn(got), s.all)
		}
		got.Cards[0].Skipped[0].Path = "mine now"
		got.Cards[0] = eventlog.History{}
	}
	if got := snapshot(t, l); got.Cards[0].Card == "" || got.Cards[0].Skipped[0].Path != cardA {
		t.Errorf("a caller changed the kept snapshot: %+v", got.Cards[0])
	}
}

func TestStoreWithoutStampIsListedEveryTick(t *testing.T) {
	s, _ := setup(t)
	l := &eventlog.Log{Pages: plain{s}, Memo: &eventlog.Memo{}}
	for range 3 {
		snapshot(t, l)
	}
	if s.lists != 3 || s.latest != 1 {
		t.Errorf("%d lists and %d page reads, want 3 and 1", s.lists, s.latest)
	}
}

func TestOwnWriteIsSeenInTheSameTick(t *testing.T) {
	root := t.TempDir()
	s := &filestore.Store{Root: root}
	put(t, s, cardA)
	l := &eventlog.Log{Pages: store.Cached(s, t.TempDir()), Memo: &eventlog.Memo{}}
	snapshot(t, l)
	snapshot(t, l)
	put(t, l.Pages, claim)
	if got := pagesIn(snapshot(t, l)); got != 2 {
		t.Errorf("the reread after a Create shows %d pages, want 2", got)
	}
}

func TestWriteBetweenTicksIsSeen(t *testing.T) {
	root := t.TempDir()
	writer := &filestore.Store{Root: root}
	put(t, writer, cardA)
	cache := t.TempDir()
	open := func() *eventlog.Log {
		return &eventlog.Log{Pages: store.Cached(&filestore.Store{Root: root}, cache), Memo: &eventlog.Memo{}}
	}
	kept := open()
	snapshot(t, kept)
	snapshot(t, kept)
	for i, path := range []string{claim, cardB} {
		put(t, writer, path)
		got, fresh := snapshot(t, kept), snapshot(t, open())
		if pagesIn(got) != i+2 || len(got.Cards) != len(fresh.Cards) {
			t.Fatalf("after %s: kept %+v, fresh %+v", path, got, fresh)
		}
		for j := range got.Cards {
			if !reflect.DeepEqual(got.Cards[j].Skipped, fresh.Cards[j].Skipped) {
				t.Errorf("after %s: kept %+v, fresh %+v", path, got.Cards[j], fresh.Cards[j])
			}
		}
	}
}

func TestFailedReadIsNotKept(t *testing.T) {
	for _, onLatest := range []bool{false, true} {
		s, l := setup(t)
		s.fail, s.failLatest = store.ErrUnavailable, onLatest
		if _, err := l.Snapshot(context.Background()); !errors.Is(err, store.ErrUnavailable) {
			t.Fatalf("latest=%v: %v", onLatest, err)
		}
		s.fail = nil
		if got := pagesIn(snapshot(t, l)); got != 1 {
			t.Errorf("latest=%v: the next read shows %d pages, want 1", onLatest, got)
		}
	}
}

func TestStampErrorReadsAgain(t *testing.T) {
	s, l := setup(t)
	snapshot(t, l)
	s.stampErr = errors.New("no stamp today")
	put(t, s, claim) // the stamp value stays "1"
	if got := pagesIn(snapshot(t, l)); got != 2 || s.lists != 2 {
		t.Errorf("%d pages after %d lists, want 2 and 2", got, s.lists)
	}
}
