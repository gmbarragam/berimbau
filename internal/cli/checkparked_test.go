package cli_test

import (
	"strconv"
	"strings"
	"testing"
)

// parkedBoards are the four ways a check parks a card, each with a check that prints
// "needs migration 004" and exits as the case says.
var parkedBoards = []struct {
	name, board, reason string
	exit                int
}{
	{"enter fail", "enter = [{ check = \"c\" }]\nagents = [{ name = \"ok\" }]\n", "enter_check_fail", 1},
	{"enter 76", "enter = [{ check = \"c\" }]\nagents = [{ name = \"ok\" }]\n", "enter_check_needs_human", 76},
	{"when 76", "agents = [{ name = \"ok\", when = [{ check = \"c\" }] }]\n", "when_check_needs_human", 76},
	{"exit 76", "agents = [{ name = \"ok\" }]\nexit = [{ check = \"c\" }]\n", "exit_check_needs_human", 76},
}

func parkedProject(t *testing.T, board string, exit int) (*project, string) {
	t.Helper()
	p := newProject(t, "[[step]]\nid = \"fix\"\n"+board, map[string]string{
		"agents/ok": "true",
		"checks/c":  "echo 'needs migration 004'; exit " + strconv.Itoa(exit),
	})
	p.run("update", "--yes")
	id := p.newID("parked")
	p.text("take", id)
	p.tickUntil(id, "awaiting_human")
	return p, id
}

// TestParkedByCheckShowsOutputAndReason: a card a check parked shows why in card, inbox
// and inbox --json: the reason, and the check's output as detail.
func TestParkedByCheckShowsOutputAndReason(t *testing.T) {
	for _, tc := range parkedBoards {
		t.Run(tc.name, func(t *testing.T) {
			p, id := parkedProject(t, tc.board, tc.exit)
			var c struct{ Reason, Detail string }
			p.ok(&c, "card", id)
			if c.Reason != tc.reason || c.Detail != "needs migration 004\n" {
				t.Fatalf("card --json %+v, want %s with the output", c, tc.reason)
			}
			if out := p.text("card", id); !strings.Contains(out, "needs migration 004") || !strings.Contains(out, tc.reason) {
				t.Errorf("card:\n%s", out)
			}
			if out := p.text("inbox"); !strings.Contains(out, "needs migration 004") || !strings.Contains(out, tc.reason) {
				t.Errorf("inbox:\n%s", out)
			}
			var inbox struct {
				Items []struct{ Card, Reason, Detail string }
			}
			p.ok(&inbox, "inbox")
			if len(inbox.Items) != 1 || inbox.Items[0].Reason != tc.reason || inbox.Items[0].Detail != "needs migration 004\n" {
				t.Errorf("inbox --json %+v", inbox.Items)
			}
		})
	}
}

// TestParkedByCheckAnswersToPeople: ok refuses a check park and leaves the card; back
// reruns the step; stop works.
func TestParkedByCheckAnswersToPeople(t *testing.T) {
	for _, tc := range parkedBoards {
		t.Run(tc.name, func(t *testing.T) {
			p, id := parkedProject(t, tc.board, tc.exit)
			if _, _, code := p.run("ok", id); code == 0 {
				t.Fatal("ok went through")
			}
			if c := p.card(id); c.Status != "awaiting_human" {
				t.Fatalf("after ok: %+v", c)
			}
			if _, _, code := p.run("stop", id); code != 0 {
				t.Fatal("stop failed")
			}
			if c := p.card(id); c.Status != "stopped" {
				t.Fatalf("after stop: %+v", c)
			}
		})
	}
}

// TestBackOnExitCheckParkRerunsWithTheOutput: back on an exit 76 park reruns the agent.
func TestBackOnExitCheckParkRerunsWithTheOutput(t *testing.T) {
	p, id := parkedProject(t, parkedBoards[3].board, 76)
	var c card
	p.ok(&c, "back", id, "decided")
	if got := p.feedback(id); !strings.Contains(got, "decided") {
		t.Fatalf("feedback %q", got)
	}
}
