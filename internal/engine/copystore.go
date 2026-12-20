package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"berimbau/internal/event"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// CopyReport is what copy-store did. The counts are pages.
type CopyReport struct {
	Copied  int `json:"copied"`  // written by this run
	Already int `json:"already"` // already there with the same body
	Ignored int `json:"ignored"` // source pages that are not events (page.ParsePath refuses them)
}

// StoreID is the ID of the board's own store.
func (e *Engine) StoreID() string { return e.d.Config.Store.ID() }

// CacheDir is where the project at root keeps what it has read of the store storeID names.
func CacheDir(root, storeID string) string {
	return filepath.Join(root, ".berimbau", "runs", "cache", storeID)
}

// sourcePage is one event page of the board's store.
type sourcePage struct {
	v     store.Version
	event event.Event
}

func (p sourcePage) human() bool { return p.event.Actor.Kind == event.ActorHuman }

// CopyStore copies every event page of the board's store into dest, which writes as the
// person me. It keeps path and body, calls only List, Latest and Create on dest, and never
// changes the source. Nothing is written when the source or a page dest already holds
// refuses the copy, so it may run again after any failure.
func (e *Engine) CopyStore(ctx context.Context, dest store.Pages, me string) (CopyReport, error) {
	var report CopyReport
	unlock, err := e.commandLock(ctx)
	if err != nil {
		return report, err
	}
	defer unlock()

	pages, err := e.sourcePages(ctx, &report)
	if err != nil {
		return report, err
	}
	if err := othersEvents(pages, me); err != nil {
		return report, err
	}
	if err := e.openRuns(ctx); err != nil {
		return report, err
	}

	rows, err := dest.List(ctx)
	if err != nil {
		return report, err
	}
	there := map[string]bool{}
	for _, r := range rows {
		there[r.Path] = true
	}
	var missing []sourcePage
	for _, p := range pages {
		if !there[p.v.Path] {
			missing = append(missing, p)
			continue
		}
		if err := samePage(ctx, dest, p, me); err != nil {
			return report, err
		}
		report.Already++
	}

	// A person's pages go last: a key of another user is found out on a page that is not
	// one of theirs. When this run has no such page to write first, it writes a key check.
	slices.SortStableFunc(missing, func(a, b sourcePage) int {
		rank := func(p sourcePage) int {
			if p.human() {
				return 1
			}
			return 0
		}
		return cmp.Compare(rank(a), rank(b))
	})
	ownKey := false // a page this run wrote came back under me
	for _, p := range missing {
		if p.human() && !ownKey {
			if err := e.checkKey(ctx, dest, me); err != nil {
				return report, err
			}
			ownKey = true
		}
		n := store.NewPage{Path: p.v.Path, Body: p.v.Body, Kind: p.v.Kind, Tier: p.v.Tier, Pinned: p.v.Pinned}
		// A stored version carries no tags or abstract: they come from the event again.
		if enc, err := page.Encode(p.event); err == nil {
			n.Tags, n.Abstract = enc.Tags, enc.Abstract
		}
		err := dest.Create(ctx, n)
		if errors.Is(err, store.ErrExists) {
			if err := samePage(ctx, dest, p, me); err != nil {
				return report, err
			}
			report.Already++
			continue
		}
		if err != nil {
			return report, err
		}
		report.Copied++
		if !ownKey {
			if err := writtenBy(ctx, dest, n.Path, me); err != nil {
				return report, err
			}
			ownKey = true
		}
	}
	return report, nil
}

// checkKey writes a page that is not an event, under a new name, and refuses a key that
// writes as another user than me. The page stays: nothing is ever deleted.
func (e *Engine) checkKey(ctx context.Context, dest store.Pages, me string) error {
	path := "copy-store/key-check-" + e.d.IDs.New("") + ".md"
	if err := dest.Create(ctx, store.NewPage{Path: path, Body: "# copy-store key check\n"}); err != nil {
		return err
	}
	return writtenBy(ctx, dest, path, me)
}

// writtenBy refuses when the page this run wrote at path is not authored by me.
func writtenBy(ctx context.Context, dest store.Pages, path, me string) error {
	v, err := dest.Latest(ctx, path)
	if err != nil {
		return err
	}
	if !state.SameLogin(v.Author, me) {
		return fmt.Errorf("the destination's key belongs to another user than identity: %s was written by %q, and identity is %q; "+
			"nothing else was copied", path, v.Author, me)
	}
	return nil
}

// sourcePages reads every event page of the board's store, in path order, through the
// cache, so a tampered or deleted page is seen. It refuses the pages it cannot copy as
// they were first written.
func (e *Engine) sourcePages(ctx context.Context, report *CopyReport) ([]sourcePage, error) {
	rows, err := e.d.Pages.List(ctx)
	if err != nil {
		return nil, err
	}
	var pages []sourcePage
	var bad []string
	for _, r := range rows {
		if _, _, _, ok := page.ParsePath(r.Path); !ok {
			report.Ignored++
			continue
		}
		v, err := e.d.Pages.Latest(ctx, r.Path)
		if err != nil {
			return nil, err
		}
		if v.Supersedes != "" {
			bad = append(bad, r.Path+": tampered (it has more than one version, or was deleted)")
			continue
		}
		ev, err := page.Decode(r.Path, v.Body)
		if err != nil {
			bad = append(bad, r.Path+": "+err.Error())
			continue
		}
		v.Path = r.Path
		pages = append(pages, sourcePage{v, ev})
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("the source store holds pages that cannot be copied:\n%s", strings.Join(bad, "\n"))
	}
	return pages, nil
}

// othersEvents refuses a person's events other than me's: the destination stamps the
// copier as the author of every page.
func othersEvents(pages []sourcePage, me string) error {
	var others []string
	for _, p := range pages {
		ev := p.event
		if p.human() && !state.SameLogin(ev.Actor.ID, me) {
			others = append(others, fmt.Sprintf("event %s, card %s, %s by %s", ev.ID, cmp.Or(ev.Card, "board"), ev.Kind, ev.Actor.ID))
		}
	}
	if len(others) == 0 {
		return nil
	}
	return fmt.Errorf("these events are not %s's, and the destination would record them as written by %s:\n%s",
		me, me, strings.Join(others, "\n"))
}

// openRuns refuses while a card runs or has a run that has not ended: its events are
// still to come.
func (e *Engine) openRuns(ctx context.Context) error {
	_, cards, err := foldedSnapshot(ctx, e.log(), e.d.Memo)
	if err != nil {
		return err
	}
	var open []string
	for _, fc := range cards {
		if c := fc.Card; c.Status == state.Running || len(c.Open) > 0 {
			open = append(open, c.ID)
		}
	}
	if len(open) == 0 {
		return nil
	}
	return fmt.Errorf("these cards are running or have an open run: %s; let them finish (berimbau tick) or berimbau stop <card>",
		strings.Join(open, ", "))
}

// samePage refuses a page dest holds at p's path that is not p. ai-memory rewrites bodies
// on write, so the scrubbed body is the same page.
func samePage(ctx context.Context, dest store.Pages, p sourcePage, me string) error {
	v, err := dest.Latest(ctx, p.v.Path)
	if err != nil {
		return err
	}
	if v.Supersedes != "" || v.Body != p.v.Body && v.Body != page.Scrub(p.v.Body) {
		return fmt.Errorf("the destination already holds another page at %s", p.v.Path)
	}
	if p.human() && !state.SameLogin(v.Author, me) {
		return fmt.Errorf("the destination's %s is written by %q, not %s", p.v.Path, v.Author, me)
	}
	return nil
}
