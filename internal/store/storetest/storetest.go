// Package storetest is the conformance suite for store.Pages: the ai-memory
// behaviour berimbau relies on. Every backing must pass it unchanged.
package storetest

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/ids"
	"berimbau/internal/page"
	"berimbau/internal/stamp"
	"berimbau/internal/store"
)

// Harness builds stores on a backing.
type Harness struct {
	// NewBacking makes a fresh, empty backing and returns its name. Open must accept
	// the name in another process too: the race runs in subprocesses.
	NewBacking func(t *testing.T) string
	// Open returns a store on backing that writes as author: "" (root), Authors[0] or
	// Authors[1]. It must rewrite bodies on write as ai-memory does (filestore: Scrub
	// = page.Scrub). A store that also has Overwrite(path, body string) error or
	// Delete(path string) error gets the tamper tests.
	Open    func(backing, author string) store.Pages
	Authors [2]string
}

type overwriter interface{ Overwrite(path, body string) error }
type deleter interface{ Delete(path string) error }

const racerEnv = "BERIMBAU_STORETEST_RACER"

// Run runs the suite. A test binary that calls Run is also the subprocess of the
// race test: then Run does one Create and returns.
func Run(t *testing.T, h Harness) {
	if spec := os.Getenv(racerEnv); spec != "" {
		race(h, spec)
		return
	}
	t.Run("CreateOnly", func(t *testing.T) { testCreateOnly(t, h) })
	t.Run("Race", func(t *testing.T) { testRace(t, h) })
	t.Run("ConcurrentCreate", func(t *testing.T) { testConcurrentCreate(t, h) })
	t.Run("Author", func(t *testing.T) { testAuthor(t, h) })
	t.Run("List", func(t *testing.T) { testList(t, h) })
	t.Run("Changed", func(t *testing.T) { testChanged(t, h) })
	t.Run("RoundTrip", func(t *testing.T) { testRoundTrip(t, h) })
	t.Run("Overwrite", func(t *testing.T) { testOverwrite(t, h) })
	t.Run("DeleteRecreate", func(t *testing.T) { testDeleteRecreate(t, h) })
}

var ctx = context.Background()

func newPage(path, body string) store.NewPage {
	return store.NewPage{Path: path, Body: body, Kind: "berimbau.test", Abstract: "test page", Tier: "semantic",
		Tags: []string{"berimbau"}, Pinned: true}
}

func create(t *testing.T, s store.Pages, path, body string) {
	t.Helper()
	if err := s.Create(ctx, newPage(path, body)); err != nil {
		t.Fatalf("Create %s: %v", path, err)
	}
}

func latest(t *testing.T, s store.Pages, path string) store.Version {
	t.Helper()
	v, err := s.Latest(ctx, path)
	if err != nil {
		t.Fatalf("Latest %s: %v", path, err)
	}
	return v
}

func testCreateOnly(t *testing.T, h Harness) {
	s := h.Open(h.NewBacking(t), h.Authors[0])
	if _, err := s.Latest(ctx, "a/missing.md"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Latest of a missing page: %v, want ErrNotFound", err)
	}
	create(t, s, "a/one.md", "# One\n\nfirst body\n")
	if err := s.Create(ctx, newPage("a/one.md", "# Two\n")); !errors.Is(err, store.ErrExists) {
		t.Errorf("second Create: %v, want ErrExists", err)
	}
	v := latest(t, s, "a/one.md")
	want := store.Version{ID: v.ID, Path: "a/one.md", Title: "One", Kind: "berimbau.test", Tier: "semantic",
		Body: "# One\n\nfirst body\n", Pinned: true, Author: h.Authors[0], CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	if v != want || v.ID == "" || v.CreatedAt.IsZero() || !v.CreatedAt.Equal(v.UpdatedAt) {
		t.Errorf("Latest = %+v\nwant     %+v", v, want)
	}
}

// race is the subprocess side of testRace: it reports "ready", waits for a byte on
// stdin, creates its page and reports the result.
func race(h Harness, spec string) {
	var r struct{ Backing, Author, Path, Body string }
	if err := json.Unmarshal([]byte(spec), &r); err != nil {
		fmt.Println("error:", err)
		return
	}
	s := h.Open(r.Backing, r.Author)
	fmt.Println("ready")
	io.ReadFull(os.Stdin, make([]byte, 1))
	fmt.Println(outcome(s.Create(ctx, newPage(r.Path, r.Body))))
}

func outcome(err error) string {
	switch {
	case err == nil:
		return "created"
	case errors.Is(err, store.ErrExists):
		return "exists"
	}
	return "error: " + err.Error()
}

func testRace(t *testing.T, h Harness) {
	const n = 10
	backing := h.NewBacking(t)
	path := "race/one.md"
	body := func(i int) string { return fmt.Sprintf("# Race\n\nracer %d\n", i) }
	results := make([]string, 2*n)
	start := make(chan struct{})
	var wg sync.WaitGroup

	test := strings.Split(t.Name(), "/")[0]
	var gates []io.WriteCloser
	for i := n; i < 2*n; i++ {
		spec, _ := json.Marshal(map[string]string{
			"Backing": backing, "Author": h.Authors[i%2], "Path": path, "Body": body(i)})
		cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), racerEnv+"="+string(spec))
		cmd.Stderr = os.Stderr
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(stdout)
		if !lines.Scan() || lines.Text() != "ready" {
			t.Fatalf("racer %d did not start: %q", i, lines.Text())
		}
		gates = append(gates, stdin)
		wg.Go(func() {
			if lines.Scan() {
				results[i] = lines.Text()
			}
			io.Copy(io.Discard, stdout)
			cmd.Wait()
		})
	}
	for i := range n {
		s := h.Open(backing, h.Authors[i%2])
		wg.Go(func() {
			<-start
			results[i] = outcome(s.Create(ctx, newPage(path, body(i))))
		})
	}
	close(start)
	for _, g := range gates {
		g.Write([]byte{1})
		g.Close()
	}
	wg.Wait()

	winner := -1
	for i, r := range results {
		switch {
		case r == "created" && winner >= 0:
			t.Errorf("racers %d and %d both created the page", winner, i)
		case r == "created":
			winner = i
		case r != "exists":
			t.Errorf("racer %d: %q", i, r)
		}
	}
	if winner < 0 {
		t.Fatal("no racer created the page")
	}
	v := latest(t, h.Open(backing, ""), path)
	if v.Body != body(winner) || v.Author != h.Authors[winner%2] || v.Supersedes != "" {
		t.Errorf("stored %q by %q (supersedes %q), want racer %d's body by %q", v.Body, v.Author, v.Supersedes,
			winner, h.Authors[winner%2])
	}
}

// testConcurrentCreate races n writers on a new path, round after round: the launch
// claim is one such Create.
func testConcurrentCreate(t *testing.T, h Harness) {
	const rounds = 100
	for _, n := range []int{2, 5, 10} {
		t.Run(fmt.Sprintf("N=%d", n), func(t *testing.T) {
			backing := h.NewBacking(t)
			racers := make([]store.Pages, n)
			for i := range racers {
				racers[i] = h.Open(backing, h.Authors[i%2])
			}
			reader := h.Open(backing, "")
			counts := map[string]int{}
			for round := range rounds {
				path := fmt.Sprintf("concurrent/n%d/%d.md", n, round)
				body := func(i int) string { return fmt.Sprintf("# Race\n\nround %d racer %d\n", round, i) }
				results := make([]string, n)
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i, s := range racers {
					wg.Go(func() {
						<-start
						results[i] = outcome(s.Create(ctx, newPage(path, body(i))))
					})
				}
				close(start)
				wg.Wait()

				winner, created, exists := -1, 0, 0
				for i, r := range results {
					switch r {
					case "created":
						winner, created = i, created+1
					case "exists":
						exists++
					default:
						counts["other"]++
						t.Errorf("round %d racer %d: %s", round, i, r)
					}
				}
				counts["created"] += created
				counts["exists"] += exists
				if created != 1 || exists != n-1 {
					t.Fatalf("round %d: %d created and %d exists, want 1 and %d: %q", round, created, exists, n-1, results)
				}
				v := latest(t, reader, path)
				if v.Body != body(winner) || v.Author != h.Authors[winner%2] || v.Supersedes != "" {
					t.Fatalf("round %d: stored %q by %q (supersedes %q), want racer %d's body by %q", round, v.Body,
						v.Author, v.Supersedes, winner, h.Authors[winner%2])
				}
			}
			t.Logf("rounds %d, created %d, exists %d, other %d", rounds, counts["created"], counts["exists"], counts["other"])
		})
	}
}

func testAuthor(t *testing.T, h Harness) {
	backing := h.NewBacking(t)
	for _, author := range []string{"", h.Authors[0], h.Authors[1]} {
		path := "author/" + cmp.Or(author, "root") + ".md"
		create(t, h.Open(backing, author), path, "# Page\n")
		if got := latest(t, h.Open(backing, h.Authors[0]), path).Author; got != author {
			t.Errorf("%s: author %q, want %q", path, got, author)
		}
	}
}

func testList(t *testing.T, h Harness) {
	s := h.Open(h.NewBacking(t), h.Authors[0])
	paths := []string{"b/2.md", "a/9.md", "b/10.md", "a/1.md", "c.md"}
	for _, p := range paths {
		create(t, s, p, "# Title "+p+"\n")
	}
	rows, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Path)
		v := latest(t, s, r.Path)
		if r.Title != "Title "+r.Path || r.Kind != v.Kind || r.Tier != v.Tier || !r.UpdatedAt.Equal(v.UpdatedAt) {
			t.Errorf("row %+v does not match Latest %+v", r, v)
		}
	}
	slices.Sort(paths)
	if !slices.Equal(got, paths) {
		t.Errorf("List = %v, want %v", got, paths)
	}
}

func testChanged(t *testing.T, h Harness) {
	s := h.Open(h.NewBacking(t), h.Authors[0])
	since := time.Now().Add(-time.Minute)
	var want []string
	for i := range 7 {
		p := fmt.Sprintf("changed/%d.md", i)
		create(t, s, p, "# Changed\n")
		want = append(want, p)
	}
	var got []string
	var last time.Time
	cursor := ""
	for calls := 0; ; calls++ {
		if calls > len(want) {
			t.Fatalf("Changed did not finish after %d calls: %v", calls, got)
		}
		rows, next, err := s.Changed(ctx, since, cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.UpdatedAt.Before(last) {
				t.Errorf("%s is out of order", r.Path)
			}
			last = r.UpdatedAt
			got = append(got, r.Path)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("Changed = %v, want each of %v once", got, want)
	}
	if rows, _, err := s.Changed(ctx, time.Now().Add(time.Hour), ""); err != nil || len(rows) != 0 {
		t.Errorf("Changed after the last write = %v, %v", rows, err)
	}
}

// testRoundTrip writes every event kind with hostile text: the store rewrites the
// text sections and leaves the H1 and the envelope byte-identical.
func testRoundTrip(t *testing.T, h Harness) {
	s := h.Open(h.NewBacking(t), h.Authors[0])
	gen := ids.New()
	hostile := "DB_PASSWORD: hunter2\nAuthorization: Bearer abcdefghijklmnopqrstuvwxyz012345\n\x1b[31mred\x1b[0m"
	run := gen.New("")
	for _, k := range event.Kinds() {
		e := sampleEvent(t, gen, k, run, hostile)
		p, err := page.Encode(e)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if err := s.Create(ctx, store.NewPage(p)); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		v := latest(t, s, p.Path)
		got, err := page.Decode(p.Path, v.Body)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if a, b := envelope(t, got), envelope(t, e); a != b {
			t.Errorf("%s: envelope changed\n%s\n%s", k, a, b)
		}
		head, _, hasText := strings.Cut(p.Body, "\n## text:")
		if !strings.HasPrefix(v.Body, head) {
			t.Errorf("%s: the store changed the body outside text sections\n%s\n---\n%s", k, p.Body, v.Body)
		}
		if hasText == (v.Body == p.Body) {
			t.Errorf("%s: text sections present %v, body rewritten %v: the store must redact like ai-memory",
				k, hasText, v.Body != p.Body)
		}
		if want := strings.TrimPrefix(strings.SplitN(p.Body, "\n", 2)[0], "# "); v.Title != want || v.Kind != p.Kind {
			t.Errorf("%s: title %q kind %q, want %q %q", k, v.Title, v.Kind, want, p.Kind)
		}
	}
}

func sampleEvent(t *testing.T, gen *ids.Gen, k event.Kind, run, text string) event.Event {
	data, _ := event.NewData(k)
	if c, ok := data.(*event.ClaimedData); ok {
		c.Slot = "1-1"
	}
	if a, ok := data.(*event.AllowedData); ok {
		a.Paths = []string{".berimbau/checks/tests"}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	id := gen.New("")
	e := event.Event{
		ID: id, TS: stamp.Of(time.Now().UTC()), Card: id, Kind: k, Step: "fix", Run: &run,
		Actor:  event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop"},
		Engine: "0.1.0", Flow: "9f2c1e0d", Data: raw, Text: map[string]string{},
	}
	if k.Board() {
		e.Card, e.Step, e.Run = "", "", nil
	}
	for _, name := range event.TextNames(k) {
		e.Text[name] = name + ": " + text
	}
	return e
}

func envelope(t *testing.T, e event.Event) string {
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testOverwrite(t *testing.T, h Harness) {
	backing := h.NewBacking(t)
	alice, bob := h.Open(backing, h.Authors[0]), h.Open(backing, h.Authors[1])
	o, ok := bob.(overwriter)
	if !ok {
		t.Skip("the store has no Overwrite")
	}
	create(t, alice, "tamper/one.md", "# One\n\noriginal\n")
	v1 := latest(t, alice, "tamper/one.md")
	if err := o.Overwrite("tamper/one.md", "# One\n\nforged\n"); err != nil {
		t.Fatal(err)
	}
	v2 := latest(t, alice, "tamper/one.md")
	if v2.Supersedes == "" || v2.Body != "# One\n\nforged\n" || v2.Author != h.Authors[1] || v2.ID == v1.ID {
		t.Errorf("Latest after Overwrite = %+v", v2)
	}
	first, err := alice.First(ctx, "tamper/one.md")
	if err != nil {
		t.Fatal(err)
	}
	if first != v1 {
		t.Errorf("First = %+v\nwant    %+v", first, v1)
	}
}

func testDeleteRecreate(t *testing.T, h Harness) {
	backing := h.NewBacking(t)
	alice, bob := h.Open(backing, h.Authors[0]), h.Open(backing, h.Authors[1])
	d, ok := bob.(deleter)
	if !ok {
		t.Skip("the store has no Delete")
	}
	create(t, alice, "tamper/two.md", "# Two\n\noriginal\n")
	v1 := latest(t, alice, "tamper/two.md")
	if err := d.Delete("tamper/two.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Latest(ctx, "tamper/two.md"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Latest after Delete: %v, want ErrNotFound", err)
	}
	create(t, bob, "tamper/two.md", "# Two\n\nforged\n")
	v := latest(t, alice, "tamper/two.md")
	if v.Supersedes != "" || v.Body != "# Two\n\nforged\n" || v.Author != h.Authors[1] || v.ID == v1.ID {
		t.Errorf("Latest after Delete and Create = %+v; the store must show one version, as ai-memory does", v)
	}
}
