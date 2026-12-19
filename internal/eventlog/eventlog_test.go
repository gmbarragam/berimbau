package eventlog_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/filestore/filestoretest"
)

var (
	ctx    = context.Background()
	engine = event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop"}
)

// people returns two people's file stores on one root. They redact like ai-memory, and
// their clock moves a second per write so every version has its own UpdatedAt.
func people(t testing.TB) (alice, bob *filestoretest.Store) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}
	root := t.TempDir()
	alice = &filestoretest.Store{Store: &filestore.Store{Root: root, Workspace: "ws", Project: "proj", Author: "alice", Now: clock, Scrub: page.Scrub}}
	bob = &filestoretest.Store{Store: &filestore.Store{Root: root, Workspace: "ws", Project: "proj", Author: "bob", Now: clock, Scrub: page.Scrub}}
	return alice, bob
}

func newLog(p store.Pages, actor event.Actor) *eventlog.Log {
	return &eventlog.Log{Pages: p, IDs: ids.New(), Clock: ids.System(), Actor: actor, Engine: "0.1.0", Flow: "f0"}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newCard(t *testing.T, l *eventlog.Log) event.Event {
	t.Helper()
	e := l.NewEvent("", "", event.CardCreated, "plan", nil, event.CardCreatedData{Step: "plan"},
		map[string]string{"title": "a card"})
	must(t, l.Append(ctx, e))
	return e
}

func fold(t *testing.T, l *eventlog.Log, card string) (eventlog.History, state.Card) {
	t.Helper()
	h, err := l.Load(ctx, card)
	must(t, err)
	return h, state.Fold(h)
}

func claimEvent(l *eventlog.Log, c state.Card, agent string) event.Event {
	run := ids.New().New(c.Head)
	return l.NewEvent(c.ID, c.Head, event.Claimed, c.Step, &run, event.ClaimedData{Slot: c.NextSlot(), Agent: agent}, nil)
}

func record(t *testing.T, h eventlog.History, path string) eventlog.Record {
	t.Helper()
	for _, r := range h.Records {
		if r.Path == path {
			return r
		}
	}
	t.Fatalf("no record at %s in %+v", path, h)
	return eventlog.Record{}
}

func hasWarning(c state.Card, part string) bool {
	return slices.ContainsFunc(c.Warnings, func(w string) bool { return strings.Contains(w, part) })
}

// tamperCase writes one page of a card, then a forged envelope for the same path.
type tamperCase struct {
	name    string
	write   func(t *testing.T, l *eventlog.Log, c state.Card) (path string, orig event.Event)
	forge   func(l *eventlog.Log, orig event.Event) event.Event
	isFirst func(r eventlog.Record) bool
}

var tamperCases = []tamperCase{
	{
		name: "event",
		write: func(t *testing.T, l *eventlog.Log, c state.Card) (string, event.Event) {
			e := l.NewEvent(c.ID, c.Head, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)
			must(t, l.Append(ctx, e))
			return page.EventPath(c.ID, e.ID), e
		},
		forge: func(l *eventlog.Log, orig event.Event) event.Event {
			f := orig
			f.Data = []byte(`{"from":"plan","to":"ship"}`)
			return f
		},
		isFirst: func(r eventlog.Record) bool { return strings.Contains(string(r.Data), `"to":"fix"`) },
	},
	{
		name: "claim",
		write: func(t *testing.T, l *eventlog.Log, c state.Card) (string, event.Event) {
			e := claimEvent(l, c, "coder")
			created, err := l.Claim(ctx, e)
			must(t, err)
			if !created {
				t.Fatal("first claim not created")
			}
			return page.ClaimPath(c.ID, c.NextSlot()), e
		},
		forge: func(l *eventlog.Log, orig event.Event) event.Event {
			f := orig
			f.Data = []byte(`{"slot":"` + orig.Card + `-1","agent":"intruder","entry":0,"attempt":0,"resume_of":null,"enter":null,"when":null}`)
			return f
		},
		isFirst: func(r eventlog.Record) bool { return strings.Contains(string(r.Data), `"agent":"coder"`) },
	},
}

func encode(t *testing.T, e event.Event) page.Page {
	t.Helper()
	p, err := page.Encode(e)
	must(t, err)
	return p
}

func TestOverwrittenPageKeepsItsFirstVersion(t *testing.T) {
	for _, tc := range tamperCases {
		t.Run(tc.name, func(t *testing.T) {
			alice, bob := people(t)
			l := newLog(alice, engine)
			created := newCard(t, l)
			_, c := fold(t, l, created.ID)
			path, orig := tc.write(t, l, c)
			must(t, bob.Overwrite(path, encode(t, tc.forge(l, orig)).Body))

			h, c := fold(t, l, created.ID)
			r := record(t, h, path)
			if !r.Tampered || !tc.isFirst(r) || r.Author != "alice" {
				t.Errorf("record = tampered %v, author %q, data %s; want the first version, tampered", r.Tampered, r.Author, r.Data)
			}
			if !hasWarning(c, orig.ID) {
				t.Errorf("warnings %q name no tampered %s", c.Warnings, orig.ID)
			}
		})
	}
}

func TestDeleteAndRecreateBehindTheCacheKeepsTheFirstVersion(t *testing.T) {
	for _, tc := range tamperCases {
		t.Run(tc.name, func(t *testing.T) {
			alice, bob := people(t)
			l := newLog(store.Cached(alice, t.TempDir()), engine)
			created := newCard(t, l)
			_, c := fold(t, l, created.ID)
			path, orig := tc.write(t, l, c)
			fold(t, l, created.ID)

			must(t, alice.Delete(path))
			forged := encode(t, tc.forge(l, orig))
			must(t, bob.Create(ctx, store.NewPage{Path: forged.Path, Body: forged.Body, Kind: forged.Kind}))
			if v, err := bob.Latest(ctx, path); err != nil || v.Supersedes != "" {
				t.Fatalf("the store should show one version after delete and create: %+v %v", v, err)
			}

			h, c := fold(t, l, created.ID)
			r := record(t, h, path)
			if !r.Tampered || !tc.isFirst(r) || r.Author != "alice" {
				t.Errorf("record = tampered %v, author %q, data %s; want the cached first version, tampered", r.Tampered, r.Author, r.Data)
			}
			if !hasWarning(c, orig.ID) {
				t.Errorf("warnings %q name no tampered %s", c.Warnings, orig.ID)
			}
		})
	}
}

type unrecoverable struct{ store.Pages }

func (unrecoverable) First(context.Context, string) (store.Version, error) {
	return store.Version{}, store.ErrUnrecoverable
}

func TestUnreadableFirstVersionSkipsThePageAndParksTheCard(t *testing.T) {
	alice, bob := people(t)
	l := newLog(alice, engine)
	created := newCard(t, l)
	_, c := fold(t, l, created.ID)
	path, orig := tamperCases[0].write(t, l, c)
	must(t, bob.Overwrite(path, encode(t, tamperCases[0].forge(l, orig)).Body))

	h, c := fold(t, newLog(unrecoverable{alice}, engine), created.ID)
	if want := []eventlog.Skip{{Path: path, Why: eventlog.TamperedUnrecoverable}}; !slices.Equal(h.Skipped, want) {
		t.Errorf("Skipped = %+v, want %+v", h.Skipped, want)
	}
	if len(h.Records) != 1 {
		t.Errorf("records = %d, want only card_created", len(h.Records))
	}
	if c.Status != state.AwaitingHuman || c.Phase != state.Held || c.Reason != state.ReasonLogTampered {
		t.Errorf("card = %s/%s %q, want awaiting_human/held log_tampered", c.Status, c.Phase, c.Reason)
	}
}

func TestAuthorWarning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		author string
		actor  event.Actor
		warn   bool
	}{
		{"human is the author", "alice", event.Actor{Kind: event.ActorHuman, ID: "alice", Machine: "laptop"}, false},
		{"human is not the author", "alice", event.Actor{Kind: event.ActorHuman, ID: "mallory", Machine: "laptop"}, true},
		{"engine", "alice", engine, false},
		{"root key", "", event.Actor{Kind: event.ActorHuman, ID: "mallory", Machine: "laptop"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := people(t)
			s.Author = tc.author
			l := newLog(s, tc.actor)
			created := newCard(t, l)
			h, c := fold(t, l, created.ID)
			if h.Records[0].Author != tc.author {
				t.Errorf("Author = %q, want %q", h.Records[0].Author, tc.author)
			}
			if got := hasWarning(c, "is not the author"); got != tc.warn {
				t.Errorf("author warning %v, want %v: %q", got, tc.warn, c.Warnings)
			}
		})
	}
}

type countingLatest struct {
	store.Pages
	n atomic.Int32
}

func (c *countingLatest) Latest(ctx context.Context, path string) (store.Version, error) {
	c.n.Add(1)
	return c.Pages.Latest(ctx, path)
}

func TestCachedLoadDoesNotRefetch(t *testing.T) {
	alice, _ := people(t)
	inner := &countingLatest{Pages: alice}
	l := newLog(store.Cached(inner, t.TempDir()), engine)
	created := newCard(t, l)
	_, c := fold(t, l, created.ID)
	must(t, l.Append(ctx, l.NewEvent(c.ID, c.Head, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)))

	first, _ := fold(t, l, created.ID)
	if inner.n.Load() == 0 {
		t.Fatal("the first Load never reached the store")
	}
	inner.n.Store(0)
	second, _ := fold(t, l, created.ID)
	if n := inner.n.Load(); n != 0 {
		t.Errorf("second Load called Latest %d times, want 0", n)
	}
	if len(second.Records) != 2 || len(second.Records) != len(first.Records) {
		t.Errorf("second Load = %d records, first %d", len(second.Records), len(first.Records))
	}
}

func checkFailure(l *eventlog.Log, c state.Card, output string) event.Event {
	return l.NewEvent(c.ID, c.Head, event.CheckResult, c.Step, nil, event.CheckResultData{
		Phase: "exit", CheckRun: event.CheckRun{Check: "review", Outcome: "fail", Code: 1},
	}, map[string]string{"output": output})
}

func TestAppendRetryAfterTheStoreRedactedText(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	created := newCard(t, l)
	_, c := fold(t, l, created.ID)
	e := checkFailure(l, c, "config:\nDB_PASSWORD: x\n")
	must(t, l.Append(ctx, e))
	v, err := alice.Latest(ctx, page.EventPath(c.ID, e.ID))
	must(t, err)
	if strings.Contains(v.Body, "DB_PASSWORD: x") {
		t.Fatal("the store did not redact the output; the retry proves nothing")
	}
	if err := l.Append(ctx, e); err != nil {
		t.Errorf("retry of a landed event = %v, want nil", err)
	}
}

func TestAppendOfAnotherEnvelopeAtATakenID(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	created := newCard(t, l)
	_, c := fold(t, l, created.ID)
	e := checkFailure(l, c, "first")
	must(t, l.Append(ctx, e))
	other := e
	other.Data = []byte(`{"phase":"exit","entry":0,"for_run":null,"check":"review","index":0,"outcome":"pass","code":0,"ms":0}`)
	if err := l.Append(ctx, other); !errors.Is(err, store.ErrExists) {
		t.Errorf("Append of another envelope = %v, want ErrExists", err)
	}
}

func TestOneClaimPerSlot(t *testing.T) {
	alice, bob := people(t)
	la, lb := newLog(alice, engine), newLog(bob, engine)
	created := newCard(t, la)
	_, c := fold(t, la, created.ID)

	claims := []event.Event{claimEvent(la, c, "coder"), claimEvent(lb, c, "coder")}
	results := make([]bool, len(claims))
	var wg sync.WaitGroup
	for i, l := range []*eventlog.Log{la, lb} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, err := l.Claim(ctx, claims[i])
			if err != nil {
				t.Error(err)
			}
			results[i] = created
		}()
	}
	wg.Wait()
	if results[0] == results[1] {
		t.Fatalf("created = %v; want exactly one", results)
	}
	winner := claims[slices.Index(results, true)]
	_, after := fold(t, la, created.ID)
	if after.Active == nil || after.Active.ID != *winner.Run || len(after.Open) != 1 {
		t.Errorf("Active = %+v, Open = %+v; want the winner's run %s", after.Active, after.Open, *winner.Run)
	}
}

// newLogAt is newLog on a fake clock, so the ids it mints are ordered by the test.
func newLogAt(p store.Pages, actor event.Actor, clock *idstest.FakeClock, seed int64) *eventlog.Log {
	return &eventlog.Log{Pages: p, IDs: idstest.NewSeeded(clock, seed), Clock: clock, Actor: actor, Engine: "0.1.0", Flow: "f0"}
}

// movedAndClaimed builds one card, a move by bob and a claim by alice that both read the
// card's head. The move's id is minted moveAfter, the claim's claimAfter, past the card's
// id. It returns the move, the claim (already created) and the folded card.
func movedAndClaimed(t *testing.T, moveAfter, claimAfter time.Duration) (moved, claim event.Event, c state.Card) {
	t.Helper()
	alice, bob := people(t)
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ca, cb := idstest.NewFakeClock(t0), idstest.NewFakeClock(t0)
	la := newLogAt(alice, engine, ca, 1)
	lb := newLogAt(bob, event.Actor{Kind: event.ActorHuman, ID: "github:bob", Machine: "desktop"}, cb, 2)
	created := newCard(t, la)
	_, stale := fold(t, la, created.ID)

	cb.Set(t0.Add(moveAfter))
	moved = lb.NewEvent(stale.ID, stale.Head, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)
	must(t, lb.Append(ctx, moved))

	ca.Set(t0.Add(claimAfter))
	claim = claimEvent(la, stale, "coder")
	ok, err := la.Claim(ctx, claim)
	must(t, err)
	if !ok {
		t.Fatal("the claim's slot is uncontended, so its create succeeds")
	}
	h, c := fold(t, la, created.ID)
	if len(h.Records) != 3 {
		t.Fatalf("records = %d, want card_created, moved, claimed", len(h.Records))
	}
	return moved, claim, c
}

// TestClaimBeforeMoveIsNotStale: staleness is by id order, not by the claim's base head. The
// same two events with the claim sorting first make a legitimate claim, then the move applies.
func TestClaimBeforeMoveIsNotStale(t *testing.T) {
	moved, claim, c := movedAndClaimed(t, time.Minute, time.Second)
	if strings.Compare(claim.ID, moved.ID) >= 0 {
		t.Fatalf("claim %s must sort before move %s", claim.ID, moved.ID)
	}
	if c.Step != "fix" || c.Status != state.Idle || c.Active != nil {
		t.Errorf("card = step %s, %s, Active %+v; want Idle on fix with no active run", c.Step, c.Status, c.Active)
	}
	if hasWarning(c, claim.ID) {
		t.Errorf("warnings %q name the claim, which sorts first and is not stale", c.Warnings)
	}
}

// TestStaleClaimIsCreatedButNeverActive: a claim whose id sorts after a move that took the
// card away is kept in the log and ignored by the fold.
func TestStaleClaimIsCreatedButNeverActive(t *testing.T) {
	moved, claim, c := movedAndClaimed(t, time.Second, time.Minute)
	if strings.Compare(claim.ID, moved.ID) <= 0 {
		t.Fatalf("claim %s must sort after move %s", claim.ID, moved.ID)
	}
	if c.Active != nil || c.Status != state.Idle || len(c.Open) != 0 {
		t.Errorf("card = %s, Active %+v, Open %+v; the stale run must be neither active nor open", c.Status, c.Active, c.Open)
	}
	if !hasWarning(c, claim.ID) {
		t.Errorf("warnings %q do not name the ignored claim", c.Warnings)
	}
}

func TestLoadSkipsBrokenAndForeignPages(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	one, two := newCard(t, l), newCard(t, l)
	other := encode(t, l.NewEvent(two.ID, two.ID, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil))
	junk := ids.New().New(one.ID)
	foreign := page.EventPath(one.ID, ids.New().New(junk))
	pages := map[string]string{
		page.EventPath(one.ID, junk):    "# not an event\n",
		foreign:                         other.Body,
		"cards/" + one.ID + "/notes.md": "# notes\n",
		"board/events/" + ids.New().New(one.ID) + ".md": "# elsewhere\n",
		page.EventPath(one.ID, "not-an-id"):             strings.ReplaceAll(other.Body, two.ID, one.ID),
	}
	for path, body := range pages {
		must(t, alice.Create(ctx, store.NewPage{Path: path, Body: body}))
	}

	h, err := l.Load(ctx, one.ID)
	must(t, err)
	got := map[string]string{}
	for _, s := range h.Skipped {
		got[s.Path] = s.Why
	}
	want := map[string]string{
		page.EventPath(one.ID, junk):        eventlog.Undecodable,
		"cards/" + one.ID + "/notes.md":     eventlog.UnknownLayout,
		page.EventPath(one.ID, "not-an-id"): eventlog.PathMismatch,
		foreign:                             eventlog.PathMismatch,
	}
	for path, why := range want {
		if got[path] != why {
			t.Errorf("skip %s = %q, want %q", path, got[path], why)
		}
	}
	if len(h.Records) != 1 || h.Records[0].ID != one.ID {
		t.Errorf("records = %+v, want only card_created", h.Records)
	}

	all, err := l.LoadAll(ctx)
	must(t, err)
	if len(all) != 2 || all[0].Card != min(one.ID, two.ID) || all[1].Card != max(one.ID, two.ID) {
		t.Errorf("LoadAll cards = %+v, want %s and %s in order", all, one.ID, two.ID)
	}
}

// TestLoadRefusesAnIDNoNewIDCouldFollow: a page whose id is the largest valid ULID is
// skipped as undecodable, Newest does not offer it, and an event can still be made after
// what Newest returns, so one page written to a shared store cannot stop the engine.
func TestLoadRefusesAnIDNoNewIDCouldFollow(t *testing.T) {
	const largest = "7zzzzzzzzzzzzzzzzzzzzzzzzz"
	alice, _ := people(t)
	l := newLog(alice, engine)
	card := newCard(t, l)
	donor := l.NewEvent(card.ID, card.ID, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)
	path := page.EventPath(card.ID, largest)
	must(t, alice.Create(ctx, store.NewPage{Path: path, Body: strings.ReplaceAll(encode(t, donor).Body, donor.ID, largest)}))

	h, err := l.Load(ctx, card.ID)
	must(t, err)
	if want := []eventlog.Skip{{Path: path, Why: eventlog.Undecodable}}; !slices.Equal(h.Skipped, want) {
		t.Errorf("skipped = %+v, want %+v", h.Skipped, want)
	}
	if len(h.Records) != 1 || h.Records[0].ID != card.ID {
		t.Errorf("records = %+v, want only card_created", h.Records)
	}

	newest, err := l.Newest(ctx)
	must(t, err)
	if newest != card.ID {
		t.Errorf("Newest = %q, want %q: the refused page must not count", newest, card.ID)
	}
	if next := l.NewEvent(card.ID, newest, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil); next.ID <= newest {
		t.Errorf("new id %q does not follow %q", next.ID, newest)
	}
}

func TestLoadMergesEventsAndClaimsByID(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	created := newCard(t, l)
	_, c := fold(t, l, created.ID)
	claim := claimEvent(l, c, "coder")
	_, err := l.Claim(ctx, claim)
	must(t, err)
	started := l.NewEvent(c.ID, claim.ID, event.RunStarted, c.Step, claim.Run, event.RunStartedData{Agent: "coder"}, nil)
	must(t, l.Append(ctx, started))

	h, c := fold(t, l, created.ID)
	var got []string
	for _, r := range h.Records {
		got = append(got, r.ID)
	}
	if want := []string{created.ID, claim.ID, started.ID}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if c.Status != state.Running || c.Phase != state.Agent || c.Active.Machine != "laptop" {
		t.Errorf("card = %s/%s, Active %+v", c.Status, c.Phase, c.Active)
	}
}

func flowSet(l *eventlog.Log, after, tree, prev string) event.Event {
	return l.NewEvent("", after, event.FlowVersionSet, "", nil,
		event.FlowVersionSetData{Tree: tree, Commit: strings.Repeat("c", 40), Prev: prev}, nil)
}

func TestLoadBoardReadsOnlyTheBoardsEvents(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, event.Actor{Kind: event.ActorHuman, ID: "github:alice", Machine: "laptop"})
	created := newCard(t, l)
	set := flowSet(l, "", strings.Repeat("a", 40), "")
	must(t, l.Append(ctx, set))
	must(t, alice.Create(ctx, store.NewPage{Path: "board/notes.md", Body: "# notes\n"}))

	h, err := l.LoadBoard(ctx)
	must(t, err)
	if h.Card != "" || len(h.Records) != 1 || h.Records[0].ID != set.ID || h.Records[0].Path != page.BoardEventPath(set.ID) ||
		h.Records[0].Author != "alice" {
		t.Errorf("board history = %+v", h)
	}
	if want := []eventlog.Skip{{Path: "board/notes.md", Why: eventlog.UnknownLayout}}; !slices.Equal(h.Skipped, want) {
		t.Errorf("Skipped = %+v, want %+v", h.Skipped, want)
	}
	if b := state.FoldBoard(h); b.Flow == nil || b.Flow.Event != set.ID || len(b.Warnings) != 1 {
		t.Errorf("board = %+v", b)
	}
	all, err := l.LoadAll(ctx)
	must(t, err)
	if len(all) != 1 || all[0].Card != created.ID || len(all[0].Records) != 1 || len(all[0].Skipped) != 0 {
		t.Errorf("LoadAll = %+v, want only the card", all)
	}
}

func TestTamperedBoardEventCountsByItsFirstVersion(t *testing.T) {
	alice, bob := people(t)
	l := newLog(alice, event.Actor{Kind: event.ActorHuman, ID: "github:alice", Machine: "laptop"})
	first := strings.Repeat("a", 40)
	set := flowSet(l, "", first, "")
	must(t, l.Append(ctx, set))
	forged := set
	forged.Data = []byte(`{"tree":"` + strings.Repeat("b", 40) + `","commit":"` + strings.Repeat("c", 40) + `","prev":"","min_engine":""}`)
	must(t, bob.Overwrite(page.BoardEventPath(set.ID), encode(t, forged).Body))

	h, err := l.LoadBoard(ctx)
	must(t, err)
	b := state.FoldBoard(h)
	if len(h.Records) != 1 || !h.Records[0].Tampered || b.Flow == nil || b.Flow.Tree != first {
		t.Fatalf("records %+v, board %+v; want the first version active", h.Records, b)
	}
	if len(b.Warnings) != 1 || !strings.Contains(b.Warnings[0], set.ID) || !strings.Contains(b.Warnings[0], "more than one version") {
		t.Errorf("warnings %q, want one naming the tampered %s", b.Warnings, set.ID)
	}
}
