package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/spantrace"
	"berimbau/internal/store"
)

type fakePages struct{}

func (fakePages) Create(context.Context, store.NewPage) error { return store.ErrExists }
func (fakePages) List(context.Context) ([]store.Summary, error) {
	return []store.Summary{{Path: "a"}, {Path: "b"}}, nil
}
func (fakePages) Latest(context.Context, string) (store.Version, error) {
	return store.Version{}, store.ErrNotFound
}
func (fakePages) First(context.Context, string) (store.Version, error) {
	return store.Version{}, store.ErrUnrecoverable
}
func (fakePages) Changed(context.Context, time.Time, string) ([]store.Summary, string, error) {
	return nil, "next", nil
}

type fakeStamp struct{ fakePages }

func (fakeStamp) Stamp(context.Context) (string, bool, error) { return "s", true, nil }

type fakeScope struct{ fakePages }

func (fakeScope) ListUnder(context.Context, string) ([]store.Summary, error) {
	return []store.Summary{{Path: "a/1"}}, nil
}
func (fakeScope) Names(context.Context, string) ([]string, error) {
	return []string{"a", "b", "c"}, nil
}

type fakeBoth struct {
	fakeStamp
	fakeScope
}

func (fakeBoth) Create(context.Context, store.NewPage) error { return nil }
func (fakeBoth) List(ctx context.Context) ([]store.Summary, error) {
	return fakeScope{}.List(ctx)
}
func (fakeBoth) Latest(ctx context.Context, p string) (store.Version, error) {
	return fakeScope{}.Latest(ctx, p)
}
func (fakeBoth) First(ctx context.Context, p string) (store.Version, error) {
	return fakeScope{}.First(ctx, p)
}
func (fakeBoth) Changed(ctx context.Context, s time.Time, c string) ([]store.Summary, string, error) {
	return fakeScope{}.Changed(ctx, s, c)
}

func record(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trace")
	t.Setenv("BERIMBAU_TRACE", dir)
	spantrace.Reset()
	t.Cleanup(spantrace.Reset)
	return dir
}

func TestTracedKeepsStamperAndScoper(t *testing.T) {
	record(t)
	for _, tc := range []struct {
		name         string
		p            store.Pages
		stamp, scope bool
	}{
		{"neither", fakePages{}, false, false},
		{"stamp", fakeStamp{}, true, false},
		{"scope", fakeScope{}, false, true},
		{"both", fakeBoth{}, true, true},
	} {
		for _, layer := range []spantrace.Layer{spantrace.Above, spantrace.Below} {
			got := store.Traced(tc.p, layer)
			if _, ok := got.(store.Stamper); ok != tc.stamp {
				t.Errorf("%s: Stamper = %v, want %v", tc.name, ok, tc.stamp)
			}
			if _, ok := store.ScopeOf(got); ok != tc.scope {
				t.Errorf("%s: Scoper = %v, want %v", tc.name, ok, tc.scope)
			}
			if tc.stamp {
				if s, ok, err := store.StampOf(context.Background(), got); s != "s" || !ok || err != nil {
					t.Errorf("%s: Stamp = %q %v %v", tc.name, s, ok, err)
				}
			}
		}
	}
}

func TestTracedOffIsThePages(t *testing.T) {
	t.Setenv("BERIMBAU_TRACE", "")
	spantrace.Reset()
	p := fakeBoth{}
	if got := store.Traced(p, spantrace.Above); got != store.Pages(p) {
		t.Error("with recording off Traced wrapped the store")
	}
}

func TestTracedRecordsEachCall(t *testing.T) {
	dir := record(t)
	ctx, root := spantrace.Start(context.Background(), spantrace.Command)
	p := store.Traced(fakeBoth{}, spantrace.Above)
	q := store.Traced(fakeBoth{}, spantrace.Below)
	if err := p.Create(ctx, store.NewPage{}); err != nil {
		t.Error(err)
	}
	p.List(ctx)
	sc, _ := store.ScopeOf(p)
	sc.ListUnder(ctx, "a/")
	sc.Names(ctx, "")
	for i := 0; i < 3; i++ {
		p.Latest(ctx, "x")
	}
	p.First(ctx, "x")
	q.Latest(ctx, "x")
	if _, next, _ := p.Changed(ctx, time.Time{}, ""); next != "next" {
		t.Errorf("Changed cursor = %q", next)
	}
	root.End()
	spantrace.Flush()

	// Errors pass through unchanged.
	e := store.Traced(fakePages{}, spantrace.Above)
	if err := e.Create(ctx, store.NewPage{}); !errors.Is(err, store.ErrExists) {
		t.Errorf("Create err = %v, want ErrExists", err)
	}
	if _, err := e.Latest(ctx, "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Latest err = %v", err)
	}
	if _, err := e.First(ctx, "x"); !errors.Is(err, store.ErrUnrecoverable) {
		t.Errorf("First err = %v", err)
	}

	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	b, _ := os.ReadFile(files[0])
	names := map[string]int{}
	attrs := map[string]map[string]int64{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var s struct {
			Name  string
			Attrs map[string]int64
		}
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatal(err)
		}
		names[s.Name]++
		attrs[s.Name] = s.Attrs
	}
	for _, n := range []string{"store.above.create", "store.above.list", "store.above.list_under", "store.above.names", "command"} {
		if names[n] != 1 {
			t.Errorf("%s: %d spans, want 1 (%v)", n, names[n], names)
		}
	}
	if len(names) != 5 {
		t.Errorf("a page read or Changed made a span: %v", names)
	}
	if attrs["command"]["pages"] != 4 || attrs["command"]["below_pages"] != 1 {
		t.Errorf("command attrs = %v, want pages 4, below_pages 1", attrs["command"])
	}
	if attrs["store.above.names"]["rows"] != 3 || attrs["store.above.list"]["rows"] != 2 {
		t.Errorf("rows: %v", attrs)
	}
}
