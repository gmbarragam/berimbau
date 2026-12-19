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
	if n := testing.AllocsPerRun(100, func() { _, s := Start(ctx, LogList); s.End() }); n != 0 {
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

func TestSpanCap(t *testing.T) {
	dir := on(t)
	was := spanCap
	spanCap = 50
	t.Cleanup(func() { spanCap = was })
	for i := 0; i < 80; i++ {
		_, s := Start(context.Background(), Command)
		s.End()
	}
	if n := len(lines(t, dir)); n != 50 {
		t.Errorf("%d lines, want 50", n)
	}
}
