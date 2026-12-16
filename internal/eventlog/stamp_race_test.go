package eventlog_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/eventlog"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

// TestStampNeverHidesAFinishedWrite writes pages at every kind of pause, among them
// just past the time after which a stamp is trusted, through one Store value, while a
// reader with a memo on another reads without rest. A read must show every page whose
// Create had returned before it began. It runs for STAMP_RACE (a duration), or 5 s.
func TestStampNeverHidesAFinishedWrite(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("STAMP_RACE"))
	if err != nil {
		d = 5 * time.Second
	}
	ctx := context.Background()
	root := t.TempDir()
	writer := &filestore.Store{Root: root, Author: "w"}
	reader := &eventlog.Log{Pages: store.Cached(&filestore.Store{Root: root, Author: "r"}, t.TempDir()), Memo: &eventlog.Memo{}}
	var finished atomic.Int64
	stop := make(chan struct{})
	writes := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			var pause time.Duration
			switch r := rand.IntN(10); {
			case r < 4:
				pause = time.Duration(rand.IntN(5000)) * time.Microsecond
			case r < 7:
				pause = 2*time.Second + time.Duration(rand.IntN(200))*time.Millisecond
			default:
				pause = 50*time.Millisecond + time.Duration(rand.IntN(250))*time.Millisecond
			}
			select {
			case <-stop:
				writes <- nil
				return
			case <-time.After(pause):
			}
			path := fmt.Sprintf("cards/01m9a7vtjbhrwnxgfzdqx0we%02d/events/01m9a8q9dq4km23a4ynw%06d.md", i%7, i)
			if err := writer.Create(ctx, store.NewPage{Path: path, Body: "# not an event\n"}); err != nil {
				writes <- err
				return
			}
			finished.Add(1)
		}
	}()
	reads := 0
	for end := time.Now().Add(d); time.Now().Before(end); reads++ {
		want := finished.Load()
		hs, err := reader.LoadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := int64(0)
		for _, h := range hs {
			got += int64(len(h.Records) + len(h.Skipped))
		}
		if got < want {
			t.Fatalf("read %d shows %d pages; %d writes had finished before it began", reads, got, want)
		}
		time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
	}
	close(stop)
	if err := <-writes; err != nil {
		t.Fatal(err)
	}
	t.Logf("%d reads over %s, %d writes, none hidden", reads, d, finished.Load())
}
