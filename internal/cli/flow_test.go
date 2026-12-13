package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/cli"
	"berimbau/internal/flow"
	"berimbau/internal/flow/flowtest"
)

const flowBoard = "[[step]]\nid = \"build\"\nagents = [{ name = \"ok\" }]\nexit = [{ check = \"tests\" }]\n"

func flowProject(t *testing.T) *project {
	t.Helper()
	return newProject(t, flowBoard, map[string]string{"agents/ok": "true", "checks/tests": "true"})
}

func TestFlowJSON(t *testing.T) {
	p := flowProject(t)
	out, errOut, code := p.run("flow", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("flow --json: exit %d, stderr %q", code, errOut)
	}
	var top map[string]json.RawMessage
	var m struct {
		Flow  string
		Steps []map[string]any
		Edges []struct{ From, To, On string }
	}
	if err := errors.Join(json.Unmarshal([]byte(out), &top), json.Unmarshal([]byte(out), &m)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := slices.Sorted(maps.Keys(top)); !slices.Equal(got, []string{"edges", "flow", "steps"}) {
		t.Errorf("keys %v", got)
	}
	if m.Flow != flow.Short(flowtest.FakeTree(flowBoard)) || len(m.Steps) != 1 {
		t.Fatalf("flow %q, %d steps", m.Flow, len(m.Steps))
	}
	want := []string{"agents", "enter", "exit", "gate", "id", "max_attempts", "on_exhausted", "role"}
	if got := slices.Sorted(maps.Keys(m.Steps[0])); !slices.Equal(got, want) {
		t.Errorf("step keys %v", got)
	}
	if !slices.Contains(m.Edges, struct{ From, To, On string }{"build", "build", "exit_fail"}) {
		t.Errorf("no build retry edge in %v", m.Edges)
	}
}

func TestFlowJSONDirty(t *testing.T) {
	p := flowProject(t)
	p.fake.SetDirty(true)
	var m struct {
		FlowProblem string `json:"flow_problem"`
	}
	p.ok(&m, "flow")
	if m.FlowProblem != "dirty" {
		t.Errorf("flow_problem %q", m.FlowProblem)
	}
}

// TestFlowWritesNothing: with no config.toml and inside an agent, flow prints the map
// and changes no file.
func TestFlowWritesNothing(t *testing.T) {
	p := flowProject(t)
	if err := os.Remove(filepath.Join(p.root, "config.toml")); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	t.Setenv("HOME", empty)
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(empty, "config.toml"))
	t.Setenv("BERIMBAU_CONTRACT", "1")
	before, home := tree(t, p.root), tree(t, empty)
	if _, errOut, code := p.run("flow", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if after := tree(t, p.root); !slices.Equal(before, after) {
		t.Errorf("the project changed:\n%v\n%v", before, after)
	}
	if after := tree(t, empty); !slices.Equal(home, after) {
		t.Errorf("HOME changed: %v", after)
	}
}

type brokenRepo struct{ flow.Repo }

func (brokenRepo) Local(context.Context) (flow.Local, error) {
	return flow.Local{}, errors.New("git is broken")
}

func TestFlowRefusals(t *testing.T) {
	refused := func(t *testing.T, p *project, want string, args ...string) {
		t.Helper()
		out, errOut, code := p.run(args...)
		if code != 1 || out != "" || !strings.Contains(errOut, want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q, want %q", args, code, out, errOut, want)
		}
	}
	t.Run("arguments", func(t *testing.T) {
		p := flowProject(t)
		refused(t, p, "--json is required", "flow")
		refused(t, p, "usage: berimbau flow --json", "flow")
		refused(t, p, "too many arguments", "flow", "build", "--json")
		refused(t, p, "-mine", "flow", "--json", "--mine")
	})
	t.Run("no project", func(t *testing.T) {
		p := flowProject(t)
		t.Chdir(t.TempDir())
		refused(t, p, "no .berimbau/ directory", "flow", "--json")
	})
	for name, c := range map[string]struct{ board, want string }{
		"duplicate step": {flowBoard + flowBoard, "duplicate id"},
		"unknown next":   {flowBoard + "next = \"nowhere\"\n", "is not a step"},
		"no steps":       {"", "no [[step]]"},
	} {
		t.Run(name, func(t *testing.T) {
			p := flowProject(t)
			write(t, filepath.Join(p.root, ".berimbau", "board.toml"), c.board, 0o644)
			refused(t, p, c.want, "flow", "--json")
		})
	}
	t.Run("git fails", func(t *testing.T) {
		flowProject(t)
		var out, errb bytes.Buffer
		code := cli.Main([]string{"flow", "--json"}, strings.NewReader(""), &out, &errb,
			func(string) flow.Repo { return brokenRepo{} })
		if code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "git is broken") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
		}
	})
}
