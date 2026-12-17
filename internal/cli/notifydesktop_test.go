package cli_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/cli"
	"berimbau/internal/config"
	"berimbau/internal/flow/gitrepo"
)

// fakeProgram puts an executable name first on PATH, which appends each argument it
// gets, NUL after it, to the returned file and exits with status. The test finds the
// desktop programs on PATH as the binary does.
func fakeProgram(t *testing.T, name, status string) (argv func() []string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	write(t, filepath.Join(dir, name), "#!/bin/sh\nprintf '%s\\0' \"$@\" >>'"+log+"'\nexit "+status+"\n", 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(cli.SetDesktop())
	return func() []string {
		data, err := os.ReadFile(log)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	}
}

func configPath(t *testing.T) string {
	t.Helper()
	return os.Getenv("BERIMBAU_CONFIG")
}

func readConfig(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(configPath(t))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInitWritesDesktopNotifier(t *testing.T) {
	r := newRepo(t)
	t.Cleanup(cli.SetGOOS("linux"))
	fakeProgram(t, "notify-send", "0")
	if err := os.Remove(configPath(t)); err != nil {
		t.Fatal(err)
	}
	out := r.ok("init", "--runner", "none")
	if !strings.Contains(out, "added a [[notifier]]") {
		t.Errorf("output does not say the notifier was written:\n%s", out)
	}
	c, err := config.Load(configPath(t), r.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Notifiers) != 1 {
		t.Fatalf("notifiers: %+v\n%s", c.Notifiers, readConfig(t))
	}
	n := c.Notifiers[0]
	var kinds []string
	for _, k := range n.Kinds {
		kinds = append(kinds, string(k))
	}
	if want := []string{"parked", "run_ended", "assigned", "flow_behind"}; n.Name != "desktop" || !slices.Equal(kinds, want) {
		t.Errorf("notifier %q wants %v, want desktop with %v", n.Name, kinds, want)
	}
	// The test binary is not the berimbau of PATH: argv[0] is its path.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if n.Argv[0] != exe || n.Argv[1] != "notify-desktop" {
		t.Errorf("argv = %q, want %q notify-desktop", n.Argv, exe)
	}
}

func TestInitNoDesktopProgram(t *testing.T) {
	r := newRepo(t)
	if err := os.Remove(configPath(t)); err != nil {
		t.Fatal(err)
	}
	out := r.ok("init", "--runner", "none")
	if got := readConfig(t); strings.Contains(got, "notifier") {
		t.Errorf("config.toml:\n%s", got)
	}
	if strings.Contains(out, "notif") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInitExistingConfigKeptNotifier(t *testing.T) {
	for name, c := range map[string]struct {
		extra   string
		printed bool
	}{
		"none":        {"", true},
		"a notifier":  {"[[notifier]]\nname = \"n\"\nargv = [\"true\"]\n", false},
		"empty array": {"notifier = []\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			fakeProgram(t, "notify-send", "0")
			t.Cleanup(cli.SetGOOS("linux"))
			before := "identity = \"github:ana\"\n" + c.extra
			write(t, configPath(t), before, 0o644)
			out := r.ok("init", "--runner", "none")
			if got := readConfig(t); got != before {
				t.Errorf("config.toml changed:\n%s", got)
			}
			if got := strings.Contains(out, `"notify-desktop"]`); got != c.printed {
				t.Errorf("block printed = %v, want %v:\n%s", got, c.printed, out)
			}
		})
	}
}

func TestGuidedInitNotifierAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		existing, answer string
		written          bool
		err              error
	}{
		"new, yes":        {answer: "y\n", written: true},
		"new, enter":      {answer: "\n", written: true},
		"new, no":         {answer: "n\n"},
		"new, end":        {err: cli.ErrNoAnswer},
		"existing, yes":   {existing: "identity = \"github:ana\"\n[env]\n", answer: "y\n", written: true},
		"existing, no":    {existing: "identity = \"github:ana\"\n", answer: "n\n"},
		"existing, end":   {existing: "identity = \"github:ana\"\n", err: cli.ErrNoAnswer},
		"no last newline": {existing: "identity = \"github:ana\"", answer: "y\n", written: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			fakeProgram(t, "notify-send", "0")
			t.Cleanup(cli.SetGOOS("linux"))
			if c.existing == "" {
				if err := os.Remove(configPath(t)); err != nil {
					t.Fatal(err)
				}
			} else {
				write(t, configPath(t), c.existing, 0o644)
			}
			var asked strings.Builder
			said, err := cli.GuidedConfig(r.root, strings.NewReader(c.answer), &asked)
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if !strings.Contains(asked.String(), "Notify you on this desktop when a card waits for you? [Y/n]") {
				t.Errorf("asked: %q", asked.String())
			}
			cfg, err := config.Load(configPath(t), r.root)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(cfg.Notifiers) == 1; got != c.written {
				t.Errorf("written = %v, want %v:\n%s", got, c.written, readConfig(t))
			}
			if c.written && strings.Contains(said, "was not changed") {
				t.Errorf("said the config was not changed after writing it:\n%s", said)
			}
			if !c.written && c.existing != "" && readConfig(t) != c.existing {
				t.Errorf("config.toml changed:\n%s", readConfig(t))
			}
		})
	}
}

// notifyRun runs notify-desktop on payload.
func notifyRun(t *testing.T, payload string, args ...string) (stderr string, code int) {
	t.Helper()
	var in io.Reader = strings.NewReader(payload)
	var out, errb bytes.Buffer
	code = cli.Main(append([]string{"notify-desktop"}, args...), in, &out, &errb, gitrepo.New)
	return errb.String(), code
}

const hostile = `-n "quoted" $(touch pwned) <b>&`

const hostilePayload = `{"event":{"kind":"parked"},"card":{"id":"01c","title":"-t","step":"s",` +
	`"status":"awaiting_human","reason":"gate","detail":"-n \"quoted\" $(touch pwned) <b>&"}}`

func TestNotifyDesktopRecordsText(t *testing.T) {
	argv := fakeProgram(t, "notify-send", "0")
	t.Cleanup(cli.SetGOOS("linux"))
	if errOut, code := notifyRun(t, hostilePayload); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	body := "01c\n-n \"quoted\" $(touch pwned) &lt;b&gt;&amp;\nberimbau ok 01c or berimbau back 01c \"reason\""
	if got, want := argv(), []string{"--", "berimbau: -t", body}; !slices.Equal(got, want) {
		t.Errorf("notify-send got %q, want %q", got, want)
	}

	fakeProgram(t, "notify-send", "1")
	if errOut, code := notifyRun(t, hostilePayload); code == 0 || !strings.Contains(errOut, "notify-send: exit status 1") {
		t.Errorf("a failed notify-send: exit %d, %q", code, errOut)
	}
	if errOut, code := notifyRun(t, "{"); code == 0 || !strings.Contains(errOut, "not JSON") {
		t.Errorf("bad JSON: exit %d, %q", code, errOut)
	}
	for _, args := range [][]string{{"x"}, {"--json"}} {
		if _, code := notifyRun(t, hostilePayload, args...); code == 0 {
			t.Errorf("notify-desktop %v was accepted", args)
		}
	}
}

func TestDesktopOsascriptArgs(t *testing.T) {
	argv := fakeProgram(t, "osascript", "0")
	t.Cleanup(cli.SetGOOS("darwin"))
	if errOut, code := notifyRun(t, hostilePayload); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	want := []string{"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run", "berimbau: -t",
		"01c\n" + hostile + "\nberimbau ok 01c or berimbau back 01c \"reason\""}
	if got := argv(); !slices.Equal(got, want) {
		t.Errorf("osascript got %q, want %q", got, want)
	}
}
