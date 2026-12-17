package contract_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
)

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

var host = map[string]string{
	"PATH": "/usr/bin:/bin", "HOME": "/home/me", "GH_TOKEN": "secret", "LANG": "C.UTF-8",
	"BERIMBAU_RUN_ID": "leaked", "BERIMBAU_CONFIG": "/home/me/.config/berimbau/config.toml", "TERM": "xterm",
}

func TestEnvAgent(t *testing.T) {
	got := contract.Env(contract.EnvInput{
		Project: "/p", CardID: "c1", Card: "/p/.berimbau/runs/c1/card.md", Step: "build",
		RunID: "r1", RunDir: "/p/.berimbau/runs/c1/r1", Attempt: 2, Resume: "t1",
		Approvals: "/a.json", Params: "/p.toml", IsolatedHome: true, Config: "/scratch/config.toml",
		Allow: []string{"LANG", "LANG", "MISSING", "BERIMBAU_RUN_ID", "BERIMBAU_CONFIG", "PATH"},
	}, lookupFrom(host))
	want := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/p/.berimbau/runs/c1/r1/home",
		"BERIMBAU_CONTRACT=1",
		"BERIMBAU_PROJECT=/p",
		"BERIMBAU_CARD_ID=c1",
		"BERIMBAU_CARD=/p/.berimbau/runs/c1/card.md",
		"BERIMBAU_STEP=build",
		"BERIMBAU_RUN_ID=r1",
		"BERIMBAU_RUN_DIR=/p/.berimbau/runs/c1/r1",
		"BERIMBAU_ATTEMPT=2",
		"BERIMBAU_RESUME=t1",
		"BERIMBAU_APPROVALS=/a.json",
		"BERIMBAU_PARAMS=/p.toml",
		"BERIMBAU_CONFIG=/scratch/config.toml",
		"LANG=C.UTF-8",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Env =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// BERIMBAU_STEER is set when the run has a steer directory, and Allow cannot bring in another.
func TestEnvSteer(t *testing.T) {
	outer := map[string]string{"BERIMBAU_STEER": "/outer/steer"}
	for _, tc := range []struct {
		steer string
		want  []string
	}{
		{"/r1/steer", []string{"BERIMBAU_STEER=/r1/steer"}},
		{"", nil},
	} {
		env := contract.Env(contract.EnvInput{Steer: tc.steer, Allow: []string{"BERIMBAU_STEER"}}, lookupFrom(outer))
		got := slices.DeleteFunc(env, func(kv string) bool { return !strings.HasPrefix(kv, "BERIMBAU_STEER=") })
		if !slices.Equal(got, tc.want) {
			t.Errorf("Steer %q: %v, want %v", tc.steer, got, tc.want)
		}
	}
}

func TestEnvCheckWithoutRun(t *testing.T) {
	got := contract.Env(contract.EnvInput{
		Project: "/p", CardID: "c1", Card: "/c.md", Step: "build", Feedback: "/f.txt",
		Approvals: "/a.json", Params: "/p.toml", JobDir: "/p/.berimbau/runs/c1/jobs/k/exit-0-0",
	}, lookupFrom(host))
	want := []string{
		"PATH=/usr/bin:/bin", "HOME=/home/me", "BERIMBAU_CONTRACT=1", "BERIMBAU_PROJECT=/p",
		"BERIMBAU_CARD_ID=c1", "BERIMBAU_CARD=/c.md", "BERIMBAU_STEP=build",
		"BERIMBAU_JOB_DIR=/p/.berimbau/runs/c1/jobs/k/exit-0-0", "BERIMBAU_FEEDBACK=/f.txt",
		"BERIMBAU_APPROVALS=/a.json", "BERIMBAU_PARAMS=/p.toml",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Env =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestExitClass(t *testing.T) {
	for _, tc := range []struct {
		e    contract.Exit
		want contract.Class
	}{
		{contract.Exit{Code: 0}, contract.ClassDone},
		{contract.Exit{Code: 75}, contract.ClassNotYet},
		{contract.Exit{Code: 76}, contract.ClassNeedsHuman},
		{contract.Exit{Code: 3}, contract.ClassFailed},
		{contract.Exit{Code: 127, Err: "exec"}, contract.ClassFailed},
		{contract.Exit{Code: 143, Signal: "term", TimedOut: true}, contract.ClassTimeout},
		{contract.Exit{Code: 0, Stopped: true}, contract.ClassStopped},
	} {
		if got := tc.e.Class(); got != tc.want {
			t.Errorf("%+v.Class() = %s, want %s", tc.e, got, tc.want)
		}
	}
}

func TestExitOfSignal(t *testing.T) {
	for _, tc := range []struct {
		sig  syscall.Signal
		code int
		name string
	}{{syscall.SIGTERM, 143, "term"}, {syscall.SIGKILL, 137, "kill"}, {syscall.SIGINT, 130, "int"}} {
		e := contract.ExitOf(syscall.WaitStatus(tc.sig))
		if e.Code != tc.code || e.Signal != tc.name || !event.SafeID(e.Signal) {
			t.Errorf("ExitOf(%v) = %+v, want %d %q", tc.sig, e, tc.code, tc.name)
		}
	}
	if e := contract.ExitOf(syscall.WaitStatus(3 << 8)); e.Code != 3 || e.Signal != "" {
		t.Errorf("ExitOf(exit 3) = %+v", e)
	}
}

func TestRunFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := contract.ReadExit(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadExit on an empty dir = %v, want ErrNotExist", err)
	}
	now := stamp.Of(time.Now().UTC())
	p := contract.Proc{Supervisor: event.ProcID{PID: 7, Start: "b:1"}, Agent: event.ProcID{PID: 8, Start: "b:2"}, StartedAt: now}
	if err := contract.CreateProc(dir, p); err != nil {
		t.Fatal(err)
	}
	if err := contract.CreateProc(dir, contract.Proc{}); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second CreateProc = %v, want ErrExist", err)
	}
	got, err := contract.ReadProc(dir)
	if err != nil || got != p || got.PGID() != 8 {
		t.Fatalf("ReadProc = %+v, %v", got, err)
	}
	e := contract.Exit{Code: 137, Signal: "kill", Killed: true, EndedAt: now}
	if err := contract.WriteExit(dir, e); err != nil {
		t.Fatal(err)
	}
	if got, err := contract.ReadExit(dir); err != nil || got != e {
		t.Fatalf("ReadExit = %+v, %v", got, err)
	}
	exitJSON := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, contract.ExitFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := exitJSON(); strings.Contains(got, "ended_mono") {
		t.Fatalf("a zero EndedMono is written: %s", got)
	}
	e.EndedMono = proc.Instant{Boot: "b", Nanos: 42}
	if err := contract.WriteExit(dir, e); err != nil {
		t.Fatal(err)
	}
	if got, err := contract.ReadExit(dir); err != nil || got != e || !strings.Contains(exitJSON(), `"ended_mono"`) {
		t.Fatalf("ReadExit = %+v, %v from %s", got, err, exitJSON())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestReadMeta(t *testing.T) {
	dir := t.TempDir()
	if m, err := contract.ReadMeta(dir); err != nil || !reflect.DeepEqual(m, contract.Meta{}) {
		t.Fatalf("missing meta.json = %+v, %v", m, err)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, contract.MetaFile), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"resume":"claude --resume x","resume_token":"t1","fingerprint":"abc","extra":1,
		"usage":{"tokens_in":10,"tokens_out":2,"cache_read":0,"cache_write":0,"cost":0.5,"model":"m"}}`)
	m, err := contract.ReadMeta(dir)
	if err != nil || m.Resume != "claude --resume x" || m.ResumeToken != "t1" || m.Fingerprint != "abc" ||
		m.Usage == nil || *m.Usage != (event.Usage{TokensIn: 10, TokensOut: 2, Cost: 0.5, Model: "m"}) {
		t.Fatalf("ReadMeta = %+v, %v", m, err)
	}
	write(`{"models":[{"model":"opus","tokens_in":7,"cost":0.25},{"model":"haiku"}],
		"text":{"summary":"S","decisions":"D","changes":"C","card":"TASK"}}`)
	m, err = contract.ReadMeta(dir)
	wantModels := []event.Usage{{Model: "opus", TokensIn: 7, Cost: 0.25}, {Model: "haiku"}}
	if err != nil || !slices.Equal(m.Models, wantModels) ||
		m.Text != (contract.MetaText{Summary: "S", Decisions: "D", Changes: "C", Card: "TASK"}) {
		t.Fatalf("ReadMeta with models and text = %+v, %v", m, err)
	}
	write(`{"resume_token":"` + strings.Repeat("x", contract.MaxMeta) + `"}`)
	if _, err := contract.ReadMeta(dir); err == nil {
		t.Fatal("meta.json over MaxMeta was read")
	}
	write(`{"resume_token":`)
	if _, err := contract.ReadMeta(dir); err == nil {
		t.Fatal("malformed meta.json was read")
	}
}

// ReadProgress returns progress.json only when it is a JSON object of at most
// MaxProgress bytes in a regular file; anything else is no progress, never an error.
func TestReadProgress(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, contract.ProgressFile)
	if p := contract.ReadProgress(dir); p != nil {
		t.Fatalf("missing progress.json = %q", p)
	}
	exact := `{"line":"` + strings.Repeat("x", contract.MaxProgress-11) + `"}`
	for _, tc := range []struct{ name, data, want string }{
		{"object", `{"line":"turn 3","turns":3}`, `{"line":"turn 3","turns":3}`},
		{"exactly MaxProgress", exact, exact},
		{"over MaxProgress", `{"line":"` + strings.Repeat("x", contract.MaxProgress-10) + `"}`, ""},
		{"torn", `{"line":"tu`, ""},
		{"array", `["line"]`, ""},
		{"string", `"turn 3"`, ""},
		{"null", `null`, ""},
		{"empty", ``, ""},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := contract.ReadProgress(dir); string(got) != tc.want || (tc.want == "") != (got == nil) {
			t.Errorf("%s: ReadProgress = %.40q, want %.40q", tc.name, got, tc.want)
		}
	}
	if len(exact) != contract.MaxProgress {
		t.Fatalf("the exact case is %d bytes", len(exact))
	}

	os.Remove(path)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if p := contract.ReadProgress(dir); p != nil {
		t.Fatalf("a FIFO progress.json = %q", p)
	}
	os.Remove(path)
	target := filepath.Join(dir, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"line":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if p := contract.ReadProgress(dir); p != nil {
		t.Fatalf("a symlinked progress.json = %q", p)
	}
}

// ReadUsage returns usage.json's models rows only when the file is a regular one of
// at most MaxUsage bytes shaped like {"models": [...]}; anything else is no usage.
func TestReadUsage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, contract.UsageFile)
	if u := contract.ReadUsage(dir); u != nil {
		t.Fatalf("missing usage.json = %+v", u)
	}
	row := event.Usage{Model: "haiku", TokensIn: 40, TokensOut: 10, CacheRead: 1, CacheWrite: 2, Cost: 0.003}
	for _, tc := range []struct {
		name, data string
		want       []event.Usage
	}{
		{"rows", `{"models":[{"model":"haiku","tokens_in":40,"tokens_out":10,"cache_read":1,"cache_write":2,"cost":0.003}]}`, []event.Usage{row}},
		{"no models", `{}`, nil},
		{"over MaxUsage", `{"models":[],"pad":"` + strings.Repeat("x", contract.MaxUsage) + `"}`, nil},
		{"torn", `{"models":[{"mod`, nil},
		{"wrong shape", `{"models":{"haiku":1}}`, nil},
		{"array", `[]`, nil},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := contract.ReadUsage(dir); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: ReadUsage = %+v, want %+v", tc.name, got, tc.want)
		}
	}
	os.Remove(path)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if u := contract.ReadUsage(dir); u != nil {
		t.Fatalf("a FIFO usage.json = %+v", u)
	}
}

func TestEnvTimeoutInWholeSeconds(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		want    string // "" = unset
	}{{0, ""}, {90 * time.Second, "90"}, {1500 * time.Millisecond, "1"}, {300 * time.Millisecond, "1"}, {30 * time.Minute, "1800"}} {
		var got string
		for _, kv := range contract.Env(contract.EnvInput{Timeout: tc.timeout}, lookupFrom(host)) {
			if v, ok := strings.CutPrefix(kv, "BERIMBAU_TIMEOUT="); ok {
				got = v
			}
		}
		if got != tc.want {
			t.Errorf("Timeout %s: BERIMBAU_TIMEOUT=%q, want %q", tc.timeout, got, tc.want)
		}
	}
}
