package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"berimbau/internal/config"
	"berimbau/internal/event"
)

func load(t *testing.T, toml string) (*config.Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	return config.Load(path, "/work/proj")
}

func TestMachineFromHostname(t *testing.T) {
	for host, want := range map[string]string{
		"PC":                    "pc",
		"My Laptop.local":       "my-laptop.local",
		"DESKTOP-ÁB12":          "desktop--b12",
		strings.Repeat("h", 70): strings.Repeat("h", 64),
	} {
		if got := config.MachineFromHostname(host); got != want {
			t.Errorf("MachineFromHostname(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestLoad(t *testing.T) {
	c, err := load(t, `
identity = "github:ana"
machine = "laptop"
consent = "step"
kill_grace = "3s"
wip = 3
[store]
root = "data/events"
[env]
"agent:fixer" = ["GOFLAGS"]
`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Identity != "github:ana" || c.Machine != "laptop" || c.Consent != "step" || c.KillGrace != 3*time.Second || c.InlineWait != 20*time.Second || c.WIP != 3 {
		t.Fatalf("config = %+v", c)
	}
	if !filepath.IsAbs(c.Path) || filepath.Base(c.Path) != "config.toml" {
		t.Fatalf("path = %q, want the absolute path of the file read", c.Path)
	}
	if c.Store.Kind != "file" || c.Store.Root != "/work/proj/data/events" {
		t.Fatalf("store = %+v, want file at the project-relative root", c.Store)
	}
}

func TestLoadAIMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	toml := base + "[store]\nkind = \"ai-memory\"\nurl = \"http://127.0.0.1:1/\"\nkey_file = \"keys/ana\"\n"
	if err := os.WriteFile(path, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path, "/work/My Proj")
	if err != nil {
		t.Fatal(err)
	}
	want := config.Store{Kind: "ai-memory", URL: "http://127.0.0.1:1", Workspace: "berimbau", Project: "my-proj",
		KeyFile: filepath.Join(filepath.Dir(path), "keys", "ana")}
	if c.Store != want {
		t.Fatalf("store = %+v\nwant    %+v", c.Store, want)
	}
}

func TestStoreID(t *testing.T) {
	file := func(root string) string { return fmt.Sprintf("[store]\nroot = %q\n", root) }
	mem := func(url, workspace, project, key string) string {
		return fmt.Sprintf("[store]\nkind = \"ai-memory\"\nurl = %q\nworkspace = %q\nproject = %q\nkey_file = %q\n",
			url, workspace, project, key)
	}
	id := func(toml string) string {
		t.Helper()
		c, err := load(t, base+toml)
		if err != nil {
			t.Fatal(err)
		}
		got := c.Store.ID()
		if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(got) {
			t.Errorf("ID of %q = %q, want 16 hex characters", toml, got)
		}
		return got
	}
	one := mem("http://127.0.0.1:1", "w", "p", "/keys/ana")
	for name, c := range map[string]struct {
		a, b  string
		equal bool
	}{
		"same file root":                 {file("/data/a"), file("/data/a"), true},
		"relative and absolute root":     {file("data/a"), file("/work/proj/data/a"), true},
		"trailing slash":                 {file("/data/a"), file("/data/a/"), true},
		"another root":                   {file("/data/a"), file("/data/b"), false},
		"another url":                    {one, mem("http://127.0.0.1:2", "w", "p", "/keys/ana"), false},
		"another workspace":              {one, mem("http://127.0.0.1:1", "x", "p", "/keys/ana"), false},
		"another project":                {one, mem("http://127.0.0.1:1", "w", "q", "/keys/ana"), false},
		"another key file":               {one, mem("http://127.0.0.1:1", "w", "p", "/keys/new"), true},
		"fields do not run into another": {mem("http://127.0.0.1:1", "ab", "c", "/k"), mem("http://127.0.0.1:1", "a", "bc", "/k"), false},
	} {
		if a, b := id(c.a), id(c.b); (a == b) != c.equal {
			t.Errorf("%s: ids %s and %s, want equal = %v", name, a, b, c.equal)
		}
	}
}

func TestLoadDefaultsMachineToHostname(t *testing.T) {
	c, err := load(t, `identity = "github:ana"`)
	host, _ := os.Hostname()
	if want := config.MachineFromHostname(host); err != nil || c.Machine != want {
		t.Fatalf("Load = %+v, %v; want machine %q", c, err, want)
	}
	if c.Store.Root != "/work/proj/.berimbau/store" || c.Consent != "card" {
		t.Fatalf("store root = %q, consent %q; want the defaults", c.Store.Root, c.Consent)
	}
}

func TestLoadRejects(t *testing.T) {
	for _, tc := range []struct{ name, toml, want string }{
		{"uppercase machine", "identity = \"github:ana\"\nmachine = \"PC\"\n", `machine: name "PC" must match`},
		{"sanitized machine", "identity = \"github:ana\"\nmachine = \"task-breakdown-and-plan\"\n", "sanitizer"},
		{"no identity", "machine = \"laptop\"\n", "identity is not set"},
		{"unknown store kind", base + "[store]\nkind = \"redis\"\n", `store kind "redis" must be file or ai-memory`},
		{"ai-memory without url", base + "[store]\nkind = \"ai-memory\"\nkey_file = \"/k\"\n", "store: url is not set"},
		{"ai-memory bad url", base + "[store]\nkind = \"ai-memory\"\nurl = \"localhost:1\"\nkey_file = \"/k\"\n", `store: url "localhost:1" must be`},
		{"ai-memory without key", base + "[store]\nkind = \"ai-memory\"\nurl = \"http://h:1\"\n", "store: key_file is not set"},
		{"ai-memory with root", base + "[store]\nkind = \"ai-memory\"\nurl = \"http://h:1\"\nkey_file = \"/k\"\nroot = \"r\"\n", `store: root is for kind = "file"`},
		{"ai-memory bad project", base + "[store]\nkind = \"ai-memory\"\nurl = \"http://h:1\"\nkey_file = \"/k\"\nproject = \"My Board\"\n", `store: project "My Board" must match`},
		{"file with url", base + "[store]\nurl = \"http://h:1\"\n", `url, workspace, project and key_file are for kind = "ai-memory"`},
		{"bad duration", "identity = \"github:ana\"\nmachine = \"pc\"\nkill_grace = \"soon\"\n", "kill_grace"},
		{"unknown key", "identity = \"github:ana\"\nmachine = \"pc\"\nconsent_scope = \"card\"\n", `unknown key "consent_scope"`},
		{"wip zero", base + "wip = 0\n", "wip 0 must be at least 1"},
		{"wip not a number", base + "wip = \"2\"\n", "wip"},
		{"bad consent", "identity = \"github:ana\"\nmachine = \"pc\"\nconsent = \"run\"\n", `consent "run" must be card or step`},
		{"bad env key", "identity = \"github:ana\"\nmachine = \"pc\"\n[env]\nfixer = [\"X\"]\n", `env key "fixer"`},
		{"engine-set env name", base + "[env]\n\"agent:shipper\" = [\"GOFLAGS\", \"BERIMBAU_CONFIG\"]\n",
			`env "agent:shipper": BERIMBAU_CONFIG is set by the engine`},
		{"env PATH", base + "[env]\n\"check:ci\" = [\"PATH\"]\n", `env "check:ci": PATH is set by the engine`},
		{"env HOME", base + "[env]\n\"agent:fixer\" = [\"HOME\"]\n", `env "agent:fixer": HOME is set by the engine`},
		{"env not a name", base + "[env]\n\"agent:fixer\" = [\"A=B\"]\n", `env "agent:fixer": "A=B" is not a variable name`},
		{"notifier without a name", notifier(`argv = ["true"]`), "notifier 1: name is not set"},
		{"unsafe notifier name", notifier(`name = "Desk"`, `argv = ["true"]`), `notifier "Desk": name "Desk" must match`},
		{"notifier name twice", notifier(`name = "d"`, `argv = ["true"]`) + notifier(`name = "d"`, `argv = ["true"]`)[len(base):],
			`notifier "d": the name is used twice`},
		{"empty argv", notifier(`name = "d"`), `notifier "d": argv is empty`},
		{"relative argv", notifier(`name = "d"`, `argv = ["bin/notify"]`), "must be an absolute path or a name found in PATH"},
		{"argv not on PATH", notifier(`name = "d"`, `argv = ["berimbau-no-such-notifier"]`), `notifier "d": argv[0]`},
		{"unknown kind", notifier(`name = "d"`, `argv = ["true"]`, `kinds = ["gate"]`), `notifier "d": "gate" is not an event kind`},
		{"bad about", notifier(`name = "d"`, `argv = ["true"]`, `about = "team"`), `about "team" must be me or all`},
		{"zero timeout", notifier(`name = "d"`, `argv = ["true"]`, `timeout = "0s"`), `timeout "0s" is not a positive duration`},
		{"bad env name", notifier(`name = "d"`, `argv = ["true"]`, `env = ["A=B"]`), `env "A=B" is not a variable name`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := load(t, tc.toml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load = %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}

const base = "identity = \"github:ana\"\nmachine = \"pc\"\n"

func notifier(lines ...string) string {
	return base + "[[notifier]]\n" + strings.Join(lines, "\n") + "\n"
}

func TestLoadNotifiers(t *testing.T) {
	c, err := load(t, notifier(`name = "desktop"`, `argv = ["true", "-x"]`, `kinds = ["parked", "assigned"]`, `env = ["DISPLAY"]`)+
		"[[notifier]]\n"+`name = "all"`+"\n"+`argv = ["/bin/sh"]`+"\n"+`about = "all"`+"\n"+`self = true`+"\n"+`timeout = "250ms"`+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Notifiers) != 2 {
		t.Fatalf("notifiers = %+v", c.Notifiers)
	}
	d, a := c.Notifiers[0], c.Notifiers[1]
	if !filepath.IsAbs(d.Argv[0]) || filepath.Base(d.Argv[0]) != "true" || d.Argv[1] != "-x" || d.About != "me" || d.Self ||
		d.Timeout != 5*time.Second || d.Env[0] != "DISPLAY" {
		t.Errorf("desktop = %+v, want true resolved on PATH and the defaults", d)
	}
	if !d.Wants(event.Parked) || d.Wants(event.Approved) || !a.Wants(event.Approved) {
		t.Errorf("kinds: desktop %v, all %v", d.Kinds, a.Kinds)
	}
	if a.Argv[0] != "/bin/sh" || a.About != "all" || !a.Self || a.Timeout != 250*time.Millisecond {
		t.Errorf("all = %+v", a)
	}
}

func TestReserveAfter(t *testing.T) {
	const who = "identity = \"github:ana\"\nmachine = \"laptop\"\n"
	for _, tc := range []struct{ line, want string }{
		{"", "10m0s"},
		{`reserve_after = "90s"`, "1m30s"},
		{`reserve_after = "0"`, "0s"},
		{`reserve_after = "off"`, "off"},
	} {
		c, err := load(t, who+tc.line+"\n")
		if err != nil {
			t.Fatalf("%q: %v", tc.line, err)
		}
		got := "off"
		if c.ReserveAfter != nil {
			got = c.ReserveAfter.String()
		}
		if got != tc.want {
			t.Errorf("%q: reserve_after = %s, want %s", tc.line, got, tc.want)
		}
	}
	for _, bad := range []string{"-1s", "soon", "OFF"} {
		_, err := load(t, who+"reserve_after = \""+bad+"\"\n")
		want := `reserve_after "` + bad + `" is not a duration such as "10m", "0" or "off"`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want %s", bad, err, want)
		}
	}
}

func TestLoadDefaultsWIPToOne(t *testing.T) {
	c, err := load(t, base)
	if err != nil || c.WIP != 1 {
		t.Fatalf("Load = %+v, %v; want wip 1", c, err)
	}
}

func TestLoadMissingFileNeedsIdentity(t *testing.T) {
	_, err := config.Load(filepath.Join(t.TempDir(), "absent.toml"), "/p")
	if err == nil || !strings.Contains(err.Error(), "identity is not set") {
		t.Fatalf("Load = %v", err)
	}
}

func TestLoadRecordsTheAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	c, err := config.Load("config.toml", "/p")
	if want := filepath.Join(dir, "config.toml"); err != nil || c.Path != want {
		t.Fatalf("Load(relative) = %+v, %v; want Path %q", c, err, want)
	}
}
