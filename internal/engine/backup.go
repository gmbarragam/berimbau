package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"berimbau/internal/backup"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// errTeamBoard refuses a board whose events several people write: one person's restore
// would record them all as theirs.
var errTeamBoard = errors.New("this board is on an ai-memory server, which several people may write to: back up the server (ai-memory backup)")

// BackedUp is a board's events and the cards a person should know about before they rely
// on the copy.
type BackedUp struct {
	backup.File
	Cards      int      // in the backup
	Unfinished []string // cards neither done nor cancelled
}

// Backup reads every event of the board. It writes nothing.
func (e *Engine) Backup(ctx context.Context) (BackedUp, error) {
	me := e.d.Config.Identity
	b := BackedUp{File: backup.File{Identity: me}}
	if e.d.Config.Store.Kind == "ai-memory" {
		return b, errTeamBoard
	}
	unlock, err := e.commandLock(ctx)
	if err != nil {
		return b, err
	}
	defer unlock()
	pages, err := e.sourcePages(ctx, &CopyReport{})
	if err != nil {
		return b, err
	}
	if err := othersEvents(pages, me); err != nil {
		return b, err
	}
	for _, p := range pages {
		b.Pages = append(b.Pages, store.NewPage{Path: p.v.Path, Body: p.v.Body, Kind: p.v.Kind, Tier: p.v.Tier, Pinned: p.v.Pinned})
	}
	_, cards, err := foldedSnapshot(ctx, e.log(), e.d.Memo)
	if err != nil {
		return b, err
	}
	b.Cards = len(cards)
	for _, fc := range cards {
		c := fc.Card
		if c.Status == state.Running || len(c.Open) > 0 {
			b.Running = append(b.Running, c.ID)
		}
		if c.Status != state.Done && c.Status != state.Cancelled {
			b.Unfinished = append(b.Unfinished, c.ID)
		}
	}
	return b, nil
}

// Restored is what Restore did. The counts are events.
type Restored struct {
	Restored int `json:"restored"` // written by this run
	Already  int `json:"already"`  // already there with the same body
}

// Restore writes the events of f into the board's store. It refuses, before it writes
// anything, a store with an event f does not have, so it fills an empty board or finishes
// a restore that stopped half way, and never mixes two histories. It calls ready after
// those checks and before the first write, and not at all when there is nothing to write.
func (e *Engine) Restore(ctx context.Context, f backup.File, ready func() error) (Restored, error) {
	var report Restored
	me := e.d.Config.Identity
	if e.d.Config.Store.Kind == "ai-memory" {
		return report, errTeamBoard
	}
	if !state.SameLogin(f.Identity, me) {
		return report, fmt.Errorf("the backup is %s's and identity here is %s: set identity = %q in config.toml", f.Identity, me, f.Identity)
	}
	want := map[string]sourcePage{}
	var pages []sourcePage
	for _, n := range f.Pages {
		ev, err := page.Decode(n.Path, n.Body)
		if err != nil {
			return report, fmt.Errorf("the backup's %s: %w", n.Path, err)
		}
		p := sourcePage{store.Version{Path: n.Path, Body: n.Body, Kind: n.Kind, Tier: n.Tier, Pinned: n.Pinned}, ev}
		want[n.Path] = p
		pages = append(pages, p)
	}
	if len(want) != len(pages) {
		return report, errors.New("the backup names a page twice")
	}
	if err := othersEvents(pages, me); err != nil {
		return report, err
	}

	unlock, err := e.commandLock(ctx)
	if err != nil {
		return report, err
	}
	defer unlock()
	rows, err := e.d.Pages.List(ctx)
	if err != nil {
		return report, err
	}
	there := map[string]bool{}
	gone := 0
	for _, r := range rows {
		if _, _, _, ok := page.ParsePath(r.Path); !ok {
			continue
		}
		if r.Gone {
			gone++
			continue
		}
		p, ok := want[r.Path]
		if !ok {
			return report, fmt.Errorf("this board already has events the backup does not, such as %s: nothing was written", r.Path)
		}
		if err := samePage(ctx, e.d.Pages, p, me); err != nil {
			return report, fmt.Errorf("%w: nothing was written", err)
		}
		there[r.Path] = true
	}
	if gone > 0 {
		// Written again, they would read as tampered: the cache holds the first writing.
		return report, fmt.Errorf("%d events are gone from this board's store, and the cache of this machine still has them: "+
			"move %s away and run the same command again; nothing was written", gone, CacheDir(e.d.Root, e.StoreID()))
	}
	report.Already = len(there)
	var missing []store.NewPage
	for _, n := range f.Pages {
		if !there[n.Path] {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		return report, nil
	}
	if err := ready(); err != nil {
		return report, err
	}
	report.Restored, err = createAll(ctx, e.d.Pages, missing)
	if err != nil {
		return report, fmt.Errorf("restored %d of %d events; run the same command to go on: %w", report.Restored, len(missing), err)
	}
	return report, nil
}

// restoreWriters is how many events Restore writes at once. Each write waits for the disk
// to keep it, and the disk keeps several for the price of one.
const restoreWriters = 32

// createAll creates pages in dest, in no order, and returns how many it created. After a
// failure it starts no other.
func createAll(ctx context.Context, dest store.Pages, pages []store.NewPage) (int, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var created atomic.Int64
	todo := make(chan store.NewPage)
	var writers sync.WaitGroup
	for range restoreWriters {
		writers.Go(func() {
			for n := range todo {
				if err := dest.Create(ctx, n); err != nil {
					cancel(err)
					return
				}
				created.Add(1)
			}
		})
	}
send:
	for _, n := range pages {
		select {
		case todo <- n:
		case <-ctx.Done():
			break send
		}
	}
	close(todo)
	writers.Wait()
	return int(created.Load()), context.Cause(ctx)
}
