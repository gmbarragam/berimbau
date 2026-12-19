package store

import (
	"context"
	"time"

	"berimbau/internal/spantrace"
)

// Traced is p that records its calls as spans (see spantrace), on the cache's side
// layer says. Create, List, ListUnder and Names are spans of their own; a Latest or a
// First is counted on the span in ctx, as it is read once per page. It keeps p's
// Stamper (not timed) and Scoper, and passes Changed through. With recording off it
// returns p itself.
func Traced(p Pages, layer spantrace.Layer) Pages {
	if !spantrace.On() {
		return p
	}
	t := traced{p, layer}
	st, hasStamp := p.(Stamper)
	sc, hasScope := p.(Scoper)
	switch {
	case hasStamp && hasScope:
		return struct {
			traced
			Stamper
			tracedScope
		}{t, st, tracedScope{sc, layer}}
	case hasStamp:
		return struct {
			traced
			Stamper
		}{t, st}
	case hasScope:
		return struct {
			traced
			tracedScope
		}{t, tracedScope{sc, layer}}
	}
	return t
}

type traced struct {
	Pages
	layer spantrace.Layer
}

func (t traced) name(above, below spantrace.Name) spantrace.Name {
	if t.layer == spantrace.Below {
		return below
	}
	return above
}

func (t traced) Create(ctx context.Context, p NewPage) error {
	ctx, s := spantrace.Start(ctx, t.name(spantrace.StoreAboveCreate, spantrace.StoreBelowCreate))
	defer s.End()
	return t.Pages.Create(ctx, p)
}

func (t traced) List(ctx context.Context) ([]Summary, error) {
	ctx, s := spantrace.Start(ctx, t.name(spantrace.StoreAboveList, spantrace.StoreBelowList))
	defer s.End()
	rows, err := t.Pages.List(ctx)
	s.Add(spantrace.Rows, int64(len(rows)))
	return rows, err
}

func (t traced) count(ctx context.Context, since time.Time) {
	s := spantrace.Current(ctx)
	if t.layer == spantrace.Below {
		s.CountBelowPage(time.Since(since))
	} else {
		s.CountPage(time.Since(since))
	}
}

func (t traced) Latest(ctx context.Context, path string) (Version, error) {
	start := time.Now()
	v, err := t.Pages.Latest(ctx, path)
	t.count(ctx, start)
	return v, err
}

func (t traced) First(ctx context.Context, path string) (Version, error) {
	start := time.Now()
	v, err := t.Pages.First(ctx, path)
	t.count(ctx, start)
	return v, err
}

type tracedScope struct {
	Scoper
	layer spantrace.Layer
}

func (t tracedScope) ListUnder(ctx context.Context, prefix string) ([]Summary, error) {
	name := spantrace.StoreAboveListUnder
	if t.layer == spantrace.Below {
		name = spantrace.StoreBelowListUnder
	}
	ctx, s := spantrace.Start(ctx, name)
	defer s.End()
	rows, err := t.Scoper.ListUnder(ctx, prefix)
	s.Add(spantrace.Rows, int64(len(rows)))
	return rows, err
}

func (t tracedScope) Names(ctx context.Context, prefix string) ([]string, error) {
	name := spantrace.StoreAboveNames
	if t.layer == spantrace.Below {
		name = spantrace.StoreBelowNames
	}
	ctx, s := spantrace.Start(ctx, name)
	defer s.End()
	names, err := t.Scoper.Names(ctx, prefix)
	s.Add(spantrace.Rows, int64(len(names)))
	return names, err
}
