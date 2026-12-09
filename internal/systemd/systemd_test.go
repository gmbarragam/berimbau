package systemd_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/systemd"
)

// fake puts a systemctl first on PATH that logs its arguments, one call a line, and
// answers is-active with $FAKE_ACTIVE (exit $FAKE_ACTIVE_CODE) and show with $FAKE_PID.
// It returns the log's path and sets XDG_CONFIG_HOME to a temp directory.
func fake(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"case \"$2\" in\n" +
		"is-active) echo \"${FAKE_ACTIVE:-inactive}\"; exit \"${FAKE_ACTIVE_CODE:-0}\";;\n" +
		"show) echo \"${FAKE_PID:-0}\";;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))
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

func TestRenderSetsPATH(t *testing.T) {
	out, err := unit("/a:/b c").Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`Environment="PATH=/a:/b c"`, "Restart=on-failure", "ExecStart=/bin/berimbau serve\n",
		"WantedBy=default.target", "RestartSec=10"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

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

func TestRenderEscapes(t *testing.T) {
	out, err := unit(`/a%b:"q"`).Render()
	if err != nil || !strings.Contains(out, `Environment="PATH=/a%%b:\"q\""`) {
		t.Fatalf("got %v:\n%s", err, out)
	}
	if _, err := unit("/a\n/b").Render(); err == nil {
		t.Fatal("a PATH with a newline was accepted")
	}
	u := unit("/a")
	u.Exec = "/my dir/berimbau"
	out, err = u.Render()
	if err != nil || !strings.Contains(out, `ExecStart="/my dir/berimbau" serve`) {
		t.Fatalf("got %v:\n%s", err, out)
	}
}

func TestInstallWritesPATH(t *testing.T) {
	log := fake(t)
	changed, err := systemd.Install(context.Background(), unit("/x:/y"))
	if err != nil || !changed {
		t.Fatalf("got %v, %v", changed, err)
	}
	dir, _ := systemd.Dir()
	data, err := os.ReadFile(filepath.Join(dir, "berimbau.service"))
	if err != nil || !strings.Contains(string(data), `Environment="PATH=/x:/y"`) {
		t.Fatalf("unit: %v\n%s", err, data)
	}
	got := calls(t, log)
	if len(got) != 2 || got[0] != "--user daemon-reload" || got[1] != "--user enable --now berimbau.service" {
		t.Fatalf("calls %q", got)
	}
}

func TestInstallTwiceIsStable(t *testing.T) {
	log := fake(t)
	t.Setenv("FAKE_ACTIVE", "active")
	systemd.Install(context.Background(), unit("/x"))
	changed, err := systemd.Install(context.Background(), unit("/x"))
	if err != nil || changed {
		t.Fatalf("got %v, %v", changed, err)
	}
	for _, c := range calls(t, log) {
		if strings.Contains(c, "restart") {
			t.Fatalf("restarted: %q", calls(t, log))
		}
	}
}

func TestInstallChangedWhileActiveRestarts(t *testing.T) {
	log := fake(t)
	t.Setenv("FAKE_ACTIVE", "active")
	systemd.Install(context.Background(), unit("/x"))
	changed, err := systemd.Install(context.Background(), unit("/other"))
	if err != nil || !changed {
		t.Fatalf("got %v, %v", changed, err)
	}
	got := strings.Join(calls(t, log), "\n")
	if !strings.Contains(got, "--user restart berimbau.service") {
		t.Fatalf("no restart:\n%s", got)
	}
}

func TestUninstallMissing(t *testing.T) {
	log := fake(t)
	if err := systemd.Uninstall(context.Background(), systemd.UnitName); err != nil {
		t.Fatal(err)
	}
	systemd.Install(context.Background(), unit("/x"))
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

func TestActiveReadsStdout(t *testing.T) {
	fake(t)
	t.Setenv("FAKE_ACTIVE", "inactive")
	t.Setenv("FAKE_ACTIVE_CODE", "3")
	if s, err := systemd.Active(context.Background(), systemd.UnitName); err != nil || s != "inactive" {
		t.Fatalf("got %q, %v", s, err)
	}
	t.Setenv("FAKE_ACTIVE", "active")
	t.Setenv("FAKE_ACTIVE_CODE", "0")
	if s, err := systemd.Active(context.Background(), systemd.UnitName); err != nil || s != "active" {
		t.Fatalf("got %q, %v", s, err)
	}
}

func TestMainPID(t *testing.T) {
	fake(t)
	t.Setenv("FAKE_PID", "4242")
	if pid, err := systemd.MainPID(context.Background(), systemd.UnitName); err != nil || pid != 4242 {
		t.Fatalf("got %d, %v", pid, err)
	}
}

// TestOnlySystemdRunsSystemctl: no other non-test code names systemctl or a unit file
// in a string literal; internal/systemd is the one place that runs it or writes a unit.
func TestOnlySystemdRunsSystemctl(t *testing.T) {
	var found []string
	for _, top := range []string{"../../internal", "../../cmd"} {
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

func TestNoSystemctl(t *testing.T) {
	t.Setenv("PATH", "")
	_, _, err := systemd.Systemctl{}.Run(context.Background(), "is-active", "x")
	if err == nil || !strings.Contains(err.Error(), "systemctl") {
		t.Fatalf("got %v", err)
	}
}
