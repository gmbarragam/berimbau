package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/config"
	"berimbau/internal/page"
)

type lookup struct {
	login string
	err   error
	calls int
}

func (l *lookup) fn() (string, error) {
	l.calls++
	return l.login, l.err
}

func cfgFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEnsureIdentityWritesBack(t *testing.T) {
	old := "machine = \"m\"\n\n[store]\nkind = \"file\"\n"
	p := cfgFile(t, old)
	l := &lookup{login: "ana"}
	if err := config.EnsureIdentity(p, l.fn); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	if !strings.HasPrefix(got, "identity = \"github:ana\"\n") || !strings.HasSuffix(got, old) {
		t.Fatalf("got:\n%s", got)
	}
	c, err := config.Load(p, t.TempDir())
	if err != nil || c.Identity != "github:ana" {
		t.Fatalf("load: %+v, %v", c, err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
}

// Kept: guards that a config with an identity is never rewritten and never asks gh.
func TestEnsureIdentityKeepsExisting(t *testing.T) {
	old := "identity = \"github:bob\"\n"
	p := cfgFile(t, old)
	l := &lookup{login: "ana"}
	if err := config.EnsureIdentity(p, l.fn); err != nil {
		t.Fatal(err)
	}
	if l.calls != 0 || read(t, p) != old {
		t.Fatalf("calls %d, file %q", l.calls, read(t, p))
	}
}

// Kept: guards the new file's directory creation and its 0644 mode, which no mutation operator expresses.
func TestEnsureIdentityMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "new", "config.toml")
	if err := config.EnsureIdentity(p, (&lookup{login: "ana"}).fn); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "identity = \"github:ana\"\n" {
		t.Fatalf("got %q", got)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode())
	}
}

func TestEnsureIdentityLookupFails(t *testing.T) {
	old := "machine = \"m\"\n"
	p := cfgFile(t, old)
	// A valid login next to the error: only the error can stop the write.
	l := &lookup{login: "ana", err: errors.New("no gh")}
	if err := config.EnsureIdentity(p, l.fn); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != old || l.calls != 1 {
		t.Fatalf("file %q, lookup called %d times; want it untouched and one call", read(t, p), l.calls)
	}
	_, err := config.Load(p, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), `add identity = "github:<login>"`) {
		t.Fatalf("load error: %v", err)
	}
}

func TestEnsureIdentityRejectsBadLogin(t *testing.T) {
	for _, login := range []string{"", "a b"} {
		p := cfgFile(t, "machine = \"m\"\n")
		if err := config.EnsureIdentity(p, (&lookup{login: login}).fn); err != nil {
			t.Fatal(err)
		}
		if read(t, p) != "machine = \"m\"\n" {
			t.Errorf("login %q was written", login)
		}
	}
}

func TestLocalIdentity(t *testing.T) {
	for _, c := range []struct{ user, want string }{
		{"ana", "local:ana"},
		{"Ana Silva", "local:ana-silva"},
		{`CORP\Ana`, "local:ana"},
		{strings.Repeat("a", 100), "local:" + strings.Repeat("a", 58)},
		{"", ""},
		{"...", ""},
	} {
		got := config.LocalIdentity(c.user)
		if got != c.want {
			t.Errorf("LocalIdentity(%q) = %q, want %q", c.user, got, c.want)
		}
		if got != "" && page.SafeName(got) != nil {
			t.Errorf("LocalIdentity(%q) = %q: %v", c.user, got, page.SafeName(got))
		}
	}
}

// A config.toml kept with dotfiles is a symlink: renaming over it would cut the link.
func TestWriteIdentityThroughASymlink(t *testing.T) {
	old := "machine = \"m\"\n"
	target := cfgFile(t, old)
	link := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if wrote, err := config.WriteIdentity(link, func() string { return "local:ana" }); err != nil || !wrote {
		t.Fatalf("wrote %v, %v", wrote, err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the config is no longer a symlink: %v", err)
	}
	if got, want := read(t, target), "identity = \"local:ana\"\n"+old; got != want {
		t.Errorf("target %q, want %q", got, want)
	}
}

// A second identity line would be a duplicate key: the file would not parse any more.
func TestEnsureIdentityKeepsAnEmptyOne(t *testing.T) {
	old := "identity = \"\"\n"
	p := cfgFile(t, old)
	l := &lookup{login: "ana"}
	if err := config.EnsureIdentity(p, l.fn); err != nil {
		t.Fatal(err)
	}
	if l.calls != 0 || read(t, p) != old {
		t.Fatalf("calls %d, file %q", l.calls, read(t, p))
	}
}

// Kept: guards that a file that does not parse is left byte for byte as it was.
func TestEnsureIdentityBrokenToml(t *testing.T) {
	old := "machine = = \n"
	p := cfgFile(t, old)
	l := &lookup{login: "ana"}
	if err := config.EnsureIdentity(p, l.fn); err != nil {
		t.Fatal(err)
	}
	if l.calls != 0 || read(t, p) != old {
		t.Fatalf("calls %d, file %q", l.calls, read(t, p))
	}
}

// Kept: guards that the second run finds the written identity and does not ask gh again.
func TestEnsureIdentityOnce(t *testing.T) {
	p := cfgFile(t, "")
	l := &lookup{login: "ana"}
	for range 2 {
		if err := config.EnsureIdentity(p, l.fn); err != nil {
			t.Fatal(err)
		}
	}
	if l.calls != 1 {
		t.Fatalf("lookup called %d times", l.calls)
	}
}
