package eventlog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"berimbau/internal/atomicfile"
	"berimbau/internal/spantrace"
	"berimbau/internal/store"
)

// ClosedFormat is the number of the file's layout; the fold version hashes it in.
const ClosedFormat = 2

// Closed is the local file that keeps the folded state of each closed card, beside the
// page cache. It is derived: deleting it costs one full read. It is never written to the
// store. An entry is used only when the store's check of the card is the one written
// with it, and is written only for a card that is closed, whole (no skipped page, no
// tampered record) and that the store can vouch for. The file is read once, whole.
type Closed struct {
	Path string

	mu     sync.Mutex
	loaded bool
	fold   string
	cards  map[string]closedEntry
	bad    bool // the file was unreadable or of another fold: rewrite it
}

type closedEntry struct {
	Card  string `json:"card"`
	Check string `json:"check"`
	Fold  string `json:"fold"`
	// Pages are the paths of the card's pages the check was made of: a store that checks
	// from its file system repeats the check from them, with no List.
	Pages  []string        `json:"pages"`
	Folded json.RawMessage `json:"folded"`
}

type closedFile struct {
	Fold    string                 `json:"fold"`
	Entries map[string]closedEntry `json:"entries"`
}

// load reads the file once for fold. An unreadable file, bad JSON or another fold is empty.
func (c *Closed) load(fold string) {
	if c.loaded && c.fold == fold {
		return
	}
	c.loaded, c.fold, c.cards, c.bad = true, fold, map[string]closedEntry{}, false
	data, err := os.ReadFile(c.Path)
	if err != nil {
		c.bad = !os.IsNotExist(err)
		return
	}
	var f closedFile
	if err := json.Unmarshal(data, &f); err != nil || f.Fold != fold || f.Entries == nil {
		c.bad = true
		return
	}
	for id, e := range f.Entries {
		if e.Card == id && e.Fold == fold {
			c.cards[id] = e
		}
	}
}

// write replaces the file in one step: a reader, or another process writing at once,
// sees one whole file; the last rename wins.
func (c *Closed) write(fold string, cards map[string]closedEntry) {
	data, err := json.Marshal(closedFile{Fold: fold, Entries: cards})
	if err != nil || os.MkdirAll(filepath.Dir(c.Path), 0o755) != nil {
		return
	}
	_ = atomicfile.Write(c.Path, data, 0o644) // derived: a failed write costs a full read
}

// Fold is what the engine says of its fold: Version names it (see engine.FoldVersion), and
// Closed folds h, returning the fold as JSON and whether the card may be kept in the file:
// it is closed.
type Fold struct {
	Version string
	Closed  func(h History) (folded json.RawMessage, keep bool)
}

// FoldedCard is a card for a reader of its fold only. Cached is the stored fold when the
// card was not read; History is then empty of records, and must not be asked for them.
type FoldedCard struct {
	Card    string
	History History
	Cached  json.RawMessage
}

// FoldedSnapshot is Snapshot for readers of folds only: the board's history and, for
// every card, either its history or the fold stored in Closed.
type FoldedSnapshot struct {
	Board History
	Cards []FoldedCard
}

// SnapshotFolded is Snapshot, except that a closed card whose entry in l.Closed matches
// the store's check of it is not read. Without Closed, or on a store with no check, it
// reads every card.
//
// On a store that lists part of itself (store.Scoper) and checks from its file system, it
// makes no full List: the card ids are the names under cards/, an entry is checked from
// the pages it holds, and only a card with no matching entry is listed and read. A Memo
// whose stamp still vouches for its rows has the full List for free, and keeps it.
func (l *Log) SnapshotFolded(ctx context.Context, f Fold) (FoldedSnapshot, error) {
	_, hasCheck := l.Pages.(store.ClosedChecker)
	if l.Closed == nil || !hasCheck || f.Closed == nil {
		return l.snapshotFull(ctx)
	}
	if sc, ok := store.ScopeOf(l.Pages); ok {
		rows, vouched := l.vouchedRows(ctx)
		if !vouched {
			return l.snapshotScoped(ctx, sc, f)
		}
		return l.snapshotRows(ctx, f, rows)
	}
	rows, err := l.list(ctx)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	return l.snapshotRows(ctx, f, rows)
}

// snapshotFull reads every card, as Snapshot does.
func (l *Log) snapshotFull(ctx context.Context) (FoldedSnapshot, error) {
	rows, err := l.list(ctx)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	board, err := l.board(ctx, rows)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	hs, err := l.cards(ctx, rows)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	out := FoldedSnapshot{Board: board, Cards: make([]FoldedCard, len(hs))}
	for i, h := range hs {
		out.Cards[i] = FoldedCard{Card: h.Card, History: h}
	}
	return out, nil
}

// vouchedRows is the Memo's rows when its stamp is still the one read before them: a
// List that costs nothing.
func (l *Log) vouchedRows(ctx context.Context) ([]store.Summary, bool) {
	m := l.Memo
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	had := m.stamped
	m.mu.Unlock()
	if !had {
		return nil, false
	}
	stamp, ok, err := store.StampOf(ctx, l.Pages)
	if !ok || err != nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stamped && stamp == m.stamp {
		return m.rows, true
	}
	return nil, false
}

// closedRun is the entries of one SnapshotFolded: those kept from the file, and those new.
type closedRun struct {
	c       *Closed
	f       Fold
	next    map[string]closedEntry
	changed bool
}

func (l *Log) startRun(f Fold) *closedRun {
	c := l.Closed
	c.mu.Lock()
	c.load(f.Version)
	return &closedRun{c: c, f: f, next: make(map[string]closedEntry, len(c.cards)), changed: c.bad}
}

// finish writes the file if it changed, and lets go of it.
func (r *closedRun) finish() {
	defer r.c.mu.Unlock()
	if len(r.next) != len(r.c.cards) {
		r.changed = true
	}
	if r.changed {
		r.c.write(r.f.Version, r.next)
		r.c.cards, r.c.bad = r.next, false
	}
}

// keep adds the entry of h, read after check was made, unless the card may not be kept.
func (r *closedRun) keep(id, check string, ok bool, rows []store.Summary, h History) {
	if !ok || len(h.Skipped) > 0 || slices.ContainsFunc(h.Records, func(r Record) bool { return r.Tampered }) {
		return
	}
	if folded, keep := r.f.Closed(h); keep {
		pages := make([]string, len(rows))
		for i, row := range rows {
			pages[i] = row.Path
		}
		r.next[id] = closedEntry{Card: id, Check: check, Fold: r.f.Version, Pages: pages, Folded: folded}
		r.changed = true
	}
}

// snapshotRows is SnapshotFolded over rows from a List: the check is made from the card's rows.
func (l *Log) snapshotRows(ctx context.Context, f Fold, rows []store.Summary) (FoldedSnapshot, error) {
	board, err := l.board(ctx, rows)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	byCard, ids := groupByCard(rows)
	ctx, sp := spantrace.Start(ctx, spantrace.LogCards)
	defer sp.End()
	sp.Add(spantrace.Cards, int64(len(ids)))
	sp.Add(spantrace.Rows, int64(len(rows)))
	r := l.startRun(f)
	out := FoldedSnapshot{Board: board, Cards: make([]FoldedCard, 0, len(ids))}
	for _, id := range ids {
		crow := byCard[id]
		// A card this process already holds is cheaper to take from the Memo than to check.
		if l.memoHolds(id, crow) {
			h, err := l.history(ctx, id, crow)
			if err != nil {
				r.c.mu.Unlock()
				return FoldedSnapshot{}, err
			}
			out.Cards = append(out.Cards, FoldedCard{Card: id, History: h})
			if err := l.keepHeld(ctx, r, id, crow, h); err != nil {
				r.c.mu.Unlock()
				return FoldedSnapshot{}, err
			}
			continue
		}
		// The check is made before the pages are read, so a change during the read is
		// seen by the next check.
		check, ok, err := store.ClosedCheckOf(ctx, l.Pages, id, crow)
		ok = ok && err == nil
		if e, have := r.c.cards[id]; have && ok && e.Check == check {
			r.next[id] = e
			out.Cards = append(out.Cards, FoldedCard{Card: id, Cached: e.Folded})
			continue
		}
		h, err := l.history(ctx, id, crow)
		if err != nil {
			r.c.mu.Unlock()
			return FoldedSnapshot{}, err
		}
		out.Cards = append(out.Cards, FoldedCard{Card: id, History: h})
		r.keep(id, check, ok, crow, h)
	}
	r.finish()
	return out, nil
}

// keepHeld keeps in the file a card taken from the Memo, as h. Its entry stays when the
// check still matches. A closed card with no matching entry is read again from the store:
// the Memo's pages are older than a check made now, so they cannot be stored with it.
func (l *Log) keepHeld(ctx context.Context, r *closedRun, id string, rows []store.Summary, h History) error {
	e, have := r.c.cards[id]
	if !have {
		// An open card costs no check.
		if _, keep := r.f.Closed(h); !keep {
			return nil
		}
	}
	check, ok, err := store.ClosedCheckOf(ctx, l.Pages, id, rows)
	if !ok || err != nil {
		return nil
	}
	if have && e.Check == check {
		r.next[id] = e
		return nil
	}
	fresh := *l
	fresh.Memo = nil
	read, err := fresh.history(ctx, id, rows)
	if err != nil {
		return err
	}
	r.keep(id, check, ok, rows, read)
	return nil
}

// snapshotScoped is SnapshotFolded with no full List. A card directory that holds no page
// is no card, as in the full List.
func (l *Log) snapshotScoped(ctx context.Context, sc store.Scoper, f Fold) (FoldedSnapshot, error) {
	names, err := sc.Names(ctx, "cards/")
	if err != nil {
		return FoldedSnapshot{}, err
	}
	slices.Sort(names)
	names = slices.Compact(names)
	r := l.startRun(f)
	if len(r.c.cards)*2 < len(names) {
		// Most cards have no entry (a first read, or a board of open cards): they are all
		// read, and one List is cheaper than a listing of each.
		r.c.mu.Unlock()
		rows, err := l.list(ctx)
		if err != nil {
			return FoldedSnapshot{}, err
		}
		return l.snapshotRows(ctx, f, rows)
	}
	brows, err := sc.ListUnder(ctx, "board/")
	if err == nil {
		var board History
		if board, err = l.history(ctx, "", brows); err == nil {
			return l.scopedCards(ctx, sc, r, names, board)
		}
	}
	r.c.mu.Unlock()
	return FoldedSnapshot{}, err
}

// scopedCards is the cards of snapshotScoped, with r's lock held; it lets go of it.
func (l *Log) scopedCards(ctx context.Context, sc store.Scoper, r *closedRun, names []string, board History) (FoldedSnapshot, error) {
	out := FoldedSnapshot{Board: board, Cards: make([]FoldedCard, 0, len(names))}
	for _, id := range names {
		if !plainName(id) {
			continue
		}
		if e, have := r.c.cards[id]; have {
			rows := make([]store.Summary, len(e.Pages))
			for i, p := range e.Pages {
				rows[i].Path = p
			}
			check, ok, err := store.ClosedCheckOf(ctx, l.Pages, id, rows)
			if ok && err == nil && e.Check == check {
				r.next[id] = e
				out.Cards = append(out.Cards, FoldedCard{Card: id, Cached: e.Folded})
				continue
			}
		}
		rows, err := sc.ListUnder(ctx, "cards/"+id+"/")
		if err != nil {
			r.c.mu.Unlock()
			return FoldedSnapshot{}, err
		}
		if len(rows) == 0 {
			continue
		}
		// The check is made before the pages are read, so a change during the read is
		// seen by the next check.
		check, ok, err := store.ClosedCheckOf(ctx, l.Pages, id, rows)
		ok = ok && err == nil
		h, err := l.history(ctx, id, rows)
		if err != nil {
			r.c.mu.Unlock()
			return FoldedSnapshot{}, err
		}
		out.Cards = append(out.Cards, FoldedCard{Card: id, History: h})
		r.keep(id, check, ok, rows, h)
	}
	r.finish()
	return out, nil
}

// memoHolds is whether the Memo has card's pages as rows shows them.
func (l *Log) memoHolds(card string, rows []store.Summary) bool {
	m := l.Memo
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mc := m.cards[card]
	return mc != nil && slices.EqualFunc(mc.rows, rows, sameRow)
}

// groupByCard is the rows of each card, and the card ids in order.
func groupByCard(rows []store.Summary) (map[string][]store.Summary, []string) {
	byCard := map[string][]store.Summary{}
	for _, r := range rows {
		rest, ok := strings.CutPrefix(r.Path, "cards/")
		if !ok {
			continue
		}
		card, _, ok := strings.Cut(rest, "/")
		if ok && card != "" {
			byCard[card] = append(byCard[card], r)
		}
	}
	ids := make([]string, 0, len(byCard))
	for c := range byCard {
		ids = append(ids, c)
	}
	slices.Sort(ids)
	return byCard, ids
}
