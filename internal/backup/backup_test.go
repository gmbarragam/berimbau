package backup_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/backup"
	"berimbau/internal/store"
)

func sample() backup.File {
	return backup.File{Identity: "github:ana", Running: []string{"c1"}, Pages: []store.NewPage{
		{Path: "cards/c1/events/e1.md", Body: "# ação\n", Kind: "fact", Tier: "episodic"},
		{Path: "cards/c1/events/e2.md", Body: "", Kind: "fact", Tier: "semantic", Pinned: true},
	}}
}

func written(t *testing.T, f backup.File) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := backup.Write(&b, f); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestReadReturnsWhatWasWritten(t *testing.T) {
	for _, f := range []backup.File{sample(), {Identity: "github:ana"}} {
		got, err := backup.Read(bytes.NewReader(written(t, f)))
		if err != nil || !reflect.DeepEqual(got, f) {
			t.Errorf("got %+v, %v; want %+v", got, err, f)
		}
	}
}

// TestReadRefusesEveryCut: no prefix of a backup reads as a whole one.
func TestReadRefusesEveryCut(t *testing.T) {
	whole := written(t, sample())
	for n := range whole {
		if _, err := backup.Read(bytes.NewReader(whole[:n])); err == nil {
			t.Fatalf("the first %d of %d bytes were read as a whole backup", n, len(whole))
		}
	}
}

// edited is whole with old replaced inside the archive, under a valid gzip checksum.
func edited(t *testing.T, whole []byte, old, replacement string) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(whole))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != len(replacement) || !bytes.Contains(raw, []byte(old)) {
		t.Fatalf("cannot replace %q by %q", old, replacement)
	}
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(bytes.ReplaceAll(raw, []byte(old), []byte(replacement))); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestReadRefusesAPageTheManifestLacks: an archive with one more file at its end.
func TestReadRefusesAPageTheManifestLacks(t *testing.T) {
	zr, err := gzip.NewReader(bytes.NewReader(written(t, sample())))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	from, to := tar.NewReader(zr), tar.NewWriter(zw)
	for {
		h, err := from.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := to.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(to, from); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(to.WriteHeader(&tar.Header{Name: "extra.md"}), to.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Read(&b); err == nil || !strings.Contains(err.Error(), "extra.md is not in its manifest") {
		t.Errorf("error %v", err)
	}
}

func TestReadRefusesAnEditedFile(t *testing.T) {
	whole := written(t, sample())
	for _, tc := range []struct{ old, replacement, want string }{
		{"# ação", "# acao!!", "is not the page that was backed up"},
		{`"berimbau_backup": 1`, `"berimbau_backup": 2`, "its format is 2 and this berimbau reads 1"},
		{`"path": "cards/c1/events/e1.md"`, `"path": "cards/c1/events/e9.md"`, "where cards/c1/events/e9.md should be"},
	} {
		_, err := backup.Read(bytes.NewReader(edited(t, whole, tc.old, tc.replacement)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q by %q: %v, want %q", tc.old, tc.replacement, err, tc.want)
		}
	}
	if _, err := backup.Read(strings.NewReader("not a backup")); err == nil {
		t.Error("a text file was read as a backup")
	}
}
