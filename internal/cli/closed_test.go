package cli_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/store"
)

// opens counts the page files read: Latest and First.
type opens struct {
	store.Pages
	n *atomic.Int64
}

func (o opens) Latest(ctx context.Context, path string) (store.Version, error) {
	o.n.Add(1)
	return o.Pages.Latest(ctx, path)
}

func (o opens) First(ctx context.Context, path string) (store.Version, error) {
	o.n.Add(1)
	return o.Pages.First(ctx, path)
}

// ageStore sets every file and directory of root's store back, past the check's wait.
func ageStore(t *testing.T, root string) {
	t.Helper()
	old := time.Now().Add(-3 * time.Hour)
	err := filepath.WalkDir(filepath.Join(root, ".berimbau", "store"), func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func closedFile(t *testing.T, root string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(root, ".berimbau", "runs", "cache", "*", "closed.json"))
	if len(files) != 1 {
		t.Fatalf("closed.json files: %v", files)
	}
	return files[0]
}

// closedBoard is a board of n cancelled cards and one open one, aged.
func closedBoard(t *testing.T, n int) *repo {
	r := activeBoard(t)
	for range n {
		r.ok("cancel", newID(t, r, "old work"))
	}
	newID(t, r, "open")
	ageStore(t, r.root)
	return r
}

// statusOpens is the page files `status` opens, as a new process, once the file is warm,
// and the ones it opened the first time.
func statusOpens(t *testing.T, n int) (cold, warm int64) {
	var c atomic.Int64
	restore := cli.CountAsked(func(p store.Pages) store.Pages { return opens{p, &c} })
	defer restore()
	r := closedBoard(t, n)
	t.Chdir(r.root)
	cli.ForgetKept()
	c.Store(0)
	r.ok("status")
	cold = c.Load()
	closedFile(t, r.root)
	cli.ForgetKept()
	c.Store(0)
	r.ok("status")
	return cold, c.Load()
}

// TestStatusOpensSamePagesAt20And100: with the file warm, status opens as many pages
// with a hundred closed cards as with twenty.
func TestStatusOpensSamePagesAt20And100(t *testing.T) {
	cold20, warm20 := statusOpens(t, 20)
	cold100, warm100 := statusOpens(t, 100)
	if warm20 != warm100 {
		t.Errorf("a warm status opened %d page files at 20 closed cards and %d at 100", warm20, warm100)
	}
	if cold100 <= cold20 || warm100 >= cold100/10 {
		t.Errorf("cold opens %d and %d, warm %d and %d: the file did not save the reads", cold20, cold100, warm20, warm100)
	}
}

// TestGoldenBoardsSameBytesWithAndWithoutFile: status, inbox and tick print the same
// bytes cold, warm and with the file deleted.
func TestGoldenBoardsSameBytesWithAndWithoutFile(t *testing.T) {
	r := closedBoard(t, 5)
	t.Chdir(r.root)
	stopped := newID(t, r, "stopped")
	r.ok("stop", stopped)
	ageStore(t, r.root)
	for _, cmd := range [][]string{{"status"}, {"status", "--json"}, {"inbox"}, {"inbox", "--json"}, {"tick"}} {
		cli.ForgetKept()
		_ = os.Remove(closedFile2(r.root))
		cold := r.ok(cmd...)
		file := closedFile(t, r.root)
		cli.ForgetKept()
		warm := r.ok(cmd...)
		cli.ForgetKept()
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		gone := r.ok(cmd...)
		if cold != warm || cold != gone {
			t.Errorf("%v:\ncold:\n%s\nwarm:\n%s\ndeleted:\n%s", cmd, cold, warm, gone)
		}
		if _, err := os.Stat(file); err != nil {
			t.Errorf("%v: the deleted file was not written again: %v", cmd, err)
		}
	}
}

func closedFile2(root string) string {
	files, _ := filepath.Glob(filepath.Join(root, ".berimbau", "runs", "cache", "*", "closed.json"))
	if len(files) == 0 {
		return filepath.Join(root, "none")
	}
	return files[0]
}
