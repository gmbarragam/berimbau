package cli_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/flow"
)

func TestServeFetchInterval(t *testing.T) {
	start := time.Now()
	at := start
	due := cli.FetchDue(func() time.Time { return at })
	for _, step := range []struct {
		after time.Duration
		board string
		want  bool
	}{
		{0, "/a", true},
		{4*time.Minute + 59*time.Second, "/a", false},
		{4*time.Minute + 59*time.Second, "/b", true}, // each board on its own
		{5 * time.Minute, "/a", true},
		{5 * time.Minute, "/b", false},
	} {
		at = start.Add(step.after)
		if got := due(step.board); got != step.want {
			t.Errorf("after %s, %s: due = %v, want %v", step.after, step.board, got, step.want)
		}
	}
}

// served is one `serve --once` over p, registered, with p's fake checkout.
func (p *project) served() (stderr string, code int) {
	p.t.Helper()
	reg := registry(p.t)
	reg.Add(p.root)
	if err := reg.Save(); err != nil {
		p.t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code = cli.Main([]string{"serve", "--once"}, strings.NewReader(""), &out, &errb, func(string) flow.Repo { return p.fake })
	return errb.String(), code
}

func TestServeFetchFailureDoesNotFailPass(t *testing.T) {
	if !isolate(t) {
		return
	}
	p := newProject(t, gateOnly, nil)
	p.run("update", "--yes")
	p.fake.Fail("Fetch", errors.New("the remote is gone"))
	errOut, code := p.served()
	if code != 0 || !strings.Contains(errOut, "warning: fetch: the remote is gone") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	if got := tickFile(t, p.root); got != "ok\n" {
		t.Fatalf("serve-tick %q", got)
	}
	out, _, code := p.run("status")
	if code != 0 || !strings.Contains(out, "fetch of origin/main fails; none has worked yet\n") || strings.Contains(out, "gone") {
		t.Fatalf("status: exit %d:\n%s", code, out)
	}
}

func TestInteractiveInboxFlowBehindRow(t *testing.T) {
	if !isolate(t) {
		return
	}
	p := newProject(t, gateOnly, nil)
	p.run("update", "--yes")
	p.fake.Push(gateOnly + "\n# changed\n")
	if errOut, code := p.served(); code != 0 {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	const line = "flow behind origin/main: 1 commit changes .berimbau/; run berimbau update"
	list := screens(p.inbox("q"))[0]
	if !strings.Contains(list, "flow_behind") || !strings.Contains(list, line) || strings.Contains(list, "stop") {
		t.Fatalf("list:\n%s", list)
	}
	detail := lastScreen(p.inbox("\r"))
	if !strings.Contains(detail, "flow_behind: "+line) || strings.Contains(detail, "events:") {
		t.Fatalf("detail:\n%s", detail)
	}
	for _, key := range []string{"a", "r", "t", "s", "o"} {
		if got := lastScreen(p.inbox("\r", key)); !strings.Contains(got, key+" is not available here") {
			t.Errorf("%s:\n%s", key, got)
		}
	}
	out, _, code := p.run("status", "--json")
	if code != 0 || !strings.Contains(out, `"flow_behind": {`) || !strings.Contains(out, `"commits": 1`) {
		t.Fatalf("status --json: exit %d:\n%s", code, out)
	}
	if _, errOut, code := p.run("ok"); code == 0 || !strings.Contains(errOut, "nothing waits for you") {
		t.Fatalf("ok: exit %d:\n%s", code, errOut)
	}
}
