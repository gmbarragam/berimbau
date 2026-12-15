package aimemory

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"berimbau/internal/store"
)

// TestClientSurvivesParallelCreates: 20 goroutines each create a distinct path on a
// new backing at once, 5 rounds. The first round is the first write to a project the
// server has never seen, which is where a stall showed. It logs the slowest Create.
func TestClientSurvivesParallelCreates(t *testing.T) {
	needServer(t)
	const writers, rounds = 20, 5
	backing := srv.newBacking(t)
	stores := make([]*Store, writers)
	for i := range stores {
		stores[i] = open(backing, []string{"alice", "bob"}[i%2])
	}
	var slowest time.Duration
	var mu sync.Mutex
	for round := range rounds {
		start := make(chan struct{})
		errs := make([]error, writers)
		var wg sync.WaitGroup
		for i, s := range stores {
			wg.Go(func() {
				<-start
				t0 := time.Now()
				errs[i] = s.Create(ctx, store.NewPage{Path: fmt.Sprintf("parallel/r%d/w%d.md", round, i),
					Body: "# Page\n", Kind: "berimbau.test", Tier: "semantic"})
				mu.Lock()
				slowest = max(slowest, time.Since(t0))
				mu.Unlock()
			})
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Errorf("round %d writer %d: %v", round, i, err)
			}
		}
	}
	rows, err := stores[0].List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != writers*rounds {
		t.Errorf("List has %d pages, want %d%s", len(rows), writers*rounds, srv.logTail())
	}
	paths := make([]string, len(rows))
	for i, r := range rows {
		paths[i] = r.Path
	}
	if !slices.IsSorted(paths) {
		t.Errorf("List is not sorted by path")
	}
	t.Logf("slowest Create %s", slowest)
}

// TestServerStartIsReady: right after newBacking, alice and bob each create once on
// the first try, with no retry: the start does not return before the server writes.
func TestServerDataIsOffTheDisk(t *testing.T) {
	needServer(t)
	srv.newBacking(t)
	if _, err := os.Stat("/dev/shm"); err != nil {
		t.Skip("no /dev/shm on this box")
	}
	if !strings.HasPrefix(srv.dir, "/dev/shm/") {
		t.Errorf("the throwaway server keeps its data in %s: a disk under load stalls its syncs for minutes", srv.dir)
	}
}

func TestServerStartIsReady(t *testing.T) {
	needServer(t)
	backing := srv.newBacking(t)
	for _, author := range []string{"alice", "bob"} {
		start := time.Now()
		err := open(backing, author).Create(ctx, store.NewPage{Path: author + ".md", Body: "# Page\n", Kind: "berimbau.test", Tier: "semantic"})
		if err != nil {
			t.Errorf("%s: first Create: %v%s", author, err, srv.logTail())
		}
		t.Logf("%s: first Create took %s", author, time.Since(start))
	}
}

// TestCreateOnTakenPathIsExists: the second create on a path is ErrExists.
func TestCreateOnTakenPathIsExists(t *testing.T) {
	needServer(t)
	s := open(srv.newBacking(t), "alice")
	p := store.NewPage{Path: "a.md", Body: "# A\n", Kind: "berimbau.test", Tier: "semantic"}
	if err := s.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, p); !errors.Is(err, store.ErrExists) {
		t.Errorf("second Create: %v, want ErrExists", err)
	}
}
