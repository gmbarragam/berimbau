package cli_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// brokenConfig is a machine config.toml that does not load: identity twice.
const brokenConfig = "identity = \"github:ana\"\nidentity = \"github:bob\"\n"

func machineConfigPath() string { return os.Getenv("BERIMBAU_CONFIG") }

func TestMachineConfigBadKeyIsReportedByStatusAll(t *testing.T) {
	r := activeBoard(t)
	ownConfig(t)
	write(t, machineConfigPath(), brokenConfig, 0o644)
	out := r.ok("status", "--all")
	line := out[strings.LastIndex(strings.TrimSuffix(out, "\n"), "\n")+1:]
	if !strings.HasPrefix(line, "machine (wip 0/?): error: ") || !strings.Contains(line, machineConfigPath()) ||
		!strings.Contains(line, "identity") {
		t.Fatalf("machine line %q in:\n%s", line, out)
	}
	var v struct {
		Machine struct {
			Used, WIP int
			Error     string
		}
	}
	if err := json.Unmarshal([]byte(r.ok("status", "--all", "--json")), &v); err != nil || v.Machine.Error == "" ||
		v.Machine.WIP != 0 || !strings.Contains(v.Machine.Error, machineConfigPath()) {
		t.Fatalf("%+v %v", v, err)
	}
}

// ownConfig gives the board a config of its own and removes the machine's, so the
// board still reads while the machine config is missing.
func ownConfig(t *testing.T) {
	t.Helper()
	own := filepath.Join(t.TempDir(), "own.toml")
	write(t, own, "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	reg := registry(t)
	reg.Boards[0].Config = own
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
}

func TestMachineConfigMissingKeepsWipOneSilently(t *testing.T) {
	r := activeBoard(t)
	ownConfig(t)
	if err := os.Remove(machineConfigPath()); err != nil {
		t.Fatal(err)
	}
	if out := r.ok("status", "--all"); !strings.HasSuffix(out, "machine (wip 0/1)\n") || strings.Contains(out, "error") {
		t.Fatalf("text:\n%s", out)
	}
	if out := r.ok("status", "--all", "--json"); strings.Contains(out, `"error"`) || !strings.Contains(out, `"wip": 1`) {
		t.Fatalf("json:\n%s", out)
	}
}

func TestMachineConfigThatIsADirectoryReportsAnError(t *testing.T) {
	r := activeBoard(t)
	ownConfig(t)
	dir := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BERIMBAU_CONFIG", dir)
	if out := r.ok("status", "--all"); !strings.Contains(out, "machine (wip 0/?): error: ") {
		t.Fatalf("out:\n%s", out)
	}
}

func TestBrokenMachineConfigWithBoardConfig(t *testing.T) {
	r := activeBoard(t)
	ownConfig(t)
	write(t, machineConfigPath(), brokenConfig, 0o644)
	if out := r.ok("status", "--all"); !strings.Contains(out, "machine (wip 0/?): error: ") {
		t.Fatalf("status --all:\n%s", out)
	}
	_, errOut, code := serve("--once")
	if code != 1 || !strings.Contains(errOut, machineConfigPath()) {
		t.Fatalf("serve --once: exit %d:\n%s", code, errOut)
	}
}

func TestServePassReportsBrokenMachineConfigAndLaunchesNothing(t *testing.T) {
	r := activeBoard(t)
	r.ok("take", newID(t, r, "ready card"))
	eventsOf := func() int {
		n := 0
		filepath.WalkDir(filepath.Join(r.root, ".berimbau", "store"), func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	ownConfig(t)
	before := eventsOf()
	write(t, machineConfigPath(), brokenConfig, 0o644)
	for pass := 1; pass <= 2; pass++ {
		_, errOut, code := serve("--once")
		if code != 1 || !strings.Contains(errOut, "berimbau serve: "+r.root+": ") || !strings.Contains(errOut, machineConfigPath()) ||
			!strings.Contains(errOut, "identity") {
			t.Fatalf("pass %d: exit %d:\n%s", pass, code, errOut)
		}
		if got := tickFile(t, r.root); !strings.HasPrefix(got, "error: ") {
			t.Fatalf("pass %d: serve-tick %q", pass, got)
		}
	}
	if n := eventsOf(); n != before {
		t.Fatalf("events %d, was %d", n, before)
	}
	entries, _ := os.ReadDir(filepath.Join(r.root, ".berimbau", "runs"))
	for _, e := range entries {
		if n := e.Name(); n != "serve-tick" && n != ".lock" && n != "cache" {
			t.Errorf("a run was started: %s", n)
		}
	}
}

func TestServeMissingMachineConfigLaunches(t *testing.T) {
	r := activeBoard(t)
	r.ok("take", newID(t, r, "ready card"))
	ownConfig(t)
	if err := os.Remove(machineConfigPath()); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := serve("--once")
	if code != 0 || strings.Contains(errOut, "error") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
}

func TestServiceStatusReportsBrokenMachineConfig(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	cfg := machineConfigPath()
	if out, _, code := service("status"); code != 0 || strings.Contains(out, "machine:") {
		t.Fatalf("good config: exit %d:\n%s", code, out)
	}
	if out, _, _ := service("status", "--json"); strings.Contains(out, "machine_error") {
		t.Fatalf("good config json:\n%s", out)
	}
	write(t, cfg, brokenConfig, 0o644)
	out, _, code := service("status")
	if code != 0 || !strings.Contains(out, "machine: error: ") || !strings.Contains(out, cfg) {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	jsonOut, _, code := service("status", "--json")
	var got struct{ Machine_error string }
	if err := json.Unmarshal([]byte(jsonOut), &got); code != 0 || err != nil || !strings.Contains(got.Machine_error, cfg) {
		t.Fatalf("exit %d, %v:\n%s", code, err, jsonOut)
	}
}

// aiMemoryConfig is a valid machine config with an ai-memory store and no [store] project:
// the project is chosen per board. The port is closed and the key file is a dummy.
func aiMemoryConfig(t *testing.T, extra string) {
	t.Helper()
	cfg := machineConfigPath()
	write(t, filepath.Join(filepath.Dir(cfg), "aim.key"), "aim_dummy\n", 0o600)
	write(t, cfg, "identity = \"github:ana\"\nmachine = \"laptop\"\nwip = 2\n"+extra+
		"[store]\nkind = \"ai-memory\"\nurl = \"http://127.0.0.1:1\"\nkey_file = \"aim.key\"\n", 0o644)
}

func TestStatusAllShowsWipOfAiMemoryMachineConfig(t *testing.T) {
	r := activeBoard(t)
	ownConfig(t)
	aiMemoryConfig(t, "")
	out := r.ok("status", "--all")
	if !strings.HasSuffix(out, "machine (wip 0/2)\n") || strings.Contains(out, "error") {
		t.Fatalf("text:\n%s", out)
	}
	var v struct {
		Machine struct {
			WIP   int
			Error string
		}
	}
	if err := json.Unmarshal([]byte(r.ok("status", "--all", "--json")), &v); err != nil || v.Machine.WIP != 2 || v.Machine.Error != "" {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestServiceStatusAcceptsAiMemoryMachineConfig(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	aiMemoryConfig(t, "")
	out, _, code := service("status")
	if code != 0 || strings.Contains(out, "must match") || strings.Contains(out, "error") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestBrokenAiMemoryMachineConfigStillReportsItsError(t *testing.T) {
	r := activeBoard(t)
	ownConfig(t)
	aiMemoryConfig(t, "identity = \"github:bob\"\n")
	out := r.ok("status", "--all")
	if !strings.Contains(out, "machine (wip 0/?): error: ") || !strings.Contains(out, "identity") {
		t.Fatalf("text:\n%s", out)
	}
}
