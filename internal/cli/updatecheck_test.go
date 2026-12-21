package cli_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/engine"
	"berimbau/internal/flow"
)

const newerLine = "berimbau 0.4.1 is out (you run 0.4.0): berimbau upgrade\n"

// updates is a project whose streams are terminals, on engine 0.4.0, with a release
// server that has 0.4.1 and a state directory of its own. The spawn seam runs the
// check in-process and counts it.
type updates struct {
	*project
	dir              string // the check's directory
	requests, spawns int
	notTerminal      any // the one stream that is none
}

func newUpdates(t *testing.T) *updates {
	t.Helper()
	u := &updates{project: newProject(t, twoSteps, map[string]string{"agents/ok": "true"})}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.requests++
		w.Write([]byte("0.4.1\n"))
	}))
	t.Cleanup(s.Close)
	state := t.TempDir()
	u.dir = filepath.Join(state, "berimbau", "update")
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("BERIMBAU_RELEASE_URL", s.URL)
	t.Setenv("CI", "") // these tests run in CI
	t.Setenv("BERIMBAU_NO_UPDATE_CHECK", "")
	old := engine.Version
	engine.Version = "0.4.0"
	t.Cleanup(func() { engine.Version = old })
	t.Cleanup(cli.SetUpdateHooks(
		func(stream any) bool { return stream != u.notTerminal },
		func(check func()) error { u.spawns++; check(); return nil }))
	return u
}

// file writes the check's file name, age old.
func (u *updates) file(name, text string, age time.Duration) {
	u.t.Helper()
	path := filepath.Join(u.dir, name)
	write(u.t, path, text, 0o644)
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		u.t.Fatal(err)
	}
}

// ok requires a command to succeed and returns its stderr.
func (u *updates) succeeds(args ...string) string {
	u.t.Helper()
	_, errOut, code := u.run(args...)
	if code != 0 {
		u.t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
	}
	return errOut
}

func TestUpdateStaleRefreshesThenPrints(t *testing.T) {
	u := newUpdates(t)
	if got := u.succeeds("status"); got != "" || u.requests != 1 {
		t.Fatalf("first: stderr %q, %d requests, want nothing printed and 1", got, u.requests)
	}
	out, errOut, code := u.run("status")
	if errOut != newerLine || code != 0 || strings.Contains(out, "is out") {
		t.Errorf("second: exit %d, stdout %q, stderr %q, want the line on stderr", code, out, errOut)
	}
	if got := u.succeeds("status"); got != "" || u.requests != 1 {
		t.Errorf("third: stderr %q, %d requests", got, u.requests)
	}
}

func TestUpdateFreshAsksNothing(t *testing.T) {
	u := newUpdates(t)
	u.file("tried", "", time.Hour)
	u.succeeds("status")
	u.succeeds("inbox")
	if u.spawns != 0 || u.requests != 0 {
		t.Errorf("%d spawns, %d requests, want none", u.spawns, u.requests)
	}
}

func TestUpdateFailureWaitsADay(t *testing.T) {
	u := newUpdates(t)
	t.Setenv("BERIMBAU_RELEASE_URL", "http://127.0.0.1:1")
	for range 2 {
		if got := u.succeeds("status"); got != "" {
			t.Errorf("stderr %q, want nothing", got)
		}
	}
	if u.spawns != 1 {
		t.Errorf("%d spawns, want 1", u.spawns)
	}
}

func TestUpdateAfterEachCommand(t *testing.T) {
	u := newUpdates(t)
	u.succeeds("update", "--yes")
	var c card
	u.ok(&c, "add", "a card", "--no-take")
	u.file("tried", "", 0)
	u.file("latest", "0.4.1\n", 0)
	for _, tc := range []struct {
		args  []string
		says  bool
		fails bool
	}{
		{args: []string{"status"}, says: true},
		{args: []string{"status", "--all"}, says: true},
		{args: []string{"inbox"}, says: true},
		{args: []string{"inbox", "--all"}, says: true},
		{args: []string{"card", c.ID}, says: true},
		{args: []string{"add", "another", "--no-take"}},
		{args: []string{"serve", "--once"}},
		{args: []string{"card", "zzzzzzzz"}, fails: true},
	} {
		os.Remove(filepath.Join(u.dir, "shown"))
		_, errOut, code := u.run(tc.args...)
		if (code != 0) != tc.fails {
			t.Errorf("%v: exit %d\n%s", tc.args, code, errOut)
		}
		if got := strings.Contains(errOut, newerLine); got != tc.says {
			t.Errorf("%v: line printed %v, want %v\n%s", tc.args, got, tc.says, errOut)
		}
	}
}

func TestUpdateSuppressed(t *testing.T) {
	var out, errb bytes.Buffer
	for name, tc := range map[string]struct {
		args   []string
		env    [2]string
		config string
		stream any
	}{
		"--json":                       {args: []string{"status", "--json"}},
		"stdout not a terminal":        {stream: &out},
		"stderr not a terminal":        {stream: &errb},
		"BERIMBAU_RUN_DIR":             {env: [2]string{"BERIMBAU_RUN_DIR", "/run"}},
		"BERIMBAU_RUN_DIR empty":       {env: [2]string{"BERIMBAU_RUN_DIR", ""}},
		"CI":                           {env: [2]string{"CI", "true"}},
		"BERIMBAU_NO_UPDATE_CHECK":     {env: [2]string{"BERIMBAU_NO_UPDATE_CHECK", "1"}},
		"update_check = false":         {config: "identity = \"github:ana\"\nupdate_check = false\n"},
		"broken config.toml":           {config: "identity = \n", args: []string{"status", "--all"}},
		"no identity is not a turnoff": {config: "machine = \"laptop\"\n", args: []string{"status", "--all"}},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpdates(t)
			u.notTerminal = tc.stream
			if tc.env[0] != "" {
				t.Setenv(tc.env[0], tc.env[1])
			}
			if tc.config != "" {
				write(t, filepath.Join(u.root, "config.toml"), tc.config, 0o644)
			}
			if tc.args == nil {
				tc.args = []string{"status"}
			}
			u.file("latest", "0.4.1\n", 0)
			u.file("tried", "", 48*time.Hour)
			before, err := os.Stat(filepath.Join(u.dir, "tried"))
			if err != nil {
				t.Fatal(err)
			}
			out.Reset()
			errb.Reset()
			code := cli.Main(tc.args, strings.NewReader(""), &out, &errb, func(string) flow.Repo { return u.fake })
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, errb.String())
			}
			// The last row is the near miss: it shows the others do suppress something.
			on := name == "no identity is not a turnoff"
			after, err := os.Stat(filepath.Join(u.dir, "tried"))
			if err != nil {
				t.Fatal(err)
			}
			_, shown := os.Stat(filepath.Join(u.dir, "shown"))
			said := strings.Contains(errb.String(), "is out")
			touched := !after.ModTime().Equal(before.ModTime())
			if said != on || touched != on || (shown == nil) != on || (u.spawns == 1) != on {
				t.Errorf("said %v, tried touched %v, shown %v, %d spawns, want all %v\n%s",
					said, touched, shown == nil, u.spawns, on, errb.String())
			}
		})
	}
}

func TestUpdateCheckCommandHonoursOptOut(t *testing.T) {
	u := newUpdates(t)
	check := func() {
		t.Helper()
		out, errOut, code := u.run("__update-check")
		if code != 0 || out != "" || errOut != "" {
			t.Errorf("__update-check: exit %d, %q, %q, want silence", code, out, errOut)
		}
	}
	for _, name := range []string{"BERIMBAU_NO_UPDATE_CHECK", "CI", "BERIMBAU_RUN_DIR"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "1")
			check()
			if u.requests != 0 {
				t.Errorf("%d requests, want none", u.requests)
			}
		})
	}
	os.Unsetenv("BERIMBAU_RUN_DIR")
	check()
	if u.requests != 1 {
		t.Errorf("with no opt-out: %d requests, want 1", u.requests)
	}
}

func TestUpdateStateDirUnwritable(t *testing.T) {
	for name, spoil := range map[string]func(u *updates){
		// The directory cannot be made.
		"update is a file": func(u *updates) { write(u.t, u.dir, "", 0o644) },
		// The claim cannot be written.
		"tried is a directory": func(u *updates) {
			path := filepath.Join(u.dir, "tried")
			write(u.t, filepath.Join(path, "x"), "", 0o644)
			at := time.Now().Add(-48 * time.Hour)
			if err := os.Chtimes(path, at, at); err != nil {
				u.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpdates(t)
			u.notTerminal = os.Stdin // every buffer is a terminal
			want, _, _ := u.run("status")
			u.spawns, u.requests = 0, 0
			if err := os.RemoveAll(u.dir); err != nil {
				t.Fatal(err)
			}
			spoil(u)
			out, errOut, code := u.run("status")
			if code != 0 || out != want || errOut != "" {
				t.Errorf("exit %d, stdout %q (want %q), stderr %q", code, out, want, errOut)
			}
			if u.spawns != 0 || u.requests != 0 {
				t.Errorf("%d spawns, %d requests, want none", u.spawns, u.requests)
			}
		})
	}
}
