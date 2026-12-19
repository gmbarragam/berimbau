// Package eventlog is the one place events are encoded, written and read: the codec,
// claims, the tamper rule and the author. A broken or foreign page never stops the
// board; it comes back as a Skip.
package eventlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"berimbau/internal/event"
	"berimbau/internal/ids"
	"berimbau/internal/page"
	"berimbau/internal/spantrace"
	"berimbau/internal/stamp"
	"berimbau/internal/store"
)

// Record is one stored event. Author and StoredAt come from the store's first version,
// never from the body.
type Record struct {
	event.Event
	Path     string
	Author   string
	Tampered bool // the page had more than one version; Event is decoded from the first
	StoredAt stamp.Wall
}

// Why a page was skipped.
const (
	Undecodable           = "undecodable"
	PathMismatch          = "path_mismatch"
	UnknownLayout         = "unknown_layout"
	TamperedUnrecoverable = "tampered_unrecoverable"
)

type Skip struct{ Path, Why string }

// History is one card's events and claims, merged and sorted by ID, or the board's
// events when Card is "".
type History struct {
	Card    string
	Records []Record
	Skipped []Skip
	of      *memoCard // the Memo entry this copy was taken from, for Derived
}

// clone is h with slices of its own, so a caller does not write into a Memo.
func (h History) clone() History {
	h.Records, h.Skipped = slices.Clone(h.Records), slices.Clone(h.Skipped)
	return h
}

// Memo keeps the histories read from one Pages value, so the next read decodes only
// the pages whose row in List is new or changed. A page's record is a function of its
// row on a store.Cached: Latest answers from the first version it kept, and marks it
// when the row's UpdatedAt moved or the page is gone.
type Memo struct {
	mu    sync.Mutex
	cards map[string]*memoCard // by card, "" the board
	// The rows of the last List, with the stamp the store gave before it, when the
	// store vouched for one (store.Stamper): the same stamp now means the same rows.
	rows    []store.Summary
	stamp   string
	stamped bool
	snap    *Snapshot // what Snapshot made of rows
}

type memoCard struct {
	rows    []store.Summary
	pages   map[string]memoPage // by path
	h       History
	derived any // what Derived's make returned for h
}

type memoPage struct {
	row  store.Summary
	rec  Record
	skip string // why the page was skipped, "" when rec counts
}

func sameRow(a, b store.Summary) bool {
	return a.Path == b.Path && a.Gone == b.Gone && a.UpdatedAt.Equal(b.UpdatedAt)
}

// Derived returns what make returned the last time for this same history, and calls
// make only for a history read anew. The result is shared between callers: it must
// not be changed in place.
func (m *Memo) Derived(h History, make func() any) any {
	if m == nil {
		return make()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mc := m.cards[h.Card]
	if mc == nil || h.of != mc {
		return make()
	}
	if mc.derived == nil {
		mc.derived = make()
	}
	return mc.derived
}

// Log writes events stamped with its base Actor, Engine and Flow.
type Log struct {
	Pages  store.Pages
	IDs    ids.IDGen
	Clock  ids.Clock
	Actor  event.Actor
	Engine string
	Flow   string
	// Memo, when set, is what earlier reads of the same Pages value decoded. It is nil
	// for a command that reads once.
	Memo *Memo
	// Closed, when set, keeps the fold of each closed card: SnapshotFolded uses it.
	Closed *Closed
}

// NewEvent builds an event whose id is greater than after. A card_created event is
// its own card.
func (l *Log) NewEvent(card, after string, k event.Kind, step string, run *string, data any, text map[string]string) event.Event {
	raw := json.RawMessage("{}")
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			panic(fmt.Sprintf("eventlog: %s data: %v", k, err))
		}
		raw = b
	}
	id := l.IDs.New(after)
	if k == event.CardCreated {
		card = id
	}
	return event.Event{
		ID: id, TS: stamp.Of(l.Clock.Now().UTC()), Card: card, Kind: k, Step: step, Run: run,
		Actor: l.Actor, Engine: l.Engine, Flow: l.Flow, Data: raw, Text: text,
	}
}

// Append writes e at events/<id>.md. When the page exists with the same envelope, an
// earlier attempt landed and Append returns nil; the store may have rewritten the
// text sections since.
func (l *Log) Append(ctx context.Context, e event.Event) error {
	if e.Kind == event.Claimed {
		return fmt.Errorf("eventlog: write claimed %s with Claim", e.ID)
	}
	p, err := l.create(ctx, e)
	if !errors.Is(err, store.ErrExists) {
		return err
	}
	v, _, verr := l.version(ctx, p.Path)
	if verr != nil {
		return errors.Join(err, verr)
	}
	stored, derr := page.Decode(p.Path, v.Body)
	if derr != nil || !sameEnvelope(e, stored) {
		return err
	}
	return nil
}

// Claim writes the claimed event at claims/<slot>.md. created == false means the slot
// was taken. created == true is not a win: only a refold that shows the run Active is.
// A contender whose view is one epoch stale computes a slot nobody else contends for,
// and its create succeeds. The slot, not the run id, names the page because every
// contender mints its own run id, so paths by run would let all of them win.
func (l *Log) Claim(ctx context.Context, e event.Event) (created bool, err error) {
	if e.Kind != event.Claimed {
		return false, fmt.Errorf("eventlog: Claim takes a claimed event, not %s", e.Kind)
	}
	_, err = l.create(ctx, e)
	if errors.Is(err, store.ErrExists) {
		return false, nil
	}
	return err == nil, err
}

func (l *Log) create(ctx context.Context, e event.Event) (page.Page, error) {
	p, err := page.Encode(e)
	if err != nil {
		return p, err
	}
	return p, l.put(ctx, p)
}

func (l *Log) put(ctx context.Context, p page.Page) error {
	return l.Pages.Create(ctx, store.NewPage{
		Path: p.Path, Body: p.Body, Kind: p.Kind, Abstract: p.Abstract, Tier: p.Tier, Tags: p.Tags, Pinned: p.Pinned,
	})
}

// Reserve creates the reservation of e's key. created == false means the key is taken:
// Reserved reads by whom.
func (l *Log) Reserve(ctx context.Context, e event.Event) (created bool, err error) {
	p, err := page.EncodeKey(e)
	if err != nil {
		return false, err
	}
	err = l.put(ctx, p)
	if errors.Is(err, store.ErrExists) {
		return false, nil
	}
	return err == nil, err
}

// Reserved is the card_created event that holds key. A reservation that was rewritten,
// cannot be read or holds another key is an error: no card may be made under it.
func (l *Log) Reserved(ctx context.Context, key string) (e event.Event, found bool, err error) {
	path := page.KeyPath(key)
	v, tampered, err := l.version(ctx, path)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return event.Event{}, false, nil
	case err != nil:
		return event.Event{}, false, fmt.Errorf("eventlog: key %q: %s: %w", key, path, err)
	case tampered:
		return event.Event{}, false, fmt.Errorf("eventlog: key %q: %s was rewritten: no card is made under it", key, path)
	}
	e, err = page.DecodeKey(v.Body)
	if err != nil {
		return event.Event{}, false, fmt.Errorf("eventlog: key %q: %s: %w", key, path, err)
	}
	var d event.CardCreatedData
	if json.Unmarshal(e.Data, &d) != nil || d.Key != key || !ids.Valid(e.ID) {
		return event.Event{}, false, fmt.Errorf("eventlog: key %q: %s holds another card", key, path)
	}
	return e, true, nil
}

func sameEnvelope(a, b event.Event) bool {
	ca, err := canonical(a)
	if err != nil {
		return false
	}
	cb, err := canonical(b)
	return err == nil && bytes.Equal(ca, cb)
}

// canonical is the envelope's JSON with object keys sorted and numbers kept verbatim.
func canonical(e event.Event) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// Load reads one card's history.
func (l *Log) Load(ctx context.Context, card string) (History, error) {
	if sc, ok := store.ScopeOf(l.Pages); ok && plainName(card) {
		rows, err := sc.ListUnder(ctx, "cards/"+card+"/")
		if err != nil {
			return History{}, err
		}
		return l.history(ctx, card, rows)
	}
	rows, err := l.list(ctx)
	if err != nil {
		return History{}, err
	}
	return l.card(ctx, rows, card)
}

// card reads one card's history from rows already listed.
func (l *Log) card(ctx context.Context, rows []store.Summary, card string) (History, error) {
	prefix := "cards/" + card + "/"
	var paths []store.Summary
	for _, r := range rows {
		if strings.HasPrefix(r.Path, prefix) {
			paths = append(paths, r)
		}
	}
	return l.history(ctx, card, paths)
}

// LoadCard resolves ref and reads that card's history and the board's with one List.
// An empty ref fails before any List.
func (l *Log) LoadCard(ctx context.Context, ref string) (id string, card, board History, err error) {
	if cleanRef(ref) == "" {
		return "", History{}, History{}, errNoCardGiven
	}
	if sc, ok := store.ScopeOf(l.Pages); ok {
		return l.loadCardScoped(ctx, sc, ref)
	}
	rows, err := l.list(ctx)
	if err != nil {
		return "", History{}, History{}, err
	}
	if id, err = resolve(rows, ref); err != nil {
		return "", History{}, History{}, err
	}
	if card, err = l.card(ctx, rows, id); err != nil {
		return "", History{}, History{}, err
	}
	if board, err = l.board(ctx, rows); err != nil {
		return "", History{}, History{}, err
	}
	return id, card, board, nil
}

// loadCardScoped is LoadCard on a store that lists part of itself: the names of the
// cards, then only that card's pages and the board's. It leaves the Memo's rows, stamp
// and snapshot alone, since none of them is a full List.
func (l *Log) loadCardScoped(ctx context.Context, sc store.Scoper, ref string) (id string, card, board History, err error) {
	id, err = l.resolveScoped(ctx, sc, ref)
	if err != nil {
		return "", History{}, History{}, err
	}
	rows, err := sc.ListUnder(ctx, "cards/"+id+"/")
	if err != nil {
		return "", History{}, History{}, err
	}
	if card, err = l.history(ctx, id, rows); err != nil {
		return "", History{}, History{}, err
	}
	if board, err = l.loadBoardScoped(ctx, sc); err != nil {
		return "", History{}, History{}, err
	}
	return id, card, board, nil
}

func (l *Log) loadBoardScoped(ctx context.Context, sc store.Scoper) (History, error) {
	rows, err := sc.ListUnder(ctx, "board/")
	if err != nil {
		return History{}, err
	}
	return l.history(ctx, "", rows)
}

// resolveScoped is resolve over the names of the cards. Names may list a card directory
// that holds no page (a create that died after its mkdir), which the full List shows as no
// card: this function drops, among the names that match ref, those with no page under
// them, so it answers as the full List does. A unique match reads only its own directory.
func (l *Log) resolveScoped(ctx context.Context, sc store.Scoper, ref string) (string, error) {
	ref = cleanRef(ref)
	if ref == "" {
		return "", errNoCardGiven
	}
	names, err := sc.Names(ctx, "cards/")
	if err != nil {
		return "", err
	}
	var live []string
	for _, name := range names {
		if !strings.HasPrefix(name, ref) || !plainName(name) {
			continue
		}
		rows, err := sc.ListUnder(ctx, "cards/"+name+"/")
		if err != nil {
			return "", err
		}
		if len(rows) > 0 {
			live = append(live, name)
		}
	}
	return resolveIDs(live, ref)
}

// plainName is whether name is one path element, safe to put in a prefix.
func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

var errNoCardGiven = fmt.Errorf("no card given")

func cleanRef(ref string) string { return strings.ToLower(strings.TrimSpace(ref)) }

// Resolve turns a card id, or a unique prefix of one, into the card id.
func (l *Log) Resolve(ctx context.Context, ref string) (string, error) {
	if cleanRef(ref) == "" {
		return "", errNoCardGiven
	}
	if sc, ok := store.ScopeOf(l.Pages); ok {
		return l.resolveScoped(ctx, sc, ref)
	}
	rows, err := l.list(ctx)
	if err != nil {
		return "", err
	}
	return resolve(rows, ref)
}

// resolve finds the card id for ref among rows already listed.
func resolve(rows []store.Summary, ref string) (string, error) {
	var cards []string
	for _, r := range rows {
		card, _, _, ok := page.ParsePath(r.Path)
		if ok {
			cards = append(cards, card)
		}
	}
	return resolveIDs(cards, ref)
}

// resolveIDs finds the card id for ref among card ids in order, repeats allowed.
func resolveIDs(cards []string, ref string) (string, error) {
	ref = cleanRef(ref)
	if ref == "" {
		return "", errNoCardGiven
	}
	var found []string
	for _, card := range cards {
		if strings.HasPrefix(card, ref) && (len(found) == 0 || found[len(found)-1] != card) {
			found = append(found, card)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no card %q", ref)
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("card %q is ambiguous: %s", ref, strings.Join(found, ", "))
}

// Newest is the greatest id in the paths of one List: every card's id, every card
// event's and every board event's, or "" on an empty board. A claim page gives its card
// id only, since its name is a slot. It reads no bodies, and leaves out what is not an
// id: a foreign page must not stop the board.
func (l *Log) Newest(ctx context.Context) (string, error) {
	if sc, ok := store.ScopeOf(l.Pages); ok {
		return newestScoped(ctx, sc)
	}
	rows, err := l.list(ctx)
	if err != nil {
		return "", err
	}
	return newestOf(rows), nil
}

// newestScoped is Newest on a store that lists part of itself. The names under a card
// bound its newest id from above: a name may be of a directory that holds no page. So
// the cards are listed from the highest bound down, until no bound left is higher than
// an id found. One card is listed, as a rule.
func newestScoped(ctx context.Context, sc store.Scoper) (string, error) {
	rows, err := sc.ListUnder(ctx, "board/")
	if err != nil {
		return "", err
	}
	newest := newestOf(rows)
	cards, err := sc.Names(ctx, "cards/")
	if err != nil {
		return "", err
	}
	type bound struct{ card, id string }
	var bounds []bound
	for _, card := range cards {
		if !plainName(card) {
			continue
		}
		names, err := sc.Names(ctx, "cards/"+card+"/events/")
		if err != nil {
			return "", err
		}
		b := bound{card: card}
		for _, id := range append(names, card) {
			if id = strings.TrimSuffix(id, ".md"); ids.Valid(id) {
				b.id = max(b.id, id)
			}
		}
		bounds = append(bounds, b)
	}
	slices.SortFunc(bounds, func(a, b bound) int { return strings.Compare(b.id, a.id) })
	for _, b := range bounds {
		if b.id <= newest {
			break
		}
		rows, err := sc.ListUnder(ctx, "cards/"+b.card+"/")
		if err != nil {
			return "", err
		}
		newest = max(newest, newestOf(rows))
	}
	return newest, nil
}

// newestOf is the greatest id in the paths of rows, or "".
func newestOf(rows []store.Summary) string {
	newest := ""
	for _, r := range rows {
		card, claim, name, ok := page.ParsePath(r.Path)
		if !ok {
			continue
		}
		if claim {
			name = ""
		}
		for _, id := range [...]string{card, name} {
			if ids.Valid(id) && id > newest {
				newest = id
			}
		}
	}
	return newest
}

// LoadBoard reads the board's own events, board/events/, as a History with Card "".
func (l *Log) LoadBoard(ctx context.Context) (History, error) {
	if sc, ok := store.ScopeOf(l.Pages); ok {
		return l.loadBoardScoped(ctx, sc)
	}
	rows, err := l.list(ctx)
	if err != nil {
		return History{}, err
	}
	return l.board(ctx, rows)
}

func (l *Log) board(ctx context.Context, rows []store.Summary) (History, error) {
	var paths []store.Summary
	for _, r := range rows {
		if strings.HasPrefix(r.Path, "board/") {
			paths = append(paths, r)
		}
	}
	return l.history(ctx, "", paths)
}

// LoadAll reads every card's history with one List, ordered by card id.
func (l *Log) LoadAll(ctx context.Context) ([]History, error) {
	rows, err := l.list(ctx)
	if err != nil {
		return nil, err
	}
	return l.cards(ctx, rows)
}

// Snapshot is everything one List shows: the board's history and every card's, the
// cards ordered by id.
type Snapshot struct {
	Board History
	Cards []History
}

// Snapshot is LoadBoard and LoadAll with one List between them.
func (l *Log) Snapshot(ctx context.Context) (Snapshot, error) {
	rows, err := l.list(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	same := func(m *Memo) bool { return len(rows) > 0 && len(m.rows) == len(rows) && &m.rows[0] == &rows[0] }
	if m := l.Memo; m != nil {
		m.mu.Lock()
		snap, ok := m.snap, m.snap != nil && same(m)
		m.mu.Unlock()
		if ok {
			return snap.clone(), nil
		}
	}
	board, err := l.board(ctx, rows)
	if err != nil {
		return Snapshot{}, err
	}
	cards, err := l.cards(ctx, rows)
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Board: board, Cards: cards}
	if m := l.Memo; m != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if same(m) {
			m.snap = &snap
			return snap.clone(), nil
		}
	}
	return snap, nil
}

func (s Snapshot) clone() Snapshot {
	out := Snapshot{Board: s.Board.clone(), Cards: make([]History, len(s.Cards))}
	for i, h := range s.Cards {
		out.Cards[i] = h.clone()
	}
	return out
}

// list is Pages.List. With a Memo on a store that stamps its lists, it is the rows of
// the last List while the store's stamp is the one read before that List. A Stamp that
// fails vouches for nothing.
func (l *Log) list(ctx context.Context) ([]store.Summary, error) {
	ctx, sp := spantrace.Start(ctx, spantrace.LogList)
	defer sp.End()
	rows, err := l.listRows(ctx)
	sp.Add(spantrace.Rows, int64(len(rows)))
	return rows, err
}

func (l *Log) listRows(ctx context.Context) ([]store.Summary, error) {
	m := l.Memo
	if m == nil {
		return l.Pages.List(ctx)
	}
	stamp, ok, err := store.StampOf(ctx, l.Pages) // before the List it vouches for
	ok = ok && err == nil
	m.mu.Lock()
	if ok && m.stamped && stamp == m.stamp {
		defer m.mu.Unlock()
		return m.rows, nil
	}
	m.mu.Unlock()
	rows, err := l.Pages.List(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.rows, m.stamp, m.stamped, m.snap = slices.Clip(slices.Clone(rows)), stamp, ok, nil
	m.mu.Unlock()
	return rows, nil
}

func (l *Log) cards(ctx context.Context, rows []store.Summary) ([]History, error) {
	ctx, sp := spantrace.Start(ctx, spantrace.LogCards)
	defer sp.End()
	hs, err := l.readCards(ctx, rows)
	sp.Add(spantrace.Cards, int64(len(hs)))
	sp.Add(spantrace.Rows, int64(len(rows)))
	return hs, err
}

func (l *Log) readCards(ctx context.Context, rows []store.Summary) ([]History, error) {
	byCard, cards := groupByCard(rows)
	hs := make([]History, 0, len(cards))
	for _, c := range cards {
		h, err := l.history(ctx, c, byCard[c])
		if err != nil {
			return nil, err
		}
		hs = append(hs, h)
	}
	return hs, nil
}

// history reads the pages of rows, one card's or the board's. With a Memo, a card whose
// rows are the ones of the last read gets that read's history, and in any other only
// the pages with a new row are fetched and decoded. A read that fails keeps nothing.
func (l *Log) history(ctx context.Context, card string, rows []store.Summary) (History, error) {
	var mc *memoCard
	if l.Memo != nil {
		l.Memo.mu.Lock()
		defer l.Memo.mu.Unlock()
		if mc = l.Memo.cards[card]; mc != nil && slices.EqualFunc(mc.rows, rows, sameRow) {
			return mc.h.clone(), nil
		}
	}
	h := History{Card: card}
	pages := make(map[string]memoPage, len(rows))
	for _, row := range rows {
		p, ok := memoPage{}, false
		if mc != nil {
			p, ok = mc.pages[row.Path]
			ok = ok && sameRow(p.row, row)
		}
		if !ok {
			var err error
			if p, err = l.page(ctx, card, row); err != nil {
				return History{}, err
			}
		}
		pages[row.Path] = p
		if p.skip != "" {
			h.Skipped = append(h.Skipped, Skip{row.Path, p.skip})
			continue
		}
		h.Records = append(h.Records, p.rec)
	}
	slices.SortStableFunc(h.Records, func(a, b Record) int { return strings.Compare(a.ID, b.ID) })
	if l.Memo == nil {
		return h, nil
	}
	if l.Memo.cards == nil {
		l.Memo.cards = map[string]*memoCard{}
	}
	mc = &memoCard{rows: slices.Clone(rows), pages: pages}
	h.of = mc
	mc.h = h
	l.Memo.cards[card] = mc
	return h.clone(), nil
}

// page reads and decodes one page of card.
func (l *Log) page(ctx context.Context, card string, row store.Summary) (memoPage, error) {
	path := row.Path
	if c, _, _, ok := page.ParsePath(path); !ok || c != card {
		return memoPage{row: row, skip: UnknownLayout}, nil
	}
	v, tampered, err := l.version(ctx, path)
	if errors.Is(err, store.ErrUnrecoverable) {
		return memoPage{row: row, skip: TamperedUnrecoverable}, nil
	}
	if err != nil {
		return memoPage{}, err
	}
	e, err := page.Decode(path, v.Body)
	switch {
	case errors.Is(err, page.ErrPathMismatch):
		return memoPage{row: row, skip: PathMismatch}, nil
	case err != nil || !ids.Valid(e.ID):
		return memoPage{row: row, skip: Undecodable}, nil
	}
	return memoPage{row: row, rec: Record{Event: e, Path: path, Author: v.Author, Tampered: tampered, StoredAt: stamp.Of(v.CreatedAt)}}, nil
}

// version returns the version of path that counts, the first one, and whether the
// page has had another.
func (l *Log) version(ctx context.Context, path string) (store.Version, bool, error) {
	v, err := l.Pages.Latest(ctx, path)
	if err != nil || v.Supersedes == "" {
		return v, false, err
	}
	first, err := l.Pages.First(ctx, path)
	return first, true, err
}
