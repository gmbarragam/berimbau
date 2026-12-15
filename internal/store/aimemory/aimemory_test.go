package aimemory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/store"
	"berimbau/internal/store/storetest"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	code := m.Run()
	srv.stop()
	os.Exit(code)
}

func needServer(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ai-memory"); err != nil {
		t.Skip("ai-memory is not on PATH: the run against a throwaway ai-memory server is skipped")
	}
}

func TestConformance(t *testing.T) {
	needServer(t)
	storetest.Run(t, storetest.Harness{
		NewBacking: srv.newBacking,
		Open:       func(backing, author string) store.Pages { return tamperer{open(backing, author)} },
		Authors:    [2]string{"alice", "bob"},
	})
	if t.Failed() {
		t.Log(srv.logTail())
	}
}

// logTail is the end of the server's log, for a failure message: "" when there is none.
func (s *server) logTail() string {
	if s.dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(s.dir, "serve.log"))
	if err != nil {
		return ""
	}
	const keep = 3000
	if len(data) > keep {
		data = data[len(data)-keep:]
	}
	return "\nserve.log tail:\n" + string(data)
}

// tamperer adds what berimbau never does, over the server's own API, so the store
// gets storetest's tamper tests.
type tamperer struct{ *Store }

// Overwrite is memory_write_page without create_only: the server keeps the old version.
func (s tamperer) Overwrite(path, body string) error {
	v, err := s.Latest(ctx, path)
	if err != nil {
		return err
	}
	return s.call(ctx, "memory_write_page", writeArgs{Workspace: s.Workspace, Project: s.Project, Path: path,
		Body: body, Kind: v.Kind, Tier: v.Tier, Pinned: v.Pinned})
}

// Delete is memory_delete_page: the server drops every version.
func (s tamperer) Delete(path string) error {
	return s.call(ctx, "memory_delete_page", map[string]string{"workspace": s.Workspace, "project": s.Project, "path": path})
}

// TestFirst rebuilds first versions the diff can carry and refuses the one it cannot.
func TestFirst(t *testing.T) {
	needServer(t)
	backing := srv.newBacking(t)
	alice, bob := open(backing, "alice"), tamperer{open(backing, "bob")}
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"no final newline", "# A\n\nno final newline", nil},
		{"blank last line", "# B\n\nbody\n\n", nil},
		{"over the diff limit", "# C\n" + strings.Repeat("line\n", 1000), store.ErrUnrecoverable},
	} {
		path := "first/" + strings.ReplaceAll(tc.name, " ", "-") + ".md"
		if err := alice.Create(ctx, store.NewPage{Path: path, Body: tc.body, Kind: "berimbau.test", Tier: "semantic", Pinned: true}); err != nil {
			t.Fatal(err)
		}
		v1, err := alice.Latest(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if err := bob.Overwrite(path, "# forged\n"); err != nil {
			t.Fatal(err)
		}
		first, err := alice.First(ctx, path)
		switch {
		case tc.want != nil && !errors.Is(err, tc.want):
			t.Errorf("%s: First = %+v, %v; want %v", tc.name, first, err, tc.want)
		case tc.want == nil && (err != nil || first != v1):
			t.Errorf("%s: First = %+v, %v\nwant    %+v", tc.name, first, err, v1)
		}
	}
}

// TestChangedAtSince: since is inclusive, at the microsecond the server keeps.
func TestChangedAtSince(t *testing.T) {
	needServer(t)
	s := open(srv.newBacking(t), "alice")
	if err := s.Create(ctx, store.NewPage{Path: "at.md", Body: "# At\n", Kind: "berimbau.test", Tier: "semantic"}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Latest(ctx, "at.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		since time.Time
		want  int
	}{{v.UpdatedAt, 1}, {v.UpdatedAt.Add(time.Microsecond), 0}} {
		if rows, _, err := s.Changed(ctx, tc.since, ""); err != nil || len(rows) != tc.want {
			t.Errorf("Changed(%s) = %v, %v; want %d rows", tc.since.Format(time.RFC3339Nano), rows, err, tc.want)
		}
	}
}

// TestEmptyProject reads a board that has never written a page: the server has no
// project for it yet.
func TestEmptyProject(t *testing.T) {
	needServer(t)
	s := open(srv.newBacking(t), "alice")
	if rows, err := s.List(ctx); err != nil || len(rows) != 0 {
		t.Errorf("List = %v, %v; want nothing", rows, err)
	}
	if rows, next, err := s.Changed(ctx, time.Time{}, ""); err != nil || len(rows) != 0 || next != "" {
		t.Errorf("Changed = %v, %q, %v; want nothing", rows, next, err)
	}
	if _, err := s.First(ctx, "a/missing.md"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("First of a missing page: %v, want ErrNotFound", err)
	}
}

// TestUnavailable needs no server: nothing listens on the port.
func TestUnavailable(t *testing.T) {
	s := &Store{URL: "http://" + freeAddr(t), Workspace: "w", Project: "p", Key: "aim_x"}
	_, err1 := s.List(ctx)
	_, err2 := s.Latest(ctx, "a.md")
	_, err3 := s.First(ctx, "a.md")
	_, _, err4 := s.Changed(ctx, time.Now(), "")
	err5 := s.Create(ctx, store.NewPage{Path: "a.md", Body: "# A\n"})
	for i, err := range []error{err1, err2, err3, err4, err5} {
		if !errors.Is(err, store.ErrUnavailable) {
			t.Errorf("call %d: %v, want ErrUnavailable", i+1, err)
		}
	}
}

func TestReadKey(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ content, want, err string }{
		{"aim_abc\n", "aim_abc", ""},
		{"0f9e8d7c6b5a49382716051f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b", "", "not a personal aim_ key"},
	} {
		file := filepath.Join(dir, "key")
		if err := os.WriteFile(file, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		key, err := ReadKey(file)
		if key != tc.want || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("ReadKey(%q) = %q, %v", tc.content, key, err)
		}
	}
}

// The throwaway server. One per test binary, started by the first backing and stopped
// by TestMain: a fresh temporary data dir and a loopback port that was free a moment
// before. ai-memory runs with HOME and the XDG dirs inside that temporary dir and no
// AI_MEMORY_* variables, so it cannot reach the person's own server or data, and it
// is stopped by its pid. The race test's subprocesses only open backings.

var srv server

type server struct {
	once   sync.Once
	err    error
	dir    string // data/, home/, keys/<author>, serve.log
	url    string
	cmd    *exec.Cmd
	exited chan struct{}
	n      atomic.Int64
}

// backing names an empty project on the server and the directory of the keys.
type backing struct{ URL, Keys, Workspace, Project string }

func (s *server) newBacking(t *testing.T) string {
	s.once.Do(func() { s.err = s.start() })
	if s.err != nil {
		t.Fatal(s.err)
	}
	b, _ := json.Marshal(backing{s.url, filepath.Join(s.dir, "keys"), "storetest", fmt.Sprintf("p%d", s.n.Add(1))})
	return string(b)
}

// open is a store on backing that writes as author: "" is root.
func open(name, author string) *Store {
	var b backing
	if err := json.Unmarshal([]byte(name), &b); err != nil {
		panic(err)
	}
	key, err := os.ReadFile(filepath.Join(b.Keys, cmp.Or(author, "root")))
	if err != nil {
		panic(err)
	}
	return &Store{URL: b.URL, Workspace: b.Workspace, Project: b.Project, Key: string(key), PageSize: 2}
}

// tempBase is where the throwaway server keeps its data: memory-backed when the box
// has /dev/shm. The server syncs its database on every write, and on a disk that
// other test packages are writing to (make quick) one sync can wait minutes: measured
// with the io pressure at 40% (/proc/pressure/io), creates took 30 s and more, while
// the same creates take 60 ms on an idle disk. What the test checks is the client,
// not the server's durability, so the disk is left out of it.
func tempBase() string {
	if fi, err := os.Stat("/dev/shm"); err == nil && fi.IsDir() {
		if f, err := os.CreateTemp("/dev/shm", "berimbau-probe-"); err == nil {
			f.Close()
			os.Remove(f.Name())
			return "/dev/shm"
		}
	}
	return ""
}

func (s *server) start() error {
	dir, err := os.MkdirTemp(tempBase(), "berimbau-aimemory-")
	if err != nil {
		return err
	}
	s.dir = dir
	data, home := filepath.Join(dir, "data"), filepath.Join(dir, "home")
	for _, d := range []string{home, filepath.Join(dir, "keys")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	env := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home + "/.config", "XDG_DATA_HOME=" + home + "/.local/share",
		"XDG_STATE_HOME=" + home + "/.local/state", "XDG_CACHE_HOME=" + home + "/.cache"}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AI_MEMORY") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "XDG_") {
			env = append(env, kv)
		}
	}
	initCmd := exec.Command("ai-memory", "--data-dir", data, "init")
	initCmd.Env = env
	if out, err := initCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ai-memory init: %v\n%s", err, out)
	}

	addr, err := freeAddrErr()
	if err != nil {
		return err
	}
	// No embedding model download, and the config's own bind is this port too.
	cfg := filepath.Join(data, "config.toml")
	text, err := os.ReadFile(cfg)
	if err != nil {
		return err
	}
	bind := regexp.MustCompile(`(?m)^bind = .*$`)
	if !bind.Match(text) {
		return fmt.Errorf("%s has no bind line", cfg)
	}
	text = bind.ReplaceAllLiteral(text, []byte(fmt.Sprintf("bind = %q", addr)))
	if err := os.WriteFile(cfg, append([]byte("embedding_provider = \"none\"\n"), text...), 0o600); err != nil {
		return err
	}

	log, err := os.Create(filepath.Join(dir, "serve.log"))
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command("ai-memory", "serve", "--data-dir", data, "--transport", "http", "--bind", addr,
		"--enable-api", "--no-watcher")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, log, log
	if err := cmd.Start(); err != nil {
		return err
	}
	s.cmd, s.exited, s.url = cmd, make(chan struct{}), "http://"+addr
	go func() { cmd.Wait(); close(s.exited) }()

	root, err := os.ReadFile(filepath.Join(data, "auth-tokens", "default"))
	if err != nil {
		return err
	}
	rootKey := strings.TrimSpace(string(root))
	// Up means our process is alive and takes our root token: a server that took the
	// port first would refuse it.
	for i := 0; ; i++ {
		select {
		case <-s.exited:
			return fmt.Errorf("ai-memory serve exited; see %s%s", log.Name(), s.logTail())
		case <-time.After(100 * time.Millisecond):
		}
		_, err := s.request(rootKey, http.MethodGet, "/api/v1/workspaces", nil)
		if err == nil {
			break
		}
		if i == 300 {
			return fmt.Errorf("ai-memory serve on %s did not answer: %v%s", addr, err, s.logTail())
		}
	}
	keys := map[string]string{"root": rootKey}
	for _, user := range []string{"alice", "bob"} {
		if _, err := s.request(rootKey, http.MethodPost, "/admin/human-users", map[string]string{"username": user}); err != nil {
			return err
		}
		out, err := s.request(rootKey, http.MethodPost, "/admin/api-credentials", map[string]string{"username": user, "label": "storetest"})
		if err != nil {
			return err
		}
		var c struct{ Token string }
		if err := json.Unmarshal(out, &c); err != nil || !strings.HasPrefix(c.Token, "aim_") {
			return fmt.Errorf("api credential for %s: %v %s", user, err, out)
		}
		keys[user] = c.Token
	}
	for name, key := range keys {
		if err := os.WriteFile(filepath.Join(dir, "keys", name), []byte(key), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// request sends one request to the throwaway server and wants a 200.
func (s *server) request(key, method, path string, body any) ([]byte, error) {
	var in []byte
	if body != nil {
		in, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, s.url+path, bytes.NewReader(in))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	out.ReadFrom(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, out.Bytes())
	}
	return out.Bytes(), nil
}

// stop ends the server by its pid and removes the temporary dir.
func (s *server) stop() {
	if s.cmd != nil {
		s.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.exited:
		case <-time.After(10 * time.Second):
			s.cmd.Process.Kill()
			<-s.exited
		}
	}
	if s.dir != "" {
		os.RemoveAll(s.dir)
	}
}

func freeAddrErr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

func freeAddr(t *testing.T) string {
	addr, err := freeAddrErr()
	if err != nil {
		t.Fatal(err)
	}
	return addr
}
