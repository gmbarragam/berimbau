// Package spantrace is an optional recorder of where berimbau's own time goes. With
// BERIMBAU_TRACE set to a directory, each process writes one JSON-lines file of timed
// spans there; unset or empty, nothing is created and Start costs one atomic load.
//
// A span has a Name and integer attributes keyed by Attr, both constants of this
// package, so no text of a board (a path, a title, a card id, an argument) can be
// recorded. The line format may change between versions.
package spantrace

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Name is what a span measures. Only the constants below are used.
type Name string

const (
	Command  Name = "command"   // one run of Main
	LogList  Name = "log.list"  // eventlog: the listing of the store, memoised or not
	LogCards Name = "log.cards" // eventlog: reading the cards of a listing
	Fold     Name = "fold"      // state: folding the histories of a read

	StoreAboveList      Name = "store.above.list" // calls into the store above the cache
	StoreAboveListUnder Name = "store.above.list_under"
	StoreAboveNames     Name = "store.above.names"
	StoreAboveCreate    Name = "store.above.create"
	StoreBelowList      Name = "store.below.list" // calls the cache passes on to the backend
	StoreBelowListUnder Name = "store.below.list_under"
	StoreBelowNames     Name = "store.below.names"
	StoreBelowCreate    Name = "store.below.create"
)

// Names is every Name, for a test that checks what a trace can hold.
var Names = []Name{Command, LogList, LogCards, Fold,
	StoreAboveList, StoreAboveListUnder, StoreAboveNames, StoreAboveCreate,
	StoreBelowList, StoreBelowListUnder, StoreBelowNames, StoreBelowCreate}

// Attr is the key of an integer a span carries. Only the constants below are used.
type Attr string

const (
	Pages          Attr = "pages"         // page reads (Latest, First) above the cache, counted on the span
	PageNanos      Attr = "page_ns"       // the time those reads took
	BelowPages     Attr = "below_pages"   // page reads that reached the backend
	BelowPageNanos Attr = "below_page_ns" // the time those took
	Rows           Attr = "rows"          // rows a listing returned
	Cards          Attr = "cards"         // cards read
	Events         Attr = "events"        // records folded
)

// Attrs is every Attr, for a test that checks what a trace can hold.
var Attrs = []Attr{Pages, PageNanos, BelowPages, BelowPageNanos, Rows, Cards, Events}

// Layer says on which side of the cache a store call is.
type Layer int

const (
	Above Layer = iota // between the engine and the cache
	Below              // between the cache and the backend
)

const (
	maxSpans   = 5000
	maxAge     = 24 * time.Hour
	maxDirSize = 16 << 20
	bufSize    = 32 << 10
)

// recorder is the open trace file of this process.
type recorder struct {
	proc  string
	start time.Time // monotonic: the zero of every span's start
	next  atomic.Uint64

	mu   sync.Mutex
	f    *os.File
	bw   *bufio.Writer
	n    int // spans written
	line []byte
}

// cur is nil until the first use, off (the sentinel) when recording is off.
var (
	cur  atomic.Pointer[recorder]
	off  = &recorder{}
	once sync.Mutex

	openFile = func(path string) (*os.File, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	}
	spanCap = maxSpans
)

func get() *recorder {
	r := cur.Load()
	if r == nil {
		r = open()
	}
	return r
}

// On reports whether this process records.
func On() bool { return get() != off }

// Reset closes the recorder and forgets it, so the next use reads BERIMBAU_TRACE again.
// Tests use it after they set the variable.
func Reset() {
	once.Lock()
	defer once.Unlock()
	if r := cur.Swap(nil); r != nil && r != off {
		r.mu.Lock()
		if r.f != nil {
			r.bw.Flush()
			r.f.Close()
			r.f = nil
		}
		r.mu.Unlock()
	}
}

func open() *recorder {
	once.Lock()
	defer once.Unlock()
	if r := cur.Load(); r != nil {
		return r
	}
	r := openNew()
	cur.Store(r)
	return r
}

func openNew() *recorder {
	dir := os.Getenv("BERIMBAU_TRACE")
	if dir == "" {
		return off
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return off
	}
	prune(dir)
	now := time.Now()
	proc := strconv.FormatInt(now.UnixNano(), 10) + "-" + strconv.Itoa(os.Getpid())
	f, err := openFile(filepath.Join(dir, proc+".jsonl"))
	if err != nil {
		return off
	}
	return &recorder{proc: proc, start: now, f: f, bw: bufio.NewWriterSize(f, bufSize)}
}

// isTraceName tells a file this package wrote: <unix ns>-<pid>.jsonl.
func isTraceName(name string) bool {
	stem, ok := cutSuffix(name, ".jsonl")
	if !ok {
		return false
	}
	a, b, ok := cut(stem, '-')
	return ok && digits(a) && digits(b)
}

func cutSuffix(s, suf string) (string, bool) {
	if len(s) >= len(suf) && s[len(s)-len(suf):] == suf {
		return s[:len(s)-len(suf)], true
	}
	return s, false
}

func cut(s string, c byte) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// prune removes trace files older than a day, then the oldest while the rest is over the
// size cap. Only files with the trace name are touched; errors are ignored.
func prune(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type file struct {
		path string
		mod  time.Time
		size int64
	}
	var files []file
	var total int64
	for _, e := range entries {
		if !e.Type().IsRegular() || !isTraceName(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if time.Since(fi.ModTime()) > maxAge {
			os.Remove(p)
			continue
		}
		files = append(files, file{p, fi.ModTime(), fi.Size()})
		total += fi.Size()
	}
	slices.SortFunc(files, func(a, b file) int { return a.mod.Compare(b.mod) })
	for _, f := range files {
		if total <= maxDirSize {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}

// Flush writes what is buffered. Main calls it as it ends.
func Flush() {
	r := cur.Load()
	if r == nil || r == off {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f != nil && r.bw.Flush() != nil {
		r.fail()
	}
}

// fail turns recording off for good, with r.mu held.
func (r *recorder) fail() {
	cur.CompareAndSwap(r, off)
	r.f.Close()
	r.f = nil
}

type ctxKey struct{}

// Span is one timed piece of work. A nil *Span is a span that records nothing.
type Span struct {
	r      *recorder
	name   Name
	id     uint64
	parent uint64
	start  time.Time
	ended  atomic.Bool

	pages, pageNs, belowPages, belowNs atomic.Int64

	mu    sync.Mutex
	attrs map[Attr]int64
}

// Start begins a span named name, a child of the span in ctx. With recording off it
// returns ctx and a nil span, and costs one atomic load.
func Start(ctx context.Context, name Name) (context.Context, *Span) {
	r := cur.Load()
	if r == off {
		return ctx, nil
	}
	if r == nil {
		if r = open(); r == off {
			return ctx, nil
		}
	}
	s := &Span{r: r, name: name, id: r.next.Add(1), start: time.Now()}
	if p, ok := ctx.Value(ctxKey{}).(*Span); ok {
		s.parent = p.id
	}
	return context.WithValue(ctx, ctxKey{}, s), s
}

// Current is the span in ctx, or nil.
func Current(ctx context.Context) *Span {
	if cur.Load() == off {
		return nil
	}
	s, _ := ctx.Value(ctxKey{}).(*Span)
	return s
}

// Add sets attr on the span to v plus what it had.
func (s *Span) Add(a Attr, v int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.attrs == nil {
		s.attrs = map[Attr]int64{}
	}
	s.attrs[a] += v
	s.mu.Unlock()
}

// CountPage counts one page read that took d on the span, in the place of a span of its own.
func (s *Span) CountPage(d time.Duration) {
	if s == nil {
		return
	}
	s.pages.Add(1)
	s.pageNs.Add(int64(d))
}

// CountBelowPage is CountPage for a read that reached the backend below the cache.
func (s *Span) CountBelowPage(d time.Duration) {
	if s == nil {
		return
	}
	s.belowPages.Add(1)
	s.belowNs.Add(int64(d))
}

// End records the span. A second End does nothing.
func (s *Span) End() {
	if s == nil || !s.ended.CompareAndSwap(false, true) {
		return
	}
	dur := time.Since(s.start)
	attrs := map[Attr]int64{}
	s.mu.Lock()
	for k, v := range s.attrs {
		attrs[k] = v
	}
	s.mu.Unlock()
	for _, c := range []struct {
		a Attr
		v int64
	}{{Pages, s.pages.Load()}, {PageNanos, s.pageNs.Load()}, {BelowPages, s.belowPages.Load()}, {BelowPageNanos, s.belowNs.Load()}} {
		if c.v != 0 {
			attrs[c.a] += c.v
		}
	}
	r := s.r
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil || r.n >= spanCap {
		return
	}
	r.n++
	b := append(r.line[:0], `{"name":"`...)
	b = append(b, s.name...)
	b = append(b, `","proc":"`...)
	b = append(b, r.proc...)
	b = append(b, `","id":`...)
	b = strconv.AppendUint(b, s.id, 10)
	b = append(b, `,"parent":`...)
	b = strconv.AppendUint(b, s.parent, 10)
	b = append(b, `,"start":`...)
	b = strconv.AppendInt(b, int64(s.start.Sub(r.start)), 10)
	b = append(b, `,"dur":`...)
	b = strconv.AppendInt(b, int64(dur), 10)
	b = append(b, `,"attrs":{`...)
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, string(k))
	}
	slices.Sort(keys)
	for i, k := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '"')
		b = append(b, k...)
		b = append(b, `":`...)
		b = strconv.AppendInt(b, attrs[Attr(k)], 10)
	}
	b = append(b, "}}\n"...)
	r.line = b
	if _, err := r.bw.Write(b); err != nil {
		r.fail()
	}
}
