package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

const reposBoardTOML = `workspace = ".berimbau/ws"

[repos]
default = "app"
app = { test = "true" }
core = { remote = "git@example.invalid:x/core.git", test = "make test" }

[[step]]
id = "fix"
agents = [{ name = "work" }]
`

const hookOnly = `echo "$1 $BERIMBAU_REPO ${BERIMBAU_REPO_REMOTE-none} ${BERIMBAU_REPO_TEST-none}" >> "$OUT/hook"
case $1 in
prepare) mkdir -p "$OUT/ws/$2"; echo "$OUT/ws/$2" ;;
release) rm -rf "$OUT/ws/$2" ;;
esac`

func reposBench(t *testing.T) *bench {
	return newBench(t, reposBoardTOML, map[string]string{
		"ws":          hookOnly,
		"agents/work": `echo "$BERIMBAU_REPO|${BERIMBAU_REPO_REMOTE-none}|$BERIMBAU_REPO_TEST" >> "$OUT/agent-env"`,
	})
}

func (b *bench) newIn(repo string) state.Card {
	b.t.Helper()
	c, err := engine.Open(b.deps).NewIn(ctx, "a card", "", repo)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.take(c.ID)
}

func TestNewRecordsRepo(t *testing.T) {
	t.Parallel()
	with, without := reposBench(t), okBench(t)
	for _, tc := range []struct {
		b           *bench
		given, want string
		refused     bool
	}{
		{b: with, given: "core", want: "core"},
		{b: with, want: "app"},
		{b: without},
		{b: with, given: "nope", refused: true},
		{b: without, given: "app", refused: true},
	} {
		before, err := engine.Open(tc.b.deps).Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c, err := engine.Open(tc.b.deps).NewIn(ctx, "a card", "", tc.given)
		if tc.refused {
			after, serr := engine.Open(tc.b.deps).Status(ctx)
			if err == nil || serr != nil || len(after) != len(before) {
				t.Errorf("%q: error %v, cards %d → %d; want a refusal and no event", tc.given, err, len(before), len(after))
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		v := tc.b.view(c.ID)
		data := string(v.Records[0].Data)
		if v.Card.Repo != tc.want || strings.Contains(data, `"repo"`) != (tc.want != "") {
			t.Errorf("%q: repo %q, data %s; want %q", tc.given, v.Card.Repo, data, tc.want)
		}
	}
}

func TestCardWithoutRepoUsesDefault(t *testing.T) {
	t.Parallel()
	b := reposBench(t)
	// A card made before the board had [repos]: its event has no repo.
	repos := b.deps.Board.Repos
	b.deps.Board.Repos = board.Repos{}
	c := b.newCard("")
	b.deps.Board.Repos = repos
	b.until(c.ID, "done", is(state.Done))
	if got := strings.TrimSpace(b.read("agent-env")); got != "app|none|true" {
		t.Errorf("agent saw %q, want the default's variables", got)
	}
}

func TestRepoCardJobsAndHookVariables(t *testing.T) {
	t.Parallel()
	b := reposBench(t)
	c := b.newIn("core")
	b.until(c.ID, "done", is(state.Done))
	b.tick()
	if got := strings.TrimSpace(b.read("agent-env")); got != "core|git@example.invalid:x/core.git|make test" {
		t.Errorf("agent saw %q", got)
	}
	want := "prepare core git@example.invalid:x/core.git none\nrelease core git@example.invalid:x/core.git none"
	if got := strings.TrimSpace(b.read("hook")); got != want {
		t.Errorf("hook saw:\n%s\nwant:\n%s", got, want)
	}
}

func TestUnknownRepoParks(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		b := reposBench(t)
		c := b.newIn("core")
		record := filepath.Join(b.root, ".berimbau", "runs", c.ID, "workspace")
		if recorded {
			write(t, record, b.out+"\n")
		}
		core := b.deps.Board.Repos.ByName["core"]
		delete(b.deps.Board.Repos.ByName, "core")
		b.tick()
		v := b.view(c.ID)
		if v.Card.Status != state.AwaitingHuman || v.Card.Reason != engine.ReasonWorkspaceFailed ||
			v.Card.Detail != `repository "core" is not in board.toml` {
			t.Fatalf("recorded=%v: card %s (%s) %q", recorded, v.Card.Status, v.Card.Reason, v.Card.Detail)
		}
		n := len(v.Records)
		b.tick()
		if got := len(b.view(c.ID).Records); got != n {
			t.Errorf("recorded=%v: a second tick added %d events", recorded, got-n)
		}
		for _, name := range []string{"hook", "agent-env"} {
			if _, err := os.Stat(filepath.Join(b.out, name)); err == nil {
				t.Errorf("recorded=%v: %s ran for an unknown repository", recorded, name)
			}
		}
		b.deps.Board.Repos.ByName["core"] = core
		if _, err := b.engine().Move(ctx, c.ID, "fix", ""); err != nil {
			t.Fatal(err)
		}
		b.take(c.ID)
		b.until(c.ID, "done", is(state.Done))
		if got := b.view(c.ID); !strings.Contains(b.read("agent-env"), "core|") {
			t.Errorf("recorded=%v: did not resume: %v", recorded, got.Card.Status)
		}
	}
}

func TestUpdateKeepsCardWhoseRepoIsGone(t *testing.T) {
	t.Parallel()
	b := reposBench(t)
	c := b.newIn("core")
	gone := strings.Replace(reposBoardTOML, `core = { remote = "git@example.invalid:x/core.git", test = "make test" }`, "", 1)
	b.reflow(gone)
	b.stays(c.ID, `repository "core" is not in board.toml`)
}

var _ = event.CardCreated
