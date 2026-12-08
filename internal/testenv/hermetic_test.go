package testenv

import (
	"encoding/json"
	"flag"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The run builds berimbau and runs the whole suite again, so go test ./... leaves it
// out: go test -count=1 -v ./internal/testenv -args -hermetic
var hermetic = flag.Bool("hermetic", false, "run the suite under the variables of a real berimbau run")

// TestSuiteIgnoresARealRunsVariables takes the names of the variables from what a built
// berimbau gives its hook, agent and check, points each one at an empty directory, and
// runs the suite. It must pass and leave the directory empty.
func TestSuiteIgnoresARealRunsVariables(t *testing.T) {
	if !*hermetic {
		t.Skip("builds berimbau and runs the whole suite: run with -args -hermetic")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	names := capture(t, root)
	t.Logf("variables of a real run: %s", strings.Join(names, " "))

	elsewhere := t.TempDir()
	env := unmarked()
	for _, name := range names {
		env = append(env, name+"="+filepath.Join(elsewhere, strings.ToLower(name)))
	}
	// No -hermetic here, so the nested run does not start another.
	cmd := exec.Command("go", "test", "-race", "-count=1", "./...")
	cmd.Dir, cmd.Env = root, env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test -race -count=1 ./... under those variables: %v\n%s", err, out)
	}
	t.Logf("go test -race -count=1 ./... under those variables:\n%s", out)
	left, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("the suite wrote where an inherited variable pointed: %v", left)
	}
}

// capture drives one card to done on a throwaway project with a built berimbau, and
// returns the names of the BERIMBAU_ variables its scripts saw.
func capture(t *testing.T, root string) []string {
	t.Helper()
	tmp := t.TempDir()
	binary := filepath.Join(tmp, "berimbau")
	build := exec.Command("go", "build", "-o", binary, "./cmd/berimbau")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	repo, home := filepath.Join(tmp, "repo"), filepath.Join(tmp, "home")
	config, dump := filepath.Join(tmp, "config.toml"), filepath.Join(tmp, "env")
	// The hook, the agent and the check get a cleared environment, so the paths are
	// written into the scripts. Each appends its environment to dump.
	record := "#!/bin/sh\nenv >> '" + dump + "'\n"
	files := map[string]string{
		config: "identity = \"github:hermetic\"\nmachine = \"hermetic\"\n\n" +
			"[store]\nkind = \"file\"\nroot = '" + filepath.Join(tmp, "store") + "'\n",
		filepath.Join(home, ".gitconfig"): "[user]\n\tname = hermetic\n\temail = hermetic@example.invalid\n" +
			"[commit]\n\tgpgsign = false\n",
		filepath.Join(repo, ".gitignore"): ".berimbau/runs/\n",
		filepath.Join(repo, ".berimbau", "board.toml"): "workspace = \".berimbau/ws\"\n\n" +
			"[[step]]\nid = \"work\"\nagents = [{ name = \"work\" }]\nexit = [{ check = \"twice\" }]\n",
		filepath.Join(repo, ".berimbau", "ws"): record +
			"[ \"$1\" != prepare ] || { mkdir -p '" + tmp + "/trees/'\"$2\" && echo '" + tmp + "/trees/'\"$2\"; }\n",
		filepath.Join(repo, ".berimbau", "agents", "work"): record,
		// It fails the first time, so the second attempt carries feedback.
		filepath.Join(repo, ".berimbau", "checks", "twice"): record +
			"[ -f '" + tmp + "/failed' ] || { : > '" + tmp + "/failed'; echo 'try again'; exit 1; }\n",
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "BERIMBAU_CONFIG=" + config}
	run := func(name string, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = repo, env
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %q: %v\n%s%s", filepath.Base(name), args, err, out, stderr.String())
		}
		t.Logf("$ %s %s\n%s%s", filepath.Base(name), strings.Join(args, " "), out, stderr.String())
		return out
	}
	run("git", "init", "-q", "-b", "main")
	run("git", "add", ".gitignore", ".berimbau")
	run("git", "commit", "-q", "-m", "add berimbau board")
	run(binary, "update", "--yes")
	run(binary, "new", "hermetic", "--take")

	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		run(binary, "tick")
		var status struct {
			Cards []struct{ Status string }
		}
		out := run(binary, "status", "--json")
		if err := json.Unmarshal(out, &status); err != nil || len(status.Cards) != 1 {
			t.Fatalf("status --json: %v\n%s", err, out)
		}
		if status.Cards[0].Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the card is not done after a minute: %s", out)
		}
	}

	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		if name, _, ok := strings.Cut(line, "="); ok && strings.HasPrefix(name, prefix) {
			seen[name] = true
		}
	}
	names := slices.Sorted(maps.Keys(seen))
	if !slices.Contains(names, "BERIMBAU_CONTRACT") {
		t.Fatalf("the captured variables %q lack BERIMBAU_CONTRACT", names)
	}
	return names
}
