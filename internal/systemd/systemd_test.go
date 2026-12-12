package systemd_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/systemd"
)

// fake puts a systemctl first on PATH that logs its arguments, one call a line, and
// answers is-active with $FAKE_ACTIVE (exit $FAKE_ACTIVE_CODE) and show with $FAKE_PID.
// A verb equal to $FAKE_FAIL prints $FAKE_STDERR on stderr only and exits
// $FAKE_FAIL_CODE (default 1).
// It returns the log's path, sets XDG_CONFIG_HOME and HOME to temp directories and
// works in a temp directory, so no path the package computes, right or wrong, reaches
// the person's real user units (a mutant that skipped XDG_CONFIG_HOME rewrote the real
// berimbau.service on 2026-12-09) or the checkout.
func fake(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"[ -n \"$FAKE_FAIL\" ] && [ \"$2\" = \"$FAKE_FAIL\" ] && { echo \"$FAKE_STDERR\" >&2; exit \"${FAKE_FAIL_CODE:-1}\"; }\n" +
		"case \"$2\" in\n" +
		"is-active) echo \"${FAKE_ACTIVE:-inactive}\"; exit \"${FAKE_ACTIVE_CODE:-0}\";;\n" +
		"show) echo \"${FAKE_PID:-0}\";;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	data, _ := os.ReadFile(log)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func unit(path string) systemd.Unit {
	return systemd.Unit{Name: systemd.UnitName, Description: "d", Exec: "/bin/berimbau", Args: []string{"serve"}, Path: path}
}

func noHome(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")
}

func TestRender(t *testing.T) {
	spaced := unit("/a")
	spaced.Exec = "/my dir/berimbau"
	desc := unit("/a")
	desc.Description = "a\nb"
	args := unit("/a")
	args.Args = []string{"x\ny"}
	for _, tc := range []struct {
		name    string
		u       systemd.Unit
		want    []string
		wantErr bool
	}{
		{"path", unit("/a:/b c"), []string{`Environment="PATH=/a:/b c"`, "Restart=on-failure", "ExecStart=/bin/berimbau serve\n",
			"WantedBy=default.target", "RestartSec=10"}, false},
		{"escapes", unit(`/a%b:"q"`), []string{`Environment="PATH=/a%%b:\"q\""`}, false},
		{"quotes", spaced, []string{`ExecStart="/my dir/berimbau" serve`}, false},
		{"path newline", unit("/a\n/b"), nil, true},
		{"description newline", desc, nil, true},
		{"args newline", args, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.u.Render()
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr && out != "" {
				t.Errorf("text with an error: %q", out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q in:\n%s", w, out)
				}
			}
		})
	}
}

// TestRenderKeepsRunsAlive guards 8b1b999: KillMode=process, so a stop leaves runs alive.
func TestRenderKeepsRunsAlive(t *testing.T) {
	out, err := unit("/a").Render()
	if err != nil {
		t.Fatal(err)
	}
	svc, inst := strings.Index(out, "[Service]"), strings.Index(out, "[Install]")
	k := strings.Index(out, "KillMode=process\n")
	if k < svc || k > inst || svc < 0 {
		t.Errorf("KillMode=process not in [Service]:\n%s", out)
	}
	if strings.Contains(out, "KillMode=control-group") {
		t.Errorf("control-group kill mode in:\n%s", out)
	}
}

// TestInstallRewritesOldUnit guards 8b1b999: a unit file from before KillMode=process
// is rewritten and the running service restarted.
func TestInstallRewritesOldUnit(t *testing.T) {
	log := fake(t)
	t.Setenv("FAKE_ACTIVE", "active")
	u := unit("/x")
	out, _ := u.Render()
	old := strings.Replace(out, "KillMode=process\n", "", 1)
	dir, _ := systemd.Dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "berimbau.service")
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := systemd.Install(context.Background(), u)
	if err != nil || !changed {
		t.Fatalf("got %v, %v", changed, err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "KillMode=process") {
		t.Fatalf("unit not rewritten:\n%s", data)
	}
	got := strings.Join(calls(t, log), "\n")
	r, d := strings.Index(got, "--user restart berimbau.service"), strings.Index(got, "--user daemon-reload")
	if d < 0 || r < d {
		t.Fatalf("want daemon-reload then restart:\n%s", got)
	}
}

func TestInstallCalls(t *testing.T) {
	reload, enable := "--user daemon-reload", "--user enable --now berimbau.service"
	active, restart := "--user is-active berimbau.service", "--user restart berimbau.service"
	for _, tc := range []struct {
		name        string
		second      string
		active      string
		wantChanged bool
		want        []string
	}{
		{"same unit twice is stable", "/x:/y", "active", false, []string{reload, enable, reload, enable}},
		{"changed while active restarts", "/other", "active", true, []string{reload, enable, reload, active, enable, restart}},
		{"changed while inactive does not", "/other", "inactive", true, []string{reload, enable, reload, active, enable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := fake(t)
			t.Setenv("FAKE_ACTIVE", tc.active)
			changed, err := systemd.Install(context.Background(), unit("/x:/y"))
			if err != nil || !changed {
				t.Fatalf("first install: %v, %v", changed, err)
			}
			dir, _ := systemd.Dir()
			data, err := os.ReadFile(filepath.Join(dir, "berimbau.service"))
			if err != nil || !strings.Contains(string(data), `Environment="PATH=/x:/y"`) {
				t.Fatalf("unit: %v\n%s", err, data)
			}
			changed, err = systemd.Install(context.Background(), unit(tc.second))
			if err != nil || changed != tc.wantChanged {
				t.Fatalf("second install: %v, %v", changed, err)
			}
			if got := calls(t, log); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("calls %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInstallFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fail        string // the verb systemctl fails
		prepare     func(t *testing.T) systemd.Unit
		wantChanged bool
	}{
		{"daemon-reload fails", "daemon-reload", func(t *testing.T) systemd.Unit { return unit("/x") }, true},
		{"enable fails", "enable", func(t *testing.T) systemd.Unit { return unit("/x") }, true},
		{"restart fails", "restart", func(t *testing.T) systemd.Unit {
			installFirst(t)
			t.Setenv("FAKE_ACTIVE", "active")
			return unit("/other")
		}, true},
		{"is-active prints nothing", "is-active", func(t *testing.T) systemd.Unit {
			installFirst(t)
			return unit("/other")
		}, true},
		{"unit path is a directory", "", func(t *testing.T) systemd.Unit {
			p, _ := systemd.UnitPath(systemd.UnitName)
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			return unit("/x")
		}, false},
		{"render fails", "", func(t *testing.T) systemd.Unit { return unit("/a\nb") }, false},
		{"no home", "", func(t *testing.T) systemd.Unit { noHome(t); return unit("/x") }, false},
		{"unit dir cannot be made", "", func(t *testing.T) systemd.Unit {
			// A dangling symlink as the unit's parent: the read says not-exist, MkdirAll fails.
			dir, _ := systemd.Dir()
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "nowhere", "x"), filepath.Join(dir, "sub")); err != nil {
				t.Fatal(err)
			}
			u := unit("/x")
			u.Name = "sub/x.service"
			return u
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake(t)
			u := tc.prepare(t)
			if tc.fail != "" {
				t.Setenv("FAKE_FAIL", tc.fail)
			}
			changed, err := systemd.Install(context.Background(), u)
			if err == nil || changed != tc.wantChanged {
				t.Fatalf("got %v, %v; want an error and changed=%v", changed, err, tc.wantChanged)
			}
		})
	}
}

func installFirst(t *testing.T) {
	t.Helper()
	if _, err := systemd.Install(context.Background(), unit("/x")); err != nil {
		t.Fatal(err)
	}
}

func TestRestart(t *testing.T) {
	log := fake(t)
	ctx := context.Background()
	if err := systemd.Restart(ctx, systemd.UnitName); err != nil {
		t.Fatal(err)
	}
	if got, want := calls(t, log), []string{"--user restart berimbau.service"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	t.Setenv("FAKE_FAIL", "restart")
	t.Setenv("FAKE_FAIL_CODE", "6")
	t.Setenv("FAKE_STDERR", "Failed to connect to bus")
	if err := systemd.Restart(ctx, systemd.UnitName); err == nil || !strings.Contains(err.Error(), "exit 6): Failed to connect to bus") {
		t.Errorf("a failing restart: %v", err)
	}
	if got, want := systemd.RestartCommand(systemd.UnitName), "systemctl --user restart berimbau.service"; got != want {
		t.Errorf("RestartCommand = %q, want %q", got, want)
	}
}

func TestDirResolution(t *testing.T) {
	t.Run("xdg", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/xdg")
		t.Setenv("HOME", "/h")
		if d, err := systemd.Dir(); err != nil || d != "/xdg/systemd/user" {
			t.Fatalf("got %q, %v", d, err)
		}
		if p, err := systemd.UnitPath("u.service"); err != nil || p != "/xdg/systemd/user/u.service" {
			t.Fatalf("got %q, %v", p, err)
		}
	})
	t.Run("home", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("HOME", "/h")
		if d, err := systemd.Dir(); err != nil || d != "/h/.config/systemd/user" {
			t.Fatalf("got %q, %v", d, err)
		}
	})
	t.Run("neither", func(t *testing.T) {
		fake(t)
		noHome(t)
		if d, err := systemd.Dir(); err == nil || d != "" {
			t.Errorf("Dir: %q, %v", d, err)
		}
		if p, err := systemd.UnitPath("u"); err == nil || p != "" {
			t.Errorf("UnitPath: %q, %v", p, err)
		}
		if ok, err := systemd.Installed("u"); err == nil || ok {
			t.Errorf("Installed: %v, %v", ok, err)
		}
		// The message must be the home error itself, not a later write to an empty path.
		if changed, err := systemd.Install(context.Background(), unit("/x")); err == nil || changed || !strings.Contains(err.Error(), "HOME") {
			t.Errorf("Install: %v, %v", changed, err)
		}
	})
}

func TestInstalled(t *testing.T) {
	fake(t)
	if ok, err := systemd.Installed(systemd.UnitName); err != nil || ok {
		t.Fatalf("before install: %v, %v", ok, err)
	}
	installFirst(t)
	if ok, err := systemd.Installed(systemd.UnitName); err != nil || !ok {
		t.Fatalf("after install: %v, %v", ok, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", file) // a path under a regular file: ENOTDIR, not not-exist
	if ok, err := systemd.Installed(systemd.UnitName); err == nil || ok {
		t.Fatalf("under a file: %v, %v", ok, err)
	}
}

func TestUninstall(t *testing.T) {
	log := fake(t)
	if err := systemd.Uninstall(context.Background(), systemd.UnitName); err != nil {
		t.Fatal(err)
	}
	installFirst(t)
	dir, _ := systemd.Dir()
	if err := systemd.Uninstall(context.Background(), systemd.UnitName); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "berimbau.service")); err == nil {
		t.Fatal("unit file is still there")
	}
	if got := strings.Join(calls(t, log), "\n"); !strings.Contains(got, "--user disable --now berimbau.service") {
		t.Fatalf("no disable:\n%s", got)
	}
}

func TestUninstallFailures(t *testing.T) {
	fake(t)
	t.Run("daemon-reload fails", func(t *testing.T) {
		t.Setenv("FAKE_FAIL", "daemon-reload")
		t.Setenv("FAKE_FAIL_CODE", "7")
		err := systemd.Uninstall(context.Background(), systemd.UnitName)
		if err == nil || !strings.Contains(err.Error(), "exit 7") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("no home", func(t *testing.T) {
		noHome(t)
		if err := systemd.Uninstall(context.Background(), systemd.UnitName); err == nil {
			t.Fatal("no error")
		}
	})
}

// TestNoSystemctl: with no systemctl on PATH every entry point says so.
func TestNoSystemctl(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))
	t.Setenv("PATH", "")
	ctx := context.Background()
	for name, f := range map[string]func() error{
		"Run":       func() error { _, _, err := systemd.Systemctl{}.Run(ctx, "is-active", "x"); return err },
		"Active":    func() error { _, err := systemd.Active(ctx, "x"); return err },
		"MainPID":   func() error { _, err := systemd.MainPID(ctx, "x"); return err },
		"Uninstall": func() error { return systemd.Uninstall(ctx, "x") },
		"Install":   func() error { _, err := systemd.Install(ctx, unit("/x")); return err },
	} {
		if err := f(); err == nil || !strings.Contains(err.Error(), "systemctl is not on PATH") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestRun(t *testing.T) {
	fake(t)
	t.Setenv("FAKE_FAIL", "is-active")
	t.Setenv("FAKE_FAIL_CODE", "3")
	out, code, err := systemd.Systemctl{}.Run(context.Background(), "is-active", "x")
	if err != nil || code != 3 || out != "" {
		t.Fatalf("got %q, %d, %v", out, code, err)
	}
}

func TestActive(t *testing.T) {
	fake(t)
	ctx := context.Background()
	t.Setenv("FAKE_ACTIVE", "inactive")
	t.Setenv("FAKE_ACTIVE_CODE", "3")
	if s, err := systemd.Active(ctx, systemd.UnitName); err != nil || s != "inactive" {
		t.Fatalf("got %q, %v", s, err)
	}
	t.Setenv("FAKE_ACTIVE", "active")
	t.Setenv("FAKE_ACTIVE_CODE", "0")
	if s, err := systemd.Active(ctx, systemd.UnitName); err != nil || s != "active" {
		t.Fatalf("got %q, %v", s, err)
	}
	t.Setenv("FAKE_FAIL", "is-active")
	t.Setenv("FAKE_FAIL_CODE", "4")
	_, err := systemd.Active(ctx, systemd.UnitName)
	if err == nil || !strings.Contains(err.Error(), "printed nothing") || !strings.Contains(err.Error(), "exit 4") {
		t.Fatalf("got %v", err)
	}
}

func TestMainPID(t *testing.T) {
	fake(t)
	ctx := context.Background()
	t.Setenv("FAKE_PID", "4242")
	if pid, err := systemd.MainPID(ctx, systemd.UnitName); err != nil || pid != 4242 {
		t.Fatalf("got %d, %v", pid, err)
	}
	t.Setenv("FAKE_PID", "0") // a unit with no process
	if pid, err := systemd.MainPID(ctx, systemd.UnitName); err != nil || pid != 0 {
		t.Fatalf("got %d, %v", pid, err)
	}
	t.Setenv("FAKE_PID", "abc")
	if _, err := systemd.MainPID(ctx, systemd.UnitName); err == nil || !strings.Contains(err.Error(), "MainPID") {
		t.Fatalf("got %v", err)
	}
	t.Setenv("FAKE_FAIL", "show")
	t.Setenv("FAKE_FAIL_CODE", "5")
	if _, err := systemd.MainPID(ctx, systemd.UnitName); err == nil || !strings.Contains(err.Error(), "exit 5") {
		t.Fatalf("got %v", err)
	}
}

// TestOnlySystemdRunsSystemctl guards a contract the mutation operators cannot express:
// the package boundary. No other non-test code names systemctl or a unit file in a
// string literal; internal/systemd is the one place that runs it or writes a unit.
func TestOnlySystemdRunsSystemctl(t *testing.T) {
	var found []string
	for _, top := range []string{filepath.Join(pkgDir, "../../internal"), filepath.Join(pkgDir, "../../cmd")} {
		err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "systemd" || d.IsDir() || !strings.HasSuffix(path, ".go") ||
				strings.HasSuffix(path, "_test.go") {
				if d.IsDir() && d.Name() == "systemd" {
					return filepath.SkipDir
				}
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING &&
					(strings.Contains(lit.Value, "systemctl") || strings.Contains(lit.Value, ".service")) {
					found = append(found, path+": "+lit.Value)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) > 0 {
		t.Errorf("only internal/systemd runs systemctl or writes a unit; found:\n%s", strings.Join(found, "\n"))
	}
}
