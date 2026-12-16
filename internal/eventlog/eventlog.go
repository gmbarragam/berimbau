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

	"berimbau/internal/event"
	"berimbau/internal/ids"
	"berimbau/internal/page"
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
}

// Log writes events stamped with its base Actor, Engine and Flow.
type Log struct {
	Pages  store.Pages
	IDs    ids.IDGen
	Clock  ids.Clock
	Actor  event.Actor
	Engine string
	Flow   string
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
	rows, err := l.Pages.List(ctx)
	if err != nil {
		return History{}, err
	}
	prefix := "cards/" + card + "/"
	var paths []string
	for _, r := range rows {
		if strings.HasPrefix(r.Path, prefix) {
			paths = append(paths, r.Path)
		}
	}
	return l.history(ctx, card, paths)
}

// Resolve turns a card id, or a unique prefix of one, into the card id.
func (l *Log) Resolve(ctx context.Context, ref string) (string, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if ref == "" {
		return "", fmt.Errorf("no card given")
	}
	rows, err := l.Pages.List(ctx)
	if err != nil {
		return "", err
	}
	var found []string
	for _, r := range rows {
		card, _, _, ok := page.ParsePath(r.Path)
		if ok && strings.HasPrefix(card, ref) && (len(found) == 0 || found[len(found)-1] != card) {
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
	rows, err := l.Pages.List(ctx)
	if err != nil {
		return "", err
	}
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
	return newest, nil
}

// LoadBoard reads the board's own events, board/events/, as a History with Card "".
func (l *Log) LoadBoard(ctx context.Context) (History, error) {
	rows, err := l.Pages.List(ctx)
	if err != nil {
		return History{}, err
	}
	return l.board(ctx, rows)
}

func (l *Log) board(ctx context.Context, rows []store.Summary) (History, error) {
	var paths []string
	for _, r := range rows {
		if strings.HasPrefix(r.Path, "board/") {
			paths = append(paths, r.Path)
		}
	}
	return l.history(ctx, "", paths)
}

// LoadAll reads every card's history with one List, ordered by card id.
func (l *Log) LoadAll(ctx context.Context) ([]History, error) {
	rows, err := l.Pages.List(ctx)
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
	rows, err := l.Pages.List(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	board, err := l.board(ctx, rows)
	if err != nil {
		return Snapshot{}, err
	}
	cards, err := l.cards(ctx, rows)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Board: board, Cards: cards}, nil
}

func (l *Log) cards(ctx context.Context, rows []store.Summary) ([]History, error) {
	byCard := map[string][]string{}
	for _, r := range rows {
		rest, ok := strings.CutPrefix(r.Path, "cards/")
		if !ok {
			continue
		}
		card, _, ok := strings.Cut(rest, "/")
		if ok && card != "" {
			byCard[card] = append(byCard[card], r.Path)
		}
	}
	cards := make([]string, 0, len(byCard))
	for c := range byCard {
		cards = append(cards, c)
	}
	slices.Sort(cards)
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

func (l *Log) history(ctx context.Context, card string, paths []string) (History, error) {
	h := History{Card: card}
	for _, path := range paths {
		if c, _, _, ok := page.ParsePath(path); !ok || c != card {
			h.Skipped = append(h.Skipped, Skip{path, UnknownLayout})
			continue
		}
		v, tampered, err := l.version(ctx, path)
		if errors.Is(err, store.ErrUnrecoverable) {
			h.Skipped = append(h.Skipped, Skip{path, TamperedUnrecoverable})
			continue
		}
		if err != nil {
			return History{}, err
		}
		e, err := page.Decode(path, v.Body)
		switch {
		case errors.Is(err, page.ErrPathMismatch):
			h.Skipped = append(h.Skipped, Skip{path, PathMismatch})
			continue
		case err != nil || !ids.Valid(e.ID):
			h.Skipped = append(h.Skipped, Skip{path, Undecodable})
			continue
		}
		h.Records = append(h.Records, Record{Event: e, Path: path, Author: v.Author, Tampered: tampered, StoredAt: stamp.Of(v.CreatedAt)})
	}
	slices.SortStableFunc(h.Records, func(a, b Record) int { return strings.Compare(a.ID, b.ID) })
	return h, nil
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
