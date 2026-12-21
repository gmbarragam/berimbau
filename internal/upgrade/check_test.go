package upgrade_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/upgrade"
)

// versionServer answers every request with status and body, and records each URI.
func versionServer(t *testing.T, status int, body string) (url string, uris *[]string) {
	t.Helper()
	uris = new([]string)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*uris = append(*uris, r.Method+" "+r.RequestURI)
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s.URL, uris
}

func latestIn(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "latest"))
	return string(data)
}

func TestRefreshStoresLatest(t *testing.T) {
	url, uris := versionServer(t, http.StatusOK, "0.4.1\n")
	dir := filepath.Join(t.TempDir(), "update")
	if err := upgrade.Refresh(context.Background(), dir, url+"/"); err != nil {
		t.Fatal(err)
	}
	if got := latestIn(dir); got != "0.4.1\n" {
		t.Errorf("latest %q, want 0.4.1", got)
	}
	if got := strings.Join(*uris, ", "); got != "GET /VERSION" {
		t.Errorf("requests %q, want GET /VERSION", got)
	}
}

func TestRefreshIgnoresBadAnswers(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{
		{200, ""}, {200, "soon"}, {200, "v0.4.1"}, {200, "0.4.1-2-gabc"}, {200, "0.4.1\n0.4.2"},
		{200, "0.4.1" + strings.Repeat(" ", 64)}, {404, "0.4.1"}, {500, "0.4.1"},
	} {
		url, _ := versionServer(t, c.status, c.body)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "latest"), []byte("0.4.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := upgrade.Refresh(context.Background(), dir, url); err == nil {
			t.Errorf("%d %q: no error", c.status, c.body)
		}
		if got := latestIn(dir); got != "0.4.0\n" {
			t.Errorf("%d %q: latest %q, want it unchanged", c.status, c.body, got)
		}
	}
}

func TestRefreshGivesUpOnHang(t *testing.T) {
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer s.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	dir := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- upgrade.Refresh(ctx, dir, s.URL) }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("no error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Refresh outlived its context")
	}
	if got := latestIn(dir); got != "" {
		t.Errorf("latest %q, want none", got)
	}
}

func TestNoticeComparesAsMinEngine(t *testing.T) {
	for _, c := range []struct {
		running, latest string
		line, fetch     bool
	}{
		{"0.4.0", "0.4.1", true, true},
		{"0.4.1", "0.4.1", false, true},
		{"0.4.1-3-gabc123def456", "0.4.1", false, true},
		{"0.4.0-3-gabc123def456", "0.4.1", true, true},
		{"0.4.1-3-gabc", "0.4.1", false, false}, // no version EngineBelow orders
		{"0.5.0", "0.4.1", false, true},
		{"dev", "0.4.1", false, false},
		{"junk", "0.4.1", false, false},
		{"0.4.0", "garbage", false, true},
		{"0.4.0", "", false, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "latest"), []byte(c.latest+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		line, fetch, err := upgrade.Notice(dir, c.running, "berimbau upgrade")
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if c.line {
			want = "berimbau " + c.latest + " is out (you run " + c.running + "): berimbau upgrade"
		}
		if line != want || fetch != c.fetch {
			t.Errorf("running %s, latest %q: line %q fetch %v, want %q %v", c.running, c.latest, line, fetch, want, c.fetch)
		}
	}
}

func TestNoticeAgesByMtime(t *testing.T) {
	for _, c := range []struct {
		age time.Duration
		due bool
	}{
		{23 * time.Hour, false},
		{25 * time.Hour, true},
		{-48 * time.Hour, true}, // in the future: the clock was set back
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "latest"), []byte("0.4.1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-c.age)
		for _, name := range []string{"tried", "shown"} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		line, fetch, err := upgrade.Notice(dir, "0.4.0", "berimbau upgrade")
		if err != nil {
			t.Fatal(err)
		}
		if (line != "") != c.due || fetch != c.due {
			t.Errorf("age %v: line %q fetch %v, want due %v", c.age, line, fetch, c.due)
		}
	}
}

func TestCommandForHomebrew(t *testing.T) {
	cellar := filepath.Join(t.TempDir(), "Cellar", "berimbau", "0.4.0", "bin", "berimbau")
	if err := os.MkdirAll(filepath.Dir(cellar), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cellar, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "berimbau")
	if err := os.Symlink(cellar, link); err != nil {
		t.Fatal(err)
	}
	for exe, want := range map[string]string{
		"/opt/homebrew/Cellar/berimbau/0.4.0/bin/berimbau": "brew upgrade berimbau",
		link:                              "brew upgrade berimbau",
		"/home/ana/.local/bin/berimbau":   "berimbau upgrade",
		"/usr/bin/berimbau":               "berimbau upgrade",
		"/usr/local/Cellar/other/bin/own": "berimbau upgrade",
		"":                                "berimbau upgrade",
	} {
		if got := upgrade.Command(exe); got != want {
			t.Errorf("Command(%q) = %q, want %q", exe, got, want)
		}
	}
}
