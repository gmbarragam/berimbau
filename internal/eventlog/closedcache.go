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
	"berimbau/internal/store"
)

// ClosedFormat is the number of the file's layout; the fold version hashes it in.
const ClosedFormat = 1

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
	Card   string          `json:"card"`
	Check  string          `json:"check"`
	Fold   string          `json:"fold"`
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
func (l *Log) SnapshotFolded(ctx context.Context, f Fold) (FoldedSnapshot, error) {
	rows, err := l.list(ctx)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	board, err := l.board(ctx, rows)
	if err != nil {
		return FoldedSnapshot{}, err
	}
	_, hasCheck := l.Pages.(store.ClosedChecker)
	if l.Closed == nil || !hasCheck || f.Closed == nil {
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
	byCard, ids := groupByCard(rows)
	c := l.Closed
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load(f.Version)
	next := make(map[string]closedEntry, len(c.cards))
	changed := c.bad
	out := FoldedSnapshot{Board: board, Cards: make([]FoldedCard, 0, len(ids))}
	for _, id := range ids {
		crow := byCard[id]
		// A card this process already holds is cheaper to take from the Memo than to check.
		if l.memoHolds(id, crow) {
			h, err := l.history(ctx, id, crow)
			if err != nil {
				return FoldedSnapshot{}, err
			}
			out.Cards = append(out.Cards, FoldedCard{Card: id, History: h})
			continue
		}
		// The check is made before the pages are read, so a change during the read is
		// seen by the next check.
		check, ok, err := store.ClosedCheckOf(ctx, l.Pages, id, crow)
		ok = ok && err == nil
		if e, have := c.cards[id]; have && ok && e.Check == check {
			next[id] = e
			out.Cards = append(out.Cards, FoldedCard{Card: id, Cached: e.Folded})
			continue
		}
		h, err := l.history(ctx, id, crow)
		if err != nil {
			return FoldedSnapshot{}, err
		}
		out.Cards = append(out.Cards, FoldedCard{Card: id, History: h})
		if !ok || len(h.Skipped) > 0 || slices.ContainsFunc(h.Records, func(r Record) bool { return r.Tampered }) {
			continue
		}
		if folded, keep := f.Closed(h); keep {
			next[id] = closedEntry{Card: id, Check: check, Fold: f.Version, Folded: folded}
			changed = true
		}
	}
	if len(next) != len(c.cards) {
		changed = true
	}
	if changed {
		c.write(f.Version, next)
		c.cards, c.bad = next, false
	}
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
