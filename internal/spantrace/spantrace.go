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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

	// One pass of a loop.
	Tick  Name = "tick"  // one tick of tick, tick --watch, serve
	Poll  Name = "poll"  // an idle poll of tick --watch --forever
	Sleep Name = "sleep" // the wait between passes of tick --watch and serve

	// Locks: the wait for it and the time it is held. The kind is in the name, never the path.
	LockWaitProject Name = "lock.wait.project"
	LockHeldProject Name = "lock.held.project"
	LockWaitMachine Name = "lock.wait.machine"
	LockHeldMachine Name = "lock.held.machine"
	LockWaitHook    Name = "lock.wait.hook" // the card's workspace.lock
	LockHeldHook    Name = "lock.held.hook"
	LockWaitNotify  Name = "lock.wait.notify" // runs/notify/.lock
	LockHeldNotify  Name = "lock.held.notify"

	// What starts a process. Each carries only Exit.
	Git           Name = "git"            // each call of gitrepo
	Hook          Name = "hook"           // each workspace hook
	Check         Name = "check"          // each check process the engine starts or waits for
	NotifyProcess Name = "notify.process" // each notifier process
	RunLaunch     Name = "run.launch"     // the claim to the supervisor start
	RunSettle     Name = "run.settle"     // settling a run: Finish, CloseOrphan, Interrupt

	// One per Action of a tick.
	ActDropJob          Name = "act.drop_job"
	ActCloseOrphan      Name = "act.close_orphan"
	ActAdopt            Name = "act.adopt"
	ActLoseLaunch       Name = "act.lose_launch"
	ActFinish           Name = "act.finish"
	ActInterrupt        Name = "act.interrupt"
	ActBackstop         Name = "act.backstop"
	ActRunCheck         Name = "act.run_check"
	ActPrepareWorkspace Name = "act.prepare_workspace"
	ActReleaseWorkspace Name = "act.release_workspace"
	ActWaitCheck        Name = "act.wait_check"
	ActRecordCheck      Name = "act.record_check"
	ActAdvance          Name = "act.advance"
	ActDone             Name = "act.done"
	ActLand             Name = "act.land"
	ActPark             Name = "act.park"
	ActLaunch           Name = "act.launch"
)

// Names is every Name, for a test that checks what a trace can hold.
var Names = []Name{Command, LogList, LogCards, Fold,
	StoreAboveList, StoreAboveListUnder, StoreAboveNames, StoreAboveCreate,
	StoreBelowList, StoreBelowListUnder, StoreBelowNames, StoreBelowCreate,
	Tick, Poll, Sleep,
	LockWaitProject, LockHeldProject, LockWaitMachine, LockHeldMachine, LockWaitHook, LockHeldHook,
	LockWaitNotify, LockHeldNotify,
	Git, Hook, Check, NotifyProcess, RunLaunch, RunSettle,
	ActDropJob, ActCloseOrphan, ActAdopt, ActLoseLaunch, ActFinish, ActInterrupt, ActBackstop,
	ActRunCheck, ActPrepareWorkspace, ActReleaseWorkspace, ActWaitCheck, ActRecordCheck,
	ActAdvance, ActDone, ActLand, ActPark, ActLaunch}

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
	Exit           Attr = "exit"          // an exit code
)

// Attrs is every Attr, for a test that checks what a trace can hold.
var Attrs = []Attr{Pages, PageNanos, BelowPages, BelowPageNanos, Rows, Cards, Events, Exit}

// Layer says on which side of the cache a store call is.
type Layer int

const (
	Above Layer = iota // between the engine and the cache
	Below              // between the cache and the backend
)

const (
	maxSpans = 5000
	maxAge   = 24 * time.Hour
	bufSize  = 32 << 10
)

// maxDirSize is the size cap of the trace directory; a variable for tests.
var maxDirSize int64 = 16 << 20

// recorder is the open trace file of this process.
type recorder struct {
	proc  string
	start time.Time // monotonic: the zero of every span's start
	next  atomic.Uint64

	mu   sync.Mutex
	f    *os.File
	bw   *bufio.Writer
	n    int // spans written to the current file
	dir  string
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
	return &recorder{proc: proc, start: now, dir: dir, f: f, bw: bufio.NewWriterSize(f, bufSize)}
}

// traceName matches a file this package wrote: <unix ns>-<pid>.jsonl.
var traceName = regexp.MustCompile(`^\d+-\d+\.jsonl$`)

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
		if !e.Type().IsRegular() || !traceName.MatchString(e.Name()) {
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

// SetSpanCapForTest sets the number of spans a file holds before the next one opens, for
// tests of other packages, and returns what undoes it.
func SetSpanCapForTest(n int) (restore func()) {
	was := spanCap
	spanCap = n
	return func() { spanCap = was }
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

// roll flushes and closes the full file and opens the next one, with r.mu held. It
// reports whether there is a file to write to. The new file has the same proc inside
// and a new name, so traceName and prune still match it.
func (r *recorder) roll() bool {
	if r.bw.Flush() != nil {
		r.fail()
		return false
	}
	r.f.Close()
	r.f = nil
	prune(r.dir)
	name := strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + strconv.Itoa(os.Getpid()) + ".jsonl"
	f, err := openFile(filepath.Join(r.dir, name))
	if err != nil {
		cur.CompareAndSwap(r, off)
		return false
	}
	r.f = f
	r.bw.Reset(f)
	r.n = 0
	return true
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
	if p, ok := ctx.Value(ctxKey{}).(*Span); ok && p != nil {
		s.parent = p.id
	}
	return context.WithValue(ctx, ctxKey{}, s), s
}

// ExitCode is the value for the Exit attribute of a process that ended with err: 0 for
// nil, the exit status of an *exec.ExitError, -1 for any other failure (it did not run).
func ExitCode(err error) int64 {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return int64(ee.ExitCode())
	}
	return -1
}

// Detach is ctx without the current span, so the next Start is a root (parent 0).
// With recording off it returns ctx untouched.
func Detach(ctx context.Context) context.Context {
	if cur.Load() == off {
		return ctx
	}
	if p, ok := ctx.Value(ctxKey{}).(*Span); !ok || p == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, (*Span)(nil))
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
	if r.f == nil {
		return
	}
	if r.n >= spanCap && !r.roll() {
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
	if len(b) > r.bw.Available() && r.bw.Flush() != nil {
		r.fail()
		return
	}
	if _, err := r.bw.Write(b); err != nil {
		r.fail()
	}
}
