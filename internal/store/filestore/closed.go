package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"berimbau/internal/store"
)

var _ store.ClosedChecker = (*Store)(nil)

// Settled is whether a file's mtime has been left alone long enough to be trusted at
// now: older than stampSlack and not ahead of now.
func Settled(mtime, now time.Time) bool { return now.Sub(mtime) > stampSlack }

// ClosedCheck is the size and mtime of the card's events and claims directories, of the
// directory of every page in rows, and of the first version file in each. A directory
// catches a version added or a page that appears or goes; the file catches v000001
// edited in place. It costs two stats a page, against a read and a decode. Not ok when a
// page directory or first version is missing, a stat fails, or any of them is younger
// than stampSlack (a coarse clock may not show a second write). It assumes a local file
// system.
func (s *Store) ClosedCheck(_ context.Context, card string, rows []store.Summary) (string, bool, error) {
	now := time.Now()
	h := sha256.New()
	ok := true
	stat := func(path string, must bool) {
		fi, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && !must:
			h.Write([]byte("-\n"))
			return
		case err != nil:
			ok = false
			return
		}
		ok = ok && Settled(fi.ModTime(), now)
		h.Write([]byte(strconv.FormatInt(fi.ModTime().UnixNano(), 36) + " " + strconv.FormatInt(fi.Size(), 36) + "\n"))
	}
	for _, kind := range []string{"events", "claims"} {
		dir, err := s.PageDir("cards/" + card + "/" + kind)
		if err != nil {
			return "", false, nil
		}
		stat(dir, false)
	}
	for _, r := range rows {
		dir, err := s.PageDir(r.Path)
		if err != nil {
			return "", false, nil
		}
		var b strings.Builder
		b.WriteString(r.Path + " " + strconv.FormatInt(r.UpdatedAt.UnixNano(), 36) + "\n")
		h.Write([]byte(b.String()))
		stat(dir, true)
		stat(filepath.Join(dir, "v000001.json"), true)
		if !ok {
			return "", false, nil
		}
	}
	return hex.EncodeToString(h.Sum(nil)), ok, nil
}
