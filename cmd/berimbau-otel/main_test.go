package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/otel"
)

// project is an empty board with a file store, as BERIMBAU_CONFIG.
func project(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".berimbau", "board.toml"), []byte("[[step]]\nid = \"fix\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "config.toml")
	text := "identity = \"github:test\"\nmachine = \"m\"\n\n[store]\nkind = \"file\"\nroot = \"" + t.TempDir() + "\"\n"
	if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BERIMBAU_CONFIG", cfg)
	return root
}

func server(t *testing.T) (url string, requests *int) {
	n := new(int)
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { *n++ }))
	t.Cleanup(s.Close)
	return s.URL, n
}

func TestNoRemoteWithoutFlag(t *testing.T) {
	url, local := server(t)
	other, remote := server(t)
	spans := []otel.Span{{Kind: otel.KindCard}}
	for _, cmd := range []string{"notify", "replay"} {
		if to, _, err := parse([]string{cmd}); err != nil || to.remote != "" || to.endpoint != otel.DefaultEndpoint {
			t.Errorf("%s with no flags: %+v, %v", cmd, to, err)
		}
	}
	if err := send(context.Background(), destinations{endpoint: url}, spans); err != nil || *local != 1 || *remote != 0 {
		t.Errorf("without --remote: err %v, %d local, %d remote", err, *local, *remote)
	}
	if err := send(context.Background(), destinations{endpoint: url, remote: other}, spans); err != nil || *local != 2 || *remote != 1 {
		t.Errorf("with --remote: err %v, %d local, %d remote", err, *local, *remote)
	}
}

func TestBoardEventPostsNothing(t *testing.T) {
	url, n := server(t)
	in := `{"board":"/nowhere","card":null,"event":{"id":"x"}}`
	if err := run(context.Background(), []string{"notify", "--endpoint", url}, strings.NewReader(in)); err != nil || *n != 0 {
		t.Errorf("err %v, %d requests", err, *n)
	}
}

func TestBadInput(t *testing.T) {
	root := project(t)
	url, n := server(t)
	for name, in := range map[string]string{
		"empty":        "",
		"not JSON":     "hello",
		"unknown card": `{"board":"` + root + `","card":{"id":"nosuchcard"},"event":{"id":"x"}}`,
	} {
		err := run(context.Background(), []string{"notify", "--endpoint", url}, strings.NewReader(in))
		if err == nil || *n != 0 {
			t.Errorf("%s: err %v, %d requests", name, err, *n)
		}
		if name == "unknown card" && err != nil && !strings.Contains(err.Error(), "no card") {
			t.Errorf("unknown card: %v", err)
		}
	}
}
