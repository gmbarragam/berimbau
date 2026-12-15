package cli_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"berimbau/internal/board"
)

// githubBoard inits the github board for runner and returns the repository, the loaded board and its text.
func githubBoard(t *testing.T, runner string) (*repo, *board.Board, string) {
	t.Helper()
	r := newRepo(t)
	r.ok("init", "--platform", "github", "--runner", runner, "--test", "true")
	b, err := board.Load(r.root)
	if err != nil {
		t.Fatalf("the board init wrote does not load: %v", err)
	}
	return r, b, r.read(".berimbau/board.toml")
}

func TestInitGithubBoardRunsSuiteTwice(t *testing.T) {
	type check struct{ Check string }
	for _, runner := range []string{"claude", "none"} {
		t.Run(runner, func(t *testing.T) {
			_, _, text := githubBoard(t, runner)
			var m struct {
				Step []struct {
					ID          string
					Enter, Exit []check
				}
			}
			if _, err := toml.Decode(text, &m); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, s := range m.Step {
				for _, c := range append(append([]check{}, s.Enter...), s.Exit...) {
					if c.Check == "tests" || c.Check == "merged-tests" {
						got[s.ID] += c.Check + " "
					}
				}
			}
			if len(got) != 2 || got["build"] != "tests " || got["review"] != "merged-tests " {
				t.Errorf("steps that run the suite: %v, want build (tests) and review (merged-tests) only", got)
			}
		})
	}
}

func TestInitGithubPrWeighsZero(t *testing.T) {
	for _, runner := range []string{"claude", "none"} {
		t.Run(runner, func(t *testing.T) {
			r, b, text := githubBoard(t, runner)
			if w := b.Limits("pr").Weight; w != 0 {
				t.Errorf("pr weighs %d, want 0", w)
			}
			no := strings.Replace(text, `workspace = ".berimbau/workspace"`, "", 1)
			if no == text {
				t.Fatal("the board has no workspace line")
			}
			r.put(".berimbau/board.toml", no)
			if _, err := board.Load(r.root); err == nil || !strings.Contains(err.Error(), "weight = 0 needs the workspace hook") {
				t.Errorf("without the hook: %v", err)
			}
		})
	}
}

func TestOldGithubBoardStillLoads(t *testing.T) {
	r, _, text := githubBoard(t, "none")
	old := strings.Replace(text, "exit = [{ check = \"pr-synced\" }]\nweight = 0", "enter = [{ check = \"tests\" }]\nexit = [{ check = \"pr-synced\" }]", 1)
	i := strings.Index(old, `id = "validate"`)
	old = old[:i] + strings.Replace(old[i:], `exit = [{ check = "pr-synced" }]`, `exit = [{ check = "merged-tests" }, { check = "pr-synced" }]`, 1)
	if old == text || !strings.Contains(old, `enter = [{ check = "tests" }]`) {
		t.Fatal("the old board was not rebuilt")
	}
	r.put(".berimbau/board.toml", old)
	if _, err := board.Load(r.root); err != nil {
		t.Fatalf("the old board does not load: %v", err)
	}
	r.publish()
	var m struct {
		Steps []struct {
			ID          string
			Enter, Exit []string
		}
	}
	if err := json.Unmarshal([]byte(r.ok("flow", "--json")), &m); err != nil {
		t.Fatal(err)
	}
	for _, s := range m.Steps {
		got := fmt.Sprint(s.Enter, s.Exit)
		if s.ID == "pr" && got != "[tests] [pr-synced]" || s.ID == "validate" && got != "[] [merged-tests pr-synced]" {
			t.Errorf("step %s: %s", s.ID, got)
		}
	}
}
