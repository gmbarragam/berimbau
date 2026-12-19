package spantrace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type line struct {
	Name   string           `json:"name"`
	Proc   string           `json:"proc"`
	ID     uint64           `json:"id"`
	Parent uint64           `json:"parent"`
	Start  int64            `json:"start"`
	Dur    int64            `json:"dur"`
	Attrs  map[string]int64 `json:"attrs"`
}

// on turns recording on in a fresh directory and returns it.
func on(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trace")
	t.Setenv("BERIMBAU_TRACE", dir)
	Reset()
	t.Cleanup(func() { Reset() })
	return dir
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	return m
}

// lines flushes and decodes every line of the one file in dir.
func lines(t *testing.T, dir string) []line {
	t.Helper()
	Flush()
	fs := files(t, dir)
	if len(fs) != 1 {
		t.Fatalf("files = %v, want one", fs)
	}
	b, err := os.ReadFile(fs[0])
	if err != nil {
		t.Fatal(err)
	}
	var out []line
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if l == "" {
			continue
		}
		var x line
		if err := json.Unmarshal([]byte(l), &x); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		out = append(out, x)
	}
	return out
}

func TestOffCreatesNothing(t *testing.T) {
	for _, v := range []string{"", "unset"} {
		dir := filepath.Join(t.TempDir(), "trace")
		if v == "" {
			t.Setenv("BERIMBAU_TRACE", "")
		} else {
			os.Unsetenv("BERIMBAU_TRACE")
		}
		Reset()
		ctx, s := Start(context.Background(), Command)
		s.Add(Rows, 1)
		s.End()
		Flush()
		if s != nil || ctx != context.Background() || On() {
			t.Errorf("%q: span %v, on %v", v, s, On())
		}
		if _, err := os.Stat(dir); err == nil {
			t.Errorf("%q: %s exists", v, dir)
		}
	}
	Reset()
}

func TestNilSpanSafe(t *testing.T) {
	var s *Span
	s.Add(Rows, 1)
	s.CountPage(time.Second)
	s.CountBelowPage(time.Second)
	s.End()
	if Current(context.Background()) != nil {
		t.Error("Current of an empty ctx is not nil")
	}
}

func BenchmarkStartOff(b *testing.B) {
	b.Setenv("BERIMBAU_TRACE", "")
	Reset()
	ctx := context.Background()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, s := Start(ctx, LogList)
		s.End()
	}
}

func TestStartOffAllocatesNothing(t *testing.T) {
	t.Setenv("BERIMBAU_TRACE", "")
	Reset()
	ctx := context.Background()
	if n := testing.AllocsPerRun(100, func() {
		_, s := Start(Detach(ctx), LogList)
		s.Add(Exit, 1)
		s.End()
	}); n != 0 {
		t.Errorf("allocs = %v, want 0", n)
	}
}

func TestParentFromContext(t *testing.T) {
	dir := on(t)
	ctx, root := Start(context.Background(), Command)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, s := Start(ctx, LogList)
			_, g := Start(c, Fold)
			g.End()
			s.End()
		}()
	}
	wg.Wait()
	root.End()
	byID := map[uint64]line{}
	var rootID uint64
	ls := lines(t, dir)
	for _, l := range ls {
		if _, dup := byID[l.ID]; dup {
			t.Fatalf("id %d twice", l.ID)
		}
		byID[l.ID] = l
		if l.Name == "command" {
			rootID = l.ID
		}
	}
	if len(ls) != 17 {
		t.Fatalf("%d lines, want 17", len(ls))
	}
	for _, l := range ls {
		switch l.Name {
		case "log.list":
			if l.Parent != rootID {
				t.Errorf("log.list parent %d, want %d", l.Parent, rootID)
			}
		case "fold":
			if byID[l.Parent].Name != "log.list" {
				t.Errorf("fold parent is %q", byID[l.Parent].Name)
			}
		}
	}
}

func TestLineShape(t *testing.T) {
	dir := on(t)
	_, s := Start(context.Background(), LogCards)
	s.Add(Cards, 3)
	s.Add(Rows, 7)
	s.End()
	s.End() // a second End writes nothing
	ls := lines(t, dir)
	if len(ls) != 1 {
		t.Fatalf("%d lines", len(ls))
	}
	l := ls[0]
	if l.Name != "log.cards" || l.ID != 1 || l.Parent != 0 || l.Dur < 0 || l.Start < 0 || l.Proc == "" {
		t.Errorf("line = %+v", l)
	}
	if l.Attrs["cards"] != 3 || l.Attrs["rows"] != 7 || len(l.Attrs) != 2 {
		t.Errorf("attrs = %v", l.Attrs)
	}
	if !strings.HasPrefix(filepath.Base(files(t, dir)[0]), strings.Split(l.Proc, "-")[0]) {
		t.Errorf("proc %q is not in the file name", l.Proc)
	}
}

func TestFileModes(t *testing.T) {
	dir := on(t)
	_, s := Start(context.Background(), Command)
	s.End()
	di, err := os.Stat(dir)
	if err != nil || di.Mode().Perm() != 0o700 {
		t.Errorf("dir %v %v", di, err)
	}
	fi, err := os.Stat(files(t, dir)[0])
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file %v %v", fi, err)
	}
}

func TestCountPageOnParent(t *testing.T) {
	dir := on(t)
	_, s := Start(context.Background(), LogCards)
	for i := 0; i < 1000; i++ {
		s.CountPage(time.Microsecond)
	}
	s.CountBelowPage(time.Microsecond)
	s.End()
	ls := lines(t, dir)
	if len(ls) != 1 || ls[0].Attrs["pages"] != 1000 || ls[0].Attrs["page_ns"] != 1000*1000 || ls[0].Attrs["below_pages"] != 1 {
		t.Errorf("lines = %+v", ls)
	}
}

func TestConcurrentWritesRace(t *testing.T) {
	dir := on(t)
	ctx, root := Start(context.Background(), Command)
	var wg sync.WaitGroup
	for g := 0; g < 64; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				_, s := Start(ctx, StoreAboveList)
				s.Add(Rows, 1)
				s.CountPage(1)
				s.End()
				Flush()
			}
		}()
	}
	wg.Wait()
	root.End()
	if n := len(lines(t, dir)); n != 64*20+1 {
		t.Errorf("%d lines, want %d", n, 64*20+1)
	}
}

func TestFullDiskTurnsOff(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	dir := on(t)
	Reset()
	old := openFile
	openFile = func(string) (*os.File, error) { return os.OpenFile("/dev/full", os.O_WRONLY, 0) }
	t.Cleanup(func() { openFile = old })
	_, s := Start(context.Background(), Command)
	if s == nil {
		t.Fatal("recording did not start")
	}
	s.End()
	Flush() // the write fails here
	if _, s := Start(context.Background(), Command); s != nil || On() {
		t.Error("recording stayed on after a failed write")
	}
	Flush()
	_ = dir
}

func TestUnwritableDir(t *testing.T) {
	root := t.TempDir()
	ro := filepath.Join(root, "ro")
	if err := os.Mkdir(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(ro, "sub"), ro, file, filepath.Join(file, "sub")} {
		t.Setenv("BERIMBAU_TRACE", dir)
		Reset()
		_, s := Start(context.Background(), Command)
		s.End()
		Flush()
		if os.Geteuid() != 0 && s != nil {
			t.Errorf("%s: recorded", dir)
		}
	}
	Reset()
	if m, _ := filepath.Glob(filepath.Join(ro, "*")); len(m) != 0 && os.Geteuid() != 0 {
		t.Errorf("wrote into the read-only dir: %v", m)
	}
}

// TestHelper is the child of TestTwoProcessesOwnFiles.
func TestHelper(t *testing.T) {
	dir := os.Getenv("SPANTRACE_TEST_DIR")
	if dir == "" {
		t.Skip("a helper of another test")
	}
	t.Setenv("BERIMBAU_TRACE", dir)
	Reset()
	for i := 0; i < 10; i++ {
		_, s := Start(context.Background(), Command)
		s.End()
	}
	Flush()
}

func TestTwoProcessesOwnFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	var cmds []*exec.Cmd
	for i := 0; i < 2; i++ {
		c := exec.Command(os.Args[0], "-test.run=^TestHelper$")
		c.Env = append(os.Environ(), "SPANTRACE_TEST_DIR="+dir)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	fs := files(t, dir)
	if len(fs) != 2 || fs[0] == fs[1] {
		t.Fatalf("files = %v, want two", fs)
	}
	for _, f := range fs {
		b, _ := os.ReadFile(f)
		if n := strings.Count(string(b), "\n"); n != 10 {
			t.Errorf("%s: %d lines, want 10", f, n)
		}
	}
}

func old(t *testing.T, path string, age time.Duration, size int) {
	t.Helper()
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func TestPrunesOldFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	os.MkdirAll(dir, 0o700)
	oldTrace, young, other := filepath.Join(dir, "1-2.jsonl"), filepath.Join(dir, "3-4.jsonl"), filepath.Join(dir, "notes.jsonl")
	old(t, oldTrace, 48*time.Hour, 10)
	old(t, young, time.Hour, 10)
	old(t, other, 48*time.Hour, 10)
	t.Setenv("BERIMBAU_TRACE", dir)
	Reset()
	On()
	Reset()
	if _, err := os.Stat(oldTrace); err == nil {
		t.Error("the two-day-old trace file is still there")
	}
	for _, p := range []string{young, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestPruneCapsSize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	os.MkdirAll(dir, 0o700)
	a, b := filepath.Join(dir, "1-1.jsonl"), filepath.Join(dir, "2-2.jsonl")
	old(t, a, 3*time.Hour, 10<<20)
	old(t, b, 2*time.Hour, 10<<20)
	t.Setenv("BERIMBAU_TRACE", dir)
	Reset()
	On()
	Reset()
	if _, err := os.Stat(a); err == nil {
		t.Error("the oldest file is still there")
	}
	if _, err := os.Stat(b); err != nil {
		t.Error("the newer file was removed")
	}
}

func TestPruneOnlyWhenOn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	os.MkdirAll(dir, 0o700)
	f := filepath.Join(dir, "1-2.jsonl")
	old(t, f, 48*time.Hour, 10)
	t.Setenv("BERIMBAU_TRACE", "")
	Reset()
	On()
	if _, err := os.Stat(f); err != nil {
		t.Error("an off process removed a file")
	}
}

func capAt(t *testing.T, n int) {
	t.Helper()
	was := spanCap
	spanCap = n
	t.Cleanup(func() { spanCap = was })
}

// readAll decodes every line of every file of dir, by file, in name order.
func readAll(t *testing.T, dir string) [][]line {
	t.Helper()
	Flush()
	var out [][]line
	for _, f := range files(t, dir) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var ls []line
		for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			var x line
			if err := json.Unmarshal([]byte(l), &x); err != nil {
				t.Fatalf("%s: line %q: %v", f, l, err)
			}
			ls = append(ls, x)
		}
		out = append(out, ls)
	}
	return out
}

func TestRollsAtCap(t *testing.T) {
	dir := on(t)
	capAt(t, 3)
	for i := 0; i < 10; i++ {
		_, s := Start(context.Background(), Command)
		s.End()
	}
	got := readAll(t, dir)
	if len(got) != 4 {
		t.Fatalf("%d files, want 4", len(got))
	}
	seen := map[uint64]int{}
	proc := ""
	for _, f := range got {
		if len(f) > 3 {
			t.Errorf("a file has %d lines, cap is 3", len(f))
		}
		for _, l := range f {
			seen[l.ID]++
			if proc == "" {
				proc = l.Proc
			}
			if l.Proc != proc {
				t.Errorf("proc %q, want %q in every file", l.Proc, proc)
			}
		}
	}
	for id := uint64(1); id <= 10; id++ {
		if seen[id] != 1 {
			t.Errorf("span %d is in %d files, want 1", id, seen[id])
		}
	}
	for _, f := range files(t, dir) {
		if !traceName.MatchString(filepath.Base(f)) {
			t.Errorf("%s does not match the trace name", f)
		}
	}
}

func TestRollKeepsDirCap(t *testing.T) {
	dir := on(t)
	capAt(t, 1)
	was := maxDirSize
	maxDirSize = 3000
	t.Cleanup(func() { maxDirSize = was })
	On() // creates dir
	keep := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(keep, make([]byte, 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		_, s := Start(context.Background(), Command)
		s.End()
		time.Sleep(time.Millisecond) // file names are the clock's nanoseconds
	}
	Flush()
	var total int64
	for _, f := range files(t, dir) {
		fi, _ := os.Stat(f)
		total += fi.Size()
	}
	if total > 3000+300 { // the file in use may be past the cap by a line
		t.Errorf("trace files hold %d bytes, cap 3000", total)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("a file without the trace name was removed")
	}
}

func TestWholeLinesOnFlushBoundary(t *testing.T) {
	dir := on(t)
	capAt(t, 1<<20)
	// Lines that do not divide the buffer: whenever the file is read, it ends in a newline.
	for i := 0; i < 2000; i++ {
		_, s := Start(context.Background(), Command)
		s.End()
		if i%250 == 0 {
			b, _ := os.ReadFile(files(t, dir)[0])
			if len(b) > 0 && b[len(b)-1] != '\n' {
				t.Fatalf("after %d spans the file ends mid-line", i)
			}
		}
	}
	if n := len(readAll(t, dir)[0]); n != 2000 {
		t.Errorf("%d lines, want 2000", n)
	}
}

func TestDetachStartsRoot(t *testing.T) {
	dir := on(t)
	ctx, parent := Start(context.Background(), Command)
	_, child := Start(Detach(ctx), Tick)
	child.End()
	parent.End()
	for _, l := range lines(t, dir) {
		if l.Name == "tick" && l.Parent != 0 {
			t.Errorf("tick from Detach has parent %d, want 0", l.Parent)
		}
	}
	t.Setenv("BERIMBAU_TRACE", "")
	Reset()
	c := context.WithValue(context.Background(), ctxKey{}, 1)
	if Detach(c) != c {
		t.Error("Detach with recording off changed the context")
	}
}

func TestExitAttr(t *testing.T) {
	dir := on(t)
	_, s := Start(context.Background(), Git)
	s.Add(Exit, 3)
	s.End()
	if got := lines(t, dir)[0].Attrs["exit"]; got != 3 {
		t.Errorf("exit = %d, want 3", got)
	}
	if ExitCode(nil) != 0 || ExitCode(os.ErrNotExist) != -1 {
		t.Error("ExitCode of nil or a non-exit error")
	}
}
