package claude_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// initProject is a git repository whose board the real binary's init wrote, with
// --runner none, committed and made active. gh on its PATH only records that it ran.
func initProject(t *testing.T, args ...string) (*board, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	tmp := t.TempDir()
	b := &board{t: t, dir: filepath.Join(tmp, "proj"), bin: filepath.Join(tmp, "berimbau")}
	build := exec.Command("go", "build", "-o", b.bin, "./cmd/berimbau")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	cfg := filepath.Join(tmp, "config.toml")
	mustWrite(t, cfg, "identity = \"github:ana\"\nmachine = \"test\"\ninline_wait = \"0s\"\n[store]\nkind = \"file\"\nroot = \""+filepath.Join(tmp, "store")+"\"\n")
	ghRan := filepath.Join(tmp, "gh-ran")
	gh := filepath.Join(tmp, "bin", "gh")
	mustWrite(t, gh, "#!/bin/sh\necho \"$@\" >> '"+ghRan+"'\nexit 1\n")
	if err := os.Chmod(gh, 0o755); err != nil {
		t.Fatal(err)
	}
	b.env = []string{"PATH=" + filepath.Dir(gh) + ":/usr/bin:/bin", "HOME=" + filepath.Join(tmp, "home"), "BERIMBAU_CONFIG=" + cfg,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	mustWrite(t, filepath.Join(b.dir, "README.md"), "hello\n")
	t.Cleanup(b.killRuns)
	b.sh("git init -q -b main && git add -A && git commit -qm start")
	b.run(append([]string{"init", "--runner", "none"}, args...)...)
	b.sh("git add .berimbau .gitignore && git commit -qm board")
	b.run("update", "--yes")
	return b, ghRan
}

// Each template init writes takes a card to done with no model, network or gh.
func TestInitNoneBoardsReachDone(t *testing.T) {
	simples := []string{"plan run", "build run", "build exit tests", "review run", "review exit tests", "review exit review"}
	completo := []string{"plan run", "build run", "build exit tests", "pr enter tests", "pr run", "pr exit pr-synced",
		"review run", "review exit merged-tests", "review exit review", "review exit pr-synced",
		"validate exit merged-tests", "validate exit pr-synced"}
	evidence := []string{"--evidence", "true", "--evidence-paths", "src"}
	wired := []string{"build exit evidence", "review exit evidence"}
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"simples", []string{"--flow", "simples"}, simples},
		{"completo", []string{"--flow", "completo"}, completo},
		{"simples with evidence", append([]string{"--flow", "simples"}, evidence...), append(slices.Clone(simples), wired...)},
		{"completo with evidence", append([]string{"--flow", "completo"}, evidence...), append(slices.Clone(completo), wired...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, ghRan := initProject(t, c.args...)
			id := b.newCard()
			b.waitFor(func() string { return map[bool]string{true: "y"}[b.card(id).Status == "done"] })

			var view struct {
				Events []struct {
					Kind, Step string
					Data       struct {
						Phase, Check string
						Enter        []struct{ Check string } // the enter checks a claim passed
					}
				} `json:"events"`
			}
			if err := json.Unmarshal([]byte(b.run("card", id, "--json")), &view); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range view.Events {
				switch e.Kind {
				case "claimed":
					for _, check := range e.Data.Enter {
						got = append(got, e.Step+" enter "+check.Check)
					}
				case "run_started":
					got = append(got, e.Step+" run")
				case "check_result":
					got = append(got, e.Step+" "+e.Data.Phase+" "+e.Data.Check)
				}
			}
			slices.Sort(got)
			want := slices.Clone(c.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("runs and checks:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if out := b.sh("git status --porcelain"); out != "" {
				t.Errorf("running the board dirtied the checkout:\n%s", out)
			}
			// A forced completo asks gh once, at init, only for a GitHub origin: there is none.
			if ran, err := os.ReadFile(ghRan); err == nil {
				t.Errorf("gh ran: %s", ran)
			}
		})
	}
}
