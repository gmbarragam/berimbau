// Package filestoretest is the test support of package filestore: what berimbau never
// does to a page, so tests can tamper with a file store.
package filestoretest

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

// Store is a filestore.Store with Overwrite and Delete.
type Store struct{ *filestore.Store }

// storetest.Run finds Overwrite and Delete by type assertion and skips the tamper
// tests without them, so a signature drift must not compile.
var _ interface {
	store.Pages
	Overwrite(path, body string) error
	Delete(path string) error
} = (*Store)(nil)

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) scrub(v string) string {
	if s.Scrub != nil {
		return s.Scrub(v)
	}
	return v
}

// Overwrite appends a version, as memory_write_page without create_only does.
func (s *Store) Overwrite(path, body string) error {
	dir, err := s.PageDir(path)
	if err != nil {
		return err
	}
	for {
		n, err := filestore.LastVersion(dir)
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w: %s", store.ErrNotFound, path)
		}
		prev, err := filestore.ReadVersion(dir, n)
		if err != nil {
			return err
		}
		v := prev
		v.ID, v.Body, v.Author, v.UpdatedAt, v.Supersedes = rand.Text(), s.scrub(body), s.Author, s.now(), prev.ID
		v.Title = filestore.Title(v.Body)
		if err := s.Link(dir, n+1, v); !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
}

// Delete removes every version, as memory_delete_page does.
func (s *Store) Delete(path string) error {
	dir, err := s.PageDir(path)
	if err != nil {
		return err
	}
	n, err := filestore.LastVersion(dir)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	for i := 1; i <= n; i++ {
		if err := os.Remove(filestore.VersionPath(dir, i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	os.Remove(dir) // fails, harmlessly, when the directory also holds deeper pages
	return nil
}
