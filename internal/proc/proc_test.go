package proc_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/proc"
)

type fakeProc struct {
	token string
	alive bool
}

type fake struct {
	procs  map[int]fakeProc
	groups map[int]bool
	sent   []int
}

func (f *fake) Token(pid int) (string, bool) { p := f.procs[pid]; return p.token, p.alive }
func (f *fake) GroupAlive(pgid int) bool     { return f.groups[pgid] }
func (f *fake) SignalGroup(pgid int, _ syscall.Signal) error {
	f.sent = append(f.sent, pgid)
	return nil
}

func TestAliveNeedsTheSameToken(t *testing.T) {
	f := &fake{procs: map[int]fakeProc{100: {"boot:200", true}, 101: {"boot:300", false}}}
	for _, tc := range []struct {
		id   event.ProcID
		want bool
	}{
		{event.ProcID{PID: 100, Start: "boot:200"}, true},
		{event.ProcID{PID: 100, Start: "boot:199"}, false},
		{event.ProcID{PID: 100, Start: ""}, false},
		{event.ProcID{PID: 101, Start: "boot:300"}, false},
		{event.ProcID{PID: 102, Start: "boot:1"}, false},
	} {
		if got := proc.Alive(f, tc.id); got != tc.want {
			t.Errorf("Alive(%+v) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestKillGroupGuard(t *testing.T) {
	leader := event.ProcID{PID: 500, Start: "boot:42"}
	for _, tc := range []struct {
		name   string
		procs  map[int]fakeProc
		group  bool
		leader event.ProcID
		sent   bool
	}{
		{"leader alive", map[int]fakeProc{500: {"boot:42", true}}, true, leader, true},
		{"leader a zombie", map[int]fakeProc{500: {"boot:42", false}}, true, leader, true},
		{"only remnants left", nil, true, leader, true},
		{"pid reused by another process", map[int]fakeProc{500: {"boot:77", true}}, true, leader, false},
		{"pid reused by a zombie", map[int]fakeProc{500: {"boot:77", false}}, true, leader, false},
		{"group gone", nil, false, leader, false},
		{"no agent", nil, true, event.ProcID{}, false},
		{"pgid 1", nil, true, event.ProcID{PID: 1, Start: "boot:1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{procs: tc.procs, groups: map[int]bool{tc.leader.PID: tc.group}}
			sent, err := proc.KillGroup(f, tc.leader, syscall.SIGKILL)
			if err != nil || sent != tc.sent || (len(f.sent) > 0) != tc.sent {
				t.Fatalf("KillGroup = %v, %v (signalled %v), want sent %v", sent, err, f.sent, tc.sent)
			}
		})
	}
}

func TestOSRefusesOwnAndEveryGroup(t *testing.T) {
	for _, pgid := range []int{0, 1, -1} {
		if err := (proc.OS{}).SignalGroup(pgid, 0); err == nil {
			t.Errorf("SignalGroup(%d) = nil, want a refusal", pgid)
		}
	}
}

var tokenShape = regexp.MustCompile(`^[^:]+:[0-9.]+$`)

func TestRealTokenTracksOneProcess(t *testing.T) {
	name := filepath.Join(t.TempDir(), "a) (b c) d")
	if err := os.Symlink("/bin/sleep", name); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(name, "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	var sys proc.OS
	tok, alive := sys.Token(pid)
	if !alive || !tokenShape.MatchString(tok) {
		t.Fatalf("Token(%d) = %q, %v", pid, tok, alive)
	}
	if again, _ := sys.Token(pid); again != tok {
		t.Fatalf("token changed: %q then %q", tok, again)
	}
	id := event.ProcID{PID: pid, Start: tok}
	if !proc.Alive(sys, id) || !sys.GroupAlive(pid) {
		t.Fatal("a running process is not alive")
	}
	if self := proc.Self(); self.PID != os.Getpid() || self == id || !proc.Alive(sys, self) {
		t.Fatalf("Self() = %+v", self)
	}

	sent, err := proc.KillGroup(sys, id, syscall.SIGKILL)
	if !sent || err != nil {
		t.Fatalf("KillGroup = %v, %v", sent, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for proc.Alive(sys, id) {
		if time.Now().After(deadline) {
			t.Fatal("still alive after KILL")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if zombie, alive := sys.Token(pid); alive || zombie != tok {
		t.Fatalf("unreaped Token = %q, %v; want the same token, not alive", zombie, alive)
	}
	cmd.Wait()
	if gone, alive := sys.Token(pid); alive || gone != "" {
		t.Fatalf("reaped Token = %q, %v", gone, alive)
	}
	if sys.GroupAlive(pid) {
		t.Fatal("group alive after reap")
	}
}
