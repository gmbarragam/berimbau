// Package backup is the file `berimbau backup` writes and `berimbau restore` reads: a
// gzipped tar with manifest.json first and then each event page as the text it is, so any
// tool that opens an archive shows the events. It does not depend on the store's kind.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"berimbau/internal/store"
)

// format is the version of the file's shape. A reader refuses any other.
const format = 1

const manifestName = "manifest.json"

// File is one backup.
type File struct {
	Identity string   // who the board belongs to: the writer of every person's event in it
	Running  []string // cards with a run that had not ended: its result is not in the backup
	Pages    []store.NewPage
}

type manifest struct {
	Format   int      `json:"berimbau_backup"`
	Identity string   `json:"identity"`
	Running  []string `json:"running"`
	Pages    []entry  `json:"pages"`
}

// entry is what a page has besides its body, and the body's digest.
type entry struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Tier   string `json:"tier"`
	Pinned bool   `json:"pinned,omitempty"`
	SHA256 string `json:"sha256"`
}

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Write writes f to w.
func Write(w io.Writer, f File) error {
	m := manifest{Format: format, Identity: f.Identity, Running: f.Running}
	for _, p := range f.Pages {
		m.Pages = append(m.Pages, entry{Path: p.Path, Kind: p.Kind, Tier: p.Tier, Pinned: p.Pinned, SHA256: digest([]byte(p.Body))})
	}
	head, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	add := func(name string, body []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	if err := add(manifestName, head); err != nil {
		return err
	}
	for _, p := range f.Pages {
		if err := add(p.Path, []byte(p.Body)); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), zw.Close())
}

// Read reads a whole backup. It returns one only when every page the manifest names is
// there, in order, with its digest, and nothing else is.
func Read(r io.Reader) (File, error) {
	f, err := read(r)
	if err != nil {
		return File{}, fmt.Errorf("not a whole berimbau backup: %w", err)
	}
	return f, nil
}

func read(r io.Reader) (File, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return File{}, err
	}
	tr := tar.NewReader(zr)
	next := func(want string) ([]byte, error) {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("it ends before %s", want)
		}
		if err != nil {
			return nil, err
		}
		if h.Name != want {
			return nil, fmt.Errorf("it has %s where %s should be", h.Name, want)
		}
		return io.ReadAll(tr)
	}
	head, err := next(manifestName)
	if err != nil {
		return File{}, err
	}
	var m manifest
	if err := json.Unmarshal(head, &m); err != nil {
		return File{}, fmt.Errorf("%s: %w", manifestName, err)
	}
	if m.Format != format {
		return File{}, fmt.Errorf("its format is %d and this berimbau reads %d", m.Format, format)
	}
	f := File{Identity: m.Identity, Running: m.Running}
	for _, e := range m.Pages {
		body, err := next(e.Path)
		if err != nil {
			return File{}, err
		}
		if digest(body) != e.SHA256 {
			return File{}, fmt.Errorf("%s is not the page that was backed up", e.Path)
		}
		f.Pages = append(f.Pages, store.NewPage{Path: e.Path, Body: string(body), Kind: e.Kind, Tier: e.Tier, Pinned: e.Pinned})
	}
	if h, err := tr.Next(); err == nil {
		return File{}, fmt.Errorf("%s is not in its manifest", h.Name)
	} else if !errors.Is(err, io.EOF) {
		return File{}, err
	}
	// The gzip checksum is after the tar's end: read up to it.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return File{}, err
	}
	return f, nil
}
