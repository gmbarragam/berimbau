package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/cli"
	"berimbau/internal/config"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/ids"
	"berimbau/internal/proc"
	"berimbau/internal/store/filestore"
	"berimbau/internal/testenv"
)

// TestMain makes the test binary the `berimbau __run` supervisor that tick launches.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "__run" {
		os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, nil))
	}
	code := m.Run()
	testenv.RemoveState()
	os.Exit(code)
}

// project is a temp project the test runs berimbau in, in-process, with a fake git
// checkout. Tests that use one cannot run in parallel: it is the working directory.
type project struct {
	t    *testing.T
	root string
	fake *flowtest.Fake
	in   io.Reader
}

func newProject(t *testing.T, board string, scripts map[string]string) *project {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), board, 0o644)
	for name, body := range scripts {
		write(t, filepath.Join(root, ".berimbau", name), "#!/bin/sh\n"+body+"\n", 0o755)
	}
	write(t, filepath.Join(root, "config.toml"), "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(root, "config.toml"))
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "src"))
	t.Cleanup(func() { nothingLeft(t, filepath.Join(root, ".berimbau", "runs")) })
	return &project{t: t, root: root, fake: flowtest.NewFake(board), in: strings.NewReader("")}
}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func (p *project) run(args ...string) (stdout, stderr string, code int) {
	p.t.Helper()
	var out, errb bytes.Buffer
	code = cli.Main(args, p.in, &out, &errb, func(root string) flow.Repo {
		if root != p.root {
			p.t.Errorf("the repo was opened at %s, not the project %s", root, p.root)
		}
		return p.fake
	})
	return out.String(), errb.String(), code
}

// ok runs a command with --json, requires success and decodes its output into v.
func (p *project) ok(v any, args ...string) {
	p.t.Helper()
	out, errOut, code := p.run(append(args, "--json")...)
	if code != 0 {
		p.t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		p.t.Fatalf("berimbau %v: %v\n%s", args, err, out)
	}
}

// pages counts the file store's pages: one directory each, holding its versions.
func (p *project) pages() int {
	n := 0
	filepath.WalkDir(filepath.Join(p.root, ".berimbau", "store"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && strings.HasSuffix(path, ".md") {
			n++
		}
		return nil
	})
	return n
}

type hold struct{ Reason, Detail string }

type card struct {
	ID, Title, Step, Status, Phase string
	Hold                           *hold
	Pin                            string
	Consent                        *struct{ By, Scope string }
	Owner                          string
	EffectiveOwner                 string `json:"effective_owner"`
	Approvals                      []struct{ Step, By string }
	Notes                          []string
	Events                         []struct{ Kind string }
}

func (c card) kinds() []string {
	var out []string
	for _, e := range c.Events {
		out = append(out, e.Kind)
	}
	return out
}

const (
	twoSteps   = "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"build\"\n\n[[step]]\nid = \"build\"\nagents = [{ name = \"ok\" }]\n"
	plainSteps = "[[step]]\nid = \"plan\"\nnext = \"build\"\n\n[[step]]\nid = \"build\"\n"
)

// TestTickRunsACardToDone drives real `berimbau __run` supervisors, the test binary,
// from update to done.
func TestTickRunsACardToDone(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": `echo "$BERIMBAU_STEP" >> "$BERIMBAU_PROJECT/ran"`})
	var upd struct{ Action, Event, To string }
	p.ok(&upd, "update", "--yes")
	if upd.Action != flow.Publish || upd.Event == "" || upd.To != flowtest.FakeTree(twoSteps) {
		t.Fatalf("update = %+v", upd)
	}
	var created card
	p.ok(&created, "add", "ship", "it")
	if created.Title != "ship it" || created.Consent == nil || created.Consent.Scope != "card" || created.Pin != upd.To {
		t.Fatalf("new --take = %+v", created)
	}

	var status struct{ Cards []card }
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var res struct {
			Cards []struct{ Card, Error string }
		}
		p.ok(&res, "tick")
		for _, r := range res.Cards {
			if r.Error != "" {
				t.Fatalf("tick: card %s: %s", r.Card, r.Error)
			}
		}
		p.ok(&status, "status")
		if status.Cards[0].Status == "done" || time.Now().After(end) {
			break
		}
	}
	if len(status.Cards) != 1 || status.Cards[0].Status != "done" || status.Cards[0].Step != "build" || status.Cards[0].Hold != nil {
		t.Fatalf("status = %+v", status)
	}
	if ran, err := os.ReadFile(filepath.Join(p.root, "ran")); err != nil || string(ran) != "plan\nbuild\n" {
		t.Fatalf("agents ran %q, %v", ran, err)
	}
	var view card
	p.ok(&view, "card", created.ID)
	want := []string{"card_created", "taken", "claimed", "run_started", "run_ended", "step_entered", "claimed", "run_started", "run_ended", "card_done"}
	if !slices.Equal(view.kinds(), want) {
		t.Fatalf("events %v, want %v", view.kinds(), want)
	}
}

// TestNeedsTakeDetail: take is refused while no flow is active, so the hold names
// update. add creates no such card, so it is seeded through the engine.
func TestNeedsTakeDetail(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	cfg, err := config.Load(filepath.Join(p.root, "config.toml"), p.root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := board.Load(p.root)
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := engine.Open(engine.Deps{
		Pages: &filestore.Store{Root: cfg.Store.Root, Author: cfg.Identity},
		IDs:   ids.New(), Clock: ids.System(), Repo: p.fake, Config: cfg, Root: p.root, Board: b,
		Actor: event.Actor{Kind: event.ActorHuman, ID: cfg.Identity, Machine: cfg.Machine},
	}).New(context.Background(), "seeded", "")
	if err != nil {
		t.Fatal(err)
	}
	detail := func() string {
		t.Helper()
		var status struct{ Cards []card }
		p.ok(&status, "status")
		if len(status.Cards) != 1 || status.Cards[0].Hold == nil || status.Cards[0].Hold.Reason != "needs_take" {
			t.Fatalf("status --json: %+v", status)
		}
		return status.Cards[0].Hold.Detail
	}
	if got, want := detail(), "no active flow version: run `berimbau update --yes`"; got != want {
		t.Errorf("with no active flow: %q, want %q", got, want)
	}
	p.ok(&struct{}{}, "update", "--yes")
	if got, want := detail(), "run `berimbau take "+seeded.ID+"`"; got != want {
		t.Errorf("after update: %q, want %q", got, want)
	}
}

// TestHoldsShowInTickStatusAndCard: a card hold is shown per card; a hold about the
// checkout once.
func TestHoldsShowInTickStatusAndCard(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	if _, errOut, code := p.run("update", "--yes"); code != 0 {
		t.Fatalf("update: exit %d\n%s", code, errOut)
	}
	var a, b card
	p.ok(&a, "add", "--no-take", "first")
	p.ok(&b, "add", "--no-take", "second")
	needs := "needs_take: run `berimbau take " + a.ID + "`"

	out, _, code := p.run("tick")
	if code != 0 || !strings.Contains(out, a.ID+"  hold: "+needs) || !strings.Contains(out, b.ID+"  hold: needs_take") {
		t.Fatalf("tick: exit %d\n%s", code, out)
	}
	var status struct{ Cards []card }
	p.ok(&status, "status")
	if h := status.Cards[0].Hold; h == nil || h.Reason+": "+h.Detail != needs {
		t.Fatalf("status --json hold %+v", h)
	}
	if out, _, _ := p.run("card", a.ID); !strings.Contains(out, "hold: "+needs) {
		t.Fatalf("card:\n%s", out)
	}

	p.ok(&a, "take", a.ID)
	p.ok(&b, "take", b.ID)
	p.fake.SetDirty(true)
	out, _, code = p.run("tick")
	if code != 0 || strings.Count(out, "flow_dirty") != 1 || !strings.HasPrefix(out, "hold: flow_dirty: `.berimbau/` has uncommitted changes\n") {
		t.Fatalf("tick with a dirty flow: exit %d\n%s", code, out)
	}
	out, _, _ = p.run("status")
	if strings.Count(out, "      hold: flow_dirty\n") != 2 || strings.Count(out, "flow_dirty") != 3 ||
		!strings.HasSuffix(out, "\nhold: flow_dirty: `.berimbau/` has uncommitted changes\n") {
		t.Fatalf("status with a dirty flow:\n%s", out)
	}
}

func TestUpdateAsksOrNeedsYes(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	before := p.pages()
	out, errOut, code := p.run("update")
	if code != 1 || !strings.Contains(errOut, "confirm it from a terminal, or pass --yes") || !strings.Contains(out, "diff ") || p.pages() != before {
		t.Fatalf("update with no terminal: exit %d, %d new pages\nstdout %s\nstderr %s", code, p.pages()-before, out, errOut)
	}
	out, _, code = p.run("update", "--yes")
	if code != 0 || !strings.Contains(out, "min_engine: none") || !strings.Contains(out, "flow "+flow.Short(flowtest.FakeTree(plainSteps))+" is active") {
		t.Fatalf("update --yes: exit %d\n%s", code, out)
	}
	if out, _, code := p.run("update"); code != 0 || out != "flow up to date ("+flow.Short(flowtest.FakeTree(plainSteps))+")\n" {
		t.Fatalf("update when up to date: exit %d, %q", code, out)
	}
}

// TestPeopleCommandsRefuseInsideAContract: an agent or a check, which runs with
// BERIMBAU_CONTRACT set, cannot take, move or update by accident.
func TestPeopleCommandsRefuseInsideAContract(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	t.Setenv("BERIMBAU_CONTRACT", "1")
	before := p.pages()
	for _, args := range [][]string{{"take", c.ID}, {"add", "another"}, {"move", c.ID, "build"}, {"update", "--yes"},
		{"ok", c.ID}, {"back", c.ID, "use X"}, {"assign", c.ID, "bob"}} {
		_, errOut, code := p.run(args...)
		if code != 1 || !strings.Contains(errOut, "people commands cannot run inside an agent or a check") {
			t.Errorf("berimbau %v: exit %d, %q", args, code, errOut)
		}
	}
	if n := p.pages() - before; n != 0 {
		t.Fatalf("refused people commands wrote %d pages", n)
	}
	if _, errOut, code := p.run("status"); code != 0 {
		t.Fatalf("status inside a contract: exit %d, %s", code, errOut)
	}
}

// as makes the next commands run as login, over the same store.
func (p *project) as(login string) {
	path := filepath.Join(p.root, login+".toml")
	write(p.t, path, "identity = \"github:"+login+"\"\nmachine = \"laptop\"\n", 0o644)
	p.t.Setenv("BERIMBAU_CONFIG", path)
}

// TestGateCommands: ana's gate refuses bob; reject --to, assign and approve show in
// the card's owner fields and approvals.
func TestGateCommands(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"review\"\n\n"+
		"[[step]]\nid = \"review\"\ngate = \"human\"\nowner = \"github:ana\"\nnext = \"build\"\n\n[[step]]\nid = \"build\"\n",
		map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "a card")
	tickUntil := func(status, step string) {
		for end := time.Now().Add(20 * time.Second); c.Status != status || c.Step != step; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("card never got %s at %s: %+v", status, step, c)
			}
			p.run("tick")
			p.ok(&c, "card", c.ID)
		}
	}
	tickUntil("awaiting_human", "review")
	if c.EffectiveOwner != "github:ana" || c.Owner != "" || len(c.Approvals) != 0 {
		t.Fatalf("at the gate: %+v", c)
	}

	p.as("bob")
	before := p.pages()
	if _, errOut, code := p.run("ok", c.ID); code != 1 || errOut != "berimbau ok: the gate of step review belongs to github:ana; you are github:bob\n" || p.pages() != before {
		t.Fatalf("bob's ok: exit %d, %q, %d new pages", code, errOut, p.pages()-before)
	}

	p.as("ana")
	p.ok(&c, "back", c.ID, "redo", "the", "plan", "--to", "plan")
	if c.Step != "plan" || c.Status != "idle" {
		t.Fatalf("after back --to plan: %+v", c)
	}
	tickUntil("awaiting_human", "review")
	p.ok(&c, "assign", c.ID, "github:ana", "--step")
	p.ok(&c, "ok", c.ID, "looks", "good")
	tickUntil("done", "build")
	if c.EffectiveOwner != "" || len(c.Approvals) != 1 || c.Approvals[0].Step != "review" || c.Approvals[0].By != "github:ana" {
		t.Fatalf("done: %+v", c)
	}
	if _, errOut, code := p.run("assign", c.ID, "bob"); code != 1 || !strings.Contains(errOut, "card "+c.ID+" is done") {
		t.Fatalf("assign on a done card: exit %d, %q", code, errOut)
	}
}

const backBoard = "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"build\"\n\n[[step]]\nid = \"build\"\nagents = [{ name = \"ok\" }]\n"

func TestBackWithNoCardAndOneWaitingCard(t *testing.T) {
	p := newProject(t, backBoard, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	var back card
	p.ok(&back, "back", "use X")
	if back.ID != c.ID || back.Status != "idle" || p.feedback(c.ID) != "use X" {
		t.Fatalf("after back: %+v", back)
	}
}

func TestBackWithNoCardAndNoneOrManyWaiting(t *testing.T) {
	p := newProject(t, backBoard, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	if _, errOut, code := p.run("back", "use X"); code == 0 || !strings.Contains(errOut, "no card waits for you") {
		t.Fatalf("none waiting: exit %d, %q", code, errOut)
	}
	var one, two card
	p.ok(&one, "add", "--no-take", "one")
	p.ok(&two, "add", "--no-take", "two")
	before := p.pages()
	_, errOut, code := p.run("back", "use X")
	if code == 0 || !strings.Contains(errOut, "2 cards wait for you") || !strings.Contains(errOut, one.ID) || !strings.Contains(errOut, two.ID) || p.pages() != before {
		t.Fatalf("two waiting: exit %d, %q, %d new pages", code, errOut, p.pages()-before)
	}
}

func TestBackWithACardAndReason(t *testing.T) {
	p := newProject(t, backBoard, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c, one card
	p.ok(&c, "add", "--no-take", "a card")
	p.ok(&one, "add", "--no-take", "another") // two wait, so the card must be named
	p.ok(&c, "back", c.ID, "use", "X", "--to", "plan")
	if c.Step != "plan" || p.feedback(c.ID) != "use X" {
		t.Fatalf("after back: %+v", c)
	}
}

func TestBackWithACardAndNoReason(t *testing.T) {
	p := newProject(t, backBoard, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	refused := func(cards ...card) {
		t.Helper()
		id := cards[0].ID
		// All but the last character: ids share their first ones, the time they were made.
		prefix := id[:len(id)-1]
		before := p.pages()
		for _, args := range [][]string{{"back", id}, {"back", prefix}, {"back", id, "--to", "plan"}} {
			_, errOut, code := p.run(args...)
			if code == 0 || !strings.Contains(errOut, `a reason is required: berimbau back <card> "<reason>"`) {
				t.Errorf("berimbau %v: exit %d, %q", args, code, errOut)
			}
		}
		if n := p.pages() - before; n != 0 {
			t.Errorf("a refused back wrote %d pages", n)
		}
		for _, c := range cards {
			var now card
			p.ok(&now, "card", c.ID)
			if now.Status != c.Status || now.Step != c.Step {
				t.Errorf("card %s went from %s/%s to %s/%s", c.ID, c.Status, c.Step, now.Status, now.Step)
			}
		}
	}
	var one, two card
	p.ok(&one, "add", "--no-take", "one")
	refused(one)
	p.ok(&two, "add", "--no-take", "two")
	refused(one, two)
	p.ok(&one, "stop", one.ID)
	p.ok(&two, "stop", two.ID)
	refused(one, two) // none waiting
}

func TestBackReasonThatLooksLikeNoCard(t *testing.T) {
	p := newProject(t, backBoard, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	p.ok(&c, "back", "fix the tests")
	if got := p.feedback(c.ID); got != "fix the tests" {
		t.Fatalf("after back: feedback %q", got)
	}
	p.ok(&c, "back", "fix", "the", "tests", "again")
	if got := p.feedback(c.ID); got != "fix the tests again" {
		t.Fatalf("after an unquoted back: feedback %q", got)
	}
}

// feedback is the text of the card's latest feedback file.
func (p *project) feedback(card string) string {
	p.t.Helper()
	files, _ := filepath.Glob(filepath.Join(p.root, ".berimbau", "runs", card, "feedback", "*"))
	if len(files) == 0 {
		return ""
	}
	slices.Sort(files)
	data, err := os.ReadFile(files[len(files)-1])
	if err != nil {
		p.t.Fatal(err)
	}
	return string(data)
}

// nothingLeft fails when a supervisor or an agent group under runs outlives the test.
func nothingLeft(t *testing.T, runs string) {
	var sys proc.OS
	filepath.WalkDir(runs, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != contract.ProcFile {
			return nil
		}
		p, err := contract.ReadProc(filepath.Dir(path))
		if err != nil {
			return nil
		}
		for end := time.Now().Add(10 * time.Second); proc.Alive(sys, p.Supervisor) || sys.GroupAlive(p.PGID()); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Errorf("supervisor %d or group %d outlived the test", p.Supervisor.PID, p.PGID())
				syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
				proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
				break
			}
		}
		return nil
	})
}

// TestInboxAndMine: the gate at ana's step is in ana's inbox, not bob's; status
// --mine lists the cards taken here.
func TestInboxAndMine(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"review\"\nagents = [{ name = \"ok\" }]\ngate = \"human\"\nowner = \"github:ana\"\n",
		map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c, other card
	p.ok(&c, "add", "gated work")
	p.ok(&other, "add", "--no-take", "nobody took this")
	for end := time.Now().Add(20 * time.Second); c.Status != "awaiting_human"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the card never reached the gate: %+v", c)
		}
		p.run("tick")
		p.ok(&c, "card", c.ID)
	}

	var inbox struct {
		Items []struct{ Kind, Card, Step, Reason, Owner, Since string }
	}
	p.ok(&inbox, "inbox")
	// Newest first by event id. Separate commands mint those from the wall clock, which
	// may step back, so which of the two is newer is read from the ids, not assumed.
	if len(inbox.Items) != 2 || inbox.Items[0].Since < inbox.Items[1].Since {
		t.Fatalf("ana's inbox --json = %+v, want two items, newest first", inbox.Items)
	}
	gate, untaken := inbox.Items[0], inbox.Items[1]
	if gate.Kind != "gate" {
		gate, untaken = untaken, gate
	}
	if gate.Kind != "gate" || gate.Card != c.ID || gate.Owner != "github:ana" || gate.Since == "" ||
		untaken.Kind != "needs_take" || untaken.Card != other.ID {
		t.Fatalf("ana's inbox --json = %+v", inbox.Items)
	}
	out, _, code := p.run("inbox")
	if code != 0 || !strings.HasPrefix(out, "KIND") || !strings.Contains(out, "gate        "+c.ID+"  review  gate") ||
		!strings.Contains(out, "run `berimbau take "+other.ID+"`") {
		t.Fatalf("ana's inbox: exit %d\n%s", code, out)
	}
	var mine struct{ Cards []card }
	p.ok(&mine, "status", "--mine")
	if len(mine.Cards) != 1 || mine.Cards[0].ID != c.ID {
		t.Fatalf("status --mine = %+v, want only the card taken here", mine.Cards)
	}

	p.as("bob")
	if out, _, code := p.run("inbox"); code != 0 || out != "nothing waits for you\n" {
		t.Fatalf("bob's inbox: exit %d\n%s", code, out)
	}
}

// heldWithQuestion is a project whose card's agent left question as the first line of
// its summary and exited 76, ticked until the card is held.
func heldWithQuestion(t *testing.T, question string) (*project, string) {
	t.Helper()
	p := newProject(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"ask\" }]\n", map[string]string{"agents/ask": `
cp "$BERIMBAU_PROJECT/meta.json" "$BERIMBAU_RUN_DIR/meta.json"
exit 76`})
	meta, err := json.Marshal(map[string]any{"text": map[string]string{"summary": question + "\nscribe line"}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(p.root, "meta.json"), string(meta), 0o644)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "a card")
	for end := time.Now().Add(20 * time.Second); c.Status != "awaiting_human"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the card was never held: %+v", c)
		}
		p.run("tick")
		p.ok(&c, "card", c.ID)
	}
	return p, c.ID
}

type inboxItems struct {
	Items []struct{ Kind, Card, Reason, Detail string }
}

// TestNeedsHumanQuestionReachesCardAndInbox: the first line of the summary of a run
// that exits 76 is the card's detail, whole, in card and inbox --json.
func TestNeedsHumanQuestionReachesCardAndInbox(t *testing.T) {
	question := "Não sei qual banco usar: " + strings.Repeat("é", 120) + "; escolha A, B ou C"
	p, id := heldWithQuestion(t, question)

	var view struct{ Detail string }
	p.ok(&view, "card", id)
	if view.Detail != question {
		t.Errorf("card --json detail = %q, want %q", view.Detail, question)
	}
	var inbox inboxItems
	p.ok(&inbox, "inbox")
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != "held" || inbox.Items[0].Card != id ||
		inbox.Items[0].Reason != "agent_needs_human" || inbox.Items[0].Detail != question {
		t.Errorf("inbox --json = %+v", inbox.Items)
	}
	if out, _, code := p.run("card", id); code != 0 || !strings.Contains(out, "\ndetail: "+question+"\n") {
		t.Errorf("card: exit %d\n%s", code, out)
	}
}

// TestInboxCutsALongQuestion: the plain inbox shows the question without control
// characters and cut to 120 runes; inbox --json keeps it whole.
func TestInboxCutsALongQuestion(t *testing.T) {
	question := "qual\tbanco\x1b[31m? " + strings.Repeat("é", 120) + "; escolha A, B ou C"
	p, id := heldWithQuestion(t, question)

	shown := []rune("qualbanco[31m? " + strings.Repeat("é", 120))
	out, _, code := p.run("inbox")
	if code != 0 || !strings.Contains(out, "agent_needs_human: "+string(shown[:119])+"…  a card\n") ||
		strings.Contains(out, "escolha") || strings.ContainsAny(out, "\t\x1b") {
		t.Errorf("inbox: exit %d\n%q", code, out)
	}
	var inbox inboxItems
	p.ok(&inbox, "inbox")
	if len(inbox.Items) != 1 || inbox.Items[0].Detail != question || inbox.Items[0].Card != id {
		t.Errorf("inbox --json = %+v", inbox.Items)
	}
}

// TestFailingNotifierWarnsAndTickExitsZero: a notifier that fails is a warning on
// stderr and a line in its log; tick still exits 0.
func TestFailingNotifierWarnsAndTickExitsZero(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	path := filepath.Join(p.root, "ana.toml")
	write(t, path, "identity = \"github:ana\"\nmachine = \"laptop\"\n[[notifier]]\nname = \"broken\"\nargv = [\"false\"]\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", path)
	if _, errOut, code := p.run("update", "--yes"); code != 0 || errOut != "" {
		t.Fatalf("update: exit %d\n%s", code, errOut)
	}
	var c card
	p.ok(&c, "add", "a card")
	out, errOut, code := p.run("tick")
	log := filepath.Join(p.root, ".berimbau", "runs", "notify", "broken.log")
	if code != 0 || !strings.Contains(out, c.ID+"  enter step build") ||
		!strings.Contains(errOut, "berimbau tick: warning: notifier broken: event ") || !strings.Contains(errOut, "exit status 1 (see "+log+")") {
		t.Fatalf("tick: exit %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	data, err := os.ReadFile(log)
	if err != nil || strings.Count(string(data), "\n") != strings.Count(errOut, "warning:") {
		t.Fatalf("%s = %q, %v: want one line per warning", log, data, err)
	}
	if _, errOut, code := p.run("status"); code != 0 || errOut != "" {
		t.Fatalf("status runs no pass: exit %d, %q", code, errOut)
	}
}

// TestWIPAboveOneNeedsAWorkspaceHook: wip = 2 with no hook refuses the commands that
// need the board, as a board that does not load does; with the hook it loads.
func TestWIPAboveOneNeedsAWorkspaceHook(t *testing.T) {
	p := newProject(t, plainSteps, map[string]string{"ws": "true"})
	write(t, filepath.Join(p.root, "config.toml"), "identity = \"github:ana\"\nmachine = \"laptop\"\nwip = 2\n", 0o644)
	_, errOut, code := p.run("tick")
	if code != 1 || !strings.Contains(errOut, "wip = 2 needs a workspace hook: board.toml has no `workspace`") {
		t.Fatalf("tick: exit %d\n%s", code, errOut)
	}
	if out, errOut, code := p.run("status"); code != 0 || !strings.Contains(out, "the board does not load, so no card advances") {
		t.Fatalf("status: exit %d\n%s%s", code, out, errOut)
	}
	write(t, filepath.Join(p.root, ".berimbau", "board.toml"), "workspace = \".berimbau/ws\"\n"+plainSteps, 0o644)
	if _, errOut, code := p.run("tick"); code != 0 {
		t.Fatalf("tick with the hook: exit %d\n%s", code, errOut)
	}
}

// TestStatusShowsTheAgentsProgressLine: a running agent's progress.json line shows
// under its card in status, cleaned and cut; status --json and card --json carry the
// whole object; a line that is not a string shows nothing.
func TestStatusShowsTheAgentsProgressLine(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n", map[string]string{"agents/sleeper": `
cp "$BERIMBAU_PROJECT/progress.json" "$BERIMBAU_RUN_DIR/progress.json"
exec sleep 30`})
	raw := "turn\x1b 3\n · Bash · ~4k in " + strings.Repeat("é", 200)
	obj, err := json.Marshal(map[string]any{"line": raw, "turns": 3})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(p.root, "progress.json"), string(obj), 0o644)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "a card")

	type progressed struct {
		card
		Progress *struct {
			Line  string
			Turns int
		}
	}
	var status struct{ Cards []progressed }
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		p.run("tick")
		p.ok(&status, "status")
		if status.Cards[0].Progress != nil || time.Now().After(end) {
			break
		}
	}
	if got := status.Cards[0].Progress; got == nil || got.Line != raw || got.Turns != 3 {
		t.Fatalf("status --json progress = %+v", got)
	}
	var view progressed
	p.ok(&view, "card", c.ID)
	if got := view.Progress; got == nil || got.Line != raw {
		t.Fatalf("card --json progress = %+v", got)
	}

	want := []rune("turn 3 · Bash · ~4k in " + strings.Repeat("é", 200))
	line := string(want[:119]) + "…"
	out, _, _ := p.run("status")
	rows := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(rows) != 4 || rows[1] != "running" || !strings.HasPrefix(c.ID, strings.Fields(rows[2])[0]) ||
		strings.TrimSpace(rows[3]) != line || strings.ContainsRune(out, '\x1b') {
		t.Fatalf("status:\n%s", out)
	}

	runs := filepath.Join(p.root, ".berimbau", "runs", c.ID)
	entries, err := os.ReadDir(runs)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != "jobs" {
			write(t, filepath.Join(runs, e.Name(), "progress.json"), `{"line":7}`, 0o644)
		}
	}
	if out, _, _ := p.run("status"); strings.Count(out, "\n") != 3 {
		t.Fatalf("status with a line that is not a string:\n%s", out)
	}

	if _, errOut, code := p.run("stop", c.ID); code != 0 {
		t.Fatalf("stop: exit %d\n%s", code, errOut)
	}
}

// listed is the ids of the cards status lists.
func (p *project) listed() []string {
	p.t.Helper()
	var status struct{ Cards []card }
	p.ok(&status, "status")
	var ids []string
	for _, c := range status.Cards {
		ids = append(ids, c.ID)
	}
	return ids
}

// useStoreRoot appends a [store] naming the file store at root to the config, and
// returns a func that puts the config back.
func (p *project) useStoreRoot(root string) (back func()) {
	p.t.Helper()
	path := filepath.Join(p.root, "config.toml")
	old, err := os.ReadFile(path)
	if err != nil {
		p.t.Fatal(err)
	}
	write(p.t, path, string(old)+fmt.Sprintf("[store]\nkind = \"file\"\nroot = %q\n", root), 0o644)
	return func() { write(p.t, path, string(old), 0o644) }
}

// TestStoreSwitchReadsTheNewStore: after [store] changes, no card and no active flow
// of the previous store is served (#34).
func TestStoreSwitchReadsTheNewStore(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.ok(&struct{}{}, "update", "--yes")
	var first card
	p.ok(&first, "add", "--no-take", "first")
	if got := p.listed(); !slices.Equal(got, []string{first.ID}) {
		t.Fatalf("status on the first store lists %v, want %s", got, first.ID)
	}

	b := filepath.Join(t.TempDir(), "b")
	back := p.useStoreRoot(b)
	if got := p.listed(); len(got) != 0 {
		t.Errorf("status on a new store lists %v, want no card", got)
	}
	if out, _, code := p.run("card", first.ID); code == 0 {
		t.Errorf("card served a card of the previous store:\n%s", out)
	}
	p.ok(&struct{}{}, "update", "--yes")
	if _, err := os.Stat(b); err != nil {
		t.Errorf("update did not create the new store: %v", err)
	}
	var second card
	p.ok(&second, "add", "--no-take", "second")
	if got := p.listed(); !slices.Equal(got, []string{second.ID}) {
		t.Errorf("status on the new store lists %v, want only %s", got, second.ID)
	}

	back()
	if got := p.listed(); !slices.Equal(got, []string{first.ID}) {
		t.Errorf("status back on the first store lists %v, want only %s", got, first.ID)
	}
}

// TestUnkeyedCacheIsIgnored: a cache that does not say which store it came from,
// as a checkout stuck by #34 has, is neither served nor deleted.
func TestUnkeyedCacheIsIgnored(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.ok(&struct{}{}, "update", "--yes")
	p.ok(&struct{}{}, "add", "--no-take", "first")
	p.listed() // fills the cache

	cache := filepath.Join(p.root, ".berimbau", "runs", "cache")
	keyed, err := filepath.Glob(filepath.Join(cache, "*", "pages"))
	if err != nil || len(keyed) != 1 {
		t.Fatalf("the store's cache: %v, %v; want one pages directory", keyed, err)
	}
	unkeyed := filepath.Join(cache, "pages")
	if err := os.CopyFS(unkeyed, os.DirFS(keyed[0])); err != nil {
		t.Fatal(err)
	}
	before := tree(t, unkeyed)

	p.useStoreRoot(filepath.Join(t.TempDir(), "empty"))
	if got := p.listed(); len(got) != 0 {
		t.Errorf("status on an empty store lists %v, want no card", got)
	}
	if after := tree(t, unkeyed); !slices.Equal(before, after) {
		t.Errorf("the old cache changed:\nbefore %v\nafter  %v", before, after)
	}
}

// tree lists every file under root with its size and modification time.
func tree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s %d %s", path, info.Size(), info.ModTime()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestReportReadsOnlyTheStore: inside an agent and with a board that no longer loads,
// report prints the same bytes twice and changes no file.
func TestReportReadsOnlyTheStore(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.ok(&struct{}{}, "update", "--yes")
	var created card
	p.ok(&created, "add", "ship", "it")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var c card
		p.ok(&struct{}{}, "tick")
		p.ok(&c, "card", created.ID)
		if c.Status == "done" || time.Now().After(end) {
			break
		}
	}
	write(t, filepath.Join(p.root, ".berimbau", "board.toml"), "not toml [", 0o644)
	if err := os.RemoveAll(filepath.Join(p.root, ".berimbau", "runs", "cache")); err != nil { // a cached read would refill it
		t.Fatal(err)
	}
	t.Setenv("BERIMBAU_CONTRACT", "1")
	before := tree(t, p.root)
	a, errA, codeA := p.run("report", created.ID[:10])
	b, _, _ := p.run("report", created.ID)
	if codeA != 0 || a != b || !strings.HasPrefix(a, "# Report · card "+created.ID+"\n") ||
		!strings.Contains(a, "- status: done\n") || !strings.Contains(a, "as of ") {
		t.Fatalf("report: exit %d, %s\n%s\nsecond:\n%s", codeA, errA, a, b)
	}
	if after := tree(t, p.root); !slices.Equal(before, after) {
		t.Fatalf("report changed files:\nbefore %v\nafter  %v", before, after)
	}
	if _, errOut, code := p.run("report", created.ID, "--json"); code != 1 || !strings.Contains(errOut, "no --json") {
		t.Fatalf("report --json: exit %d, %s", code, errOut)
	}
}

// TestReportPRBody: a report that fits a pull request body is printed unchanged, and
// --pr-body keeps report's other answers.
func TestReportPRBody(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.ok(&struct{}{}, "update", "--yes")
	var created card
	p.ok(&created, "add", "ship", "it")
	plain, errOut, code := p.run("report", created.ID)
	fit, errFit, codeFit := p.run("report", created.ID, "--pr-body")
	if code != 0 || codeFit != 0 || plain != fit {
		t.Fatalf("report: exit %d, %s\n%s\n--pr-body: exit %d, %s\n%s", code, errOut, plain, codeFit, errFit, fit)
	}
	if _, errOut, code := p.run("report", created.ID, "--pr-body", "--json"); code != 1 || !strings.Contains(errOut, "no --json") {
		t.Fatalf("report --pr-body --json: exit %d, %s", code, errOut)
	}
	_, want, wantCode := p.run("report", "zzzz")
	if _, got, code := p.run("report", "zzzz", "--pr-body"); code != wantCode || got != want || code == 0 {
		t.Fatalf("unknown id: exit %d, %q; report says exit %d, %q", code, got, wantCode, want)
	}
}
