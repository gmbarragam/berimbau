package claude_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/contract"
)

// TestEngineDoesNotDependOnKit: the engine build never reaches into kit/.
func TestEngineDoesNotDependOnKit(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./cmd/berimbau")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list printed no packages")
	}
	for _, p := range deps {
		if p == "berimbau/kit" || strings.HasPrefix(p, "berimbau/kit/") {
			t.Errorf("cmd/berimbau depends on %s", p)
		}
	}
}

// TestRunnerMetaReadsAsContract runs the runner against the fake claude and reads
// its meta.json with the engine's own reader.
func TestRunnerMetaReadsAsContract(t *testing.T) {
	for _, tool := range []string{"python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("kit tests need %s: %v", tool, err)
		}
	}
	kit, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	board := filepath.Join(project, ".berimbau")
	mustWrite(t, filepath.Join(board, "agents", "a.md"), "---\nmodel: opus\ntools: Read,Bash\nmax_budget_usd: 0.5\n---\nwork\n")
	mustWrite(t, filepath.Join(board, "agents", "bad.md"), "---\nmodel: opus\n---\n")
	mustWrite(t, filepath.Join(project, "README.md"), "hi\n")
	gitEnv := []string{"PATH=/usr/bin:/bin", "HOME=" + project, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-qm", "init"}} {
		c := exec.Command("git", args...)
		c.Dir, c.Env = project, gitEnv
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run := func(agent, scenario string) (int, contract.Meta) {
		t.Helper()
		runDir := filepath.Join(board, "runs", agent+"-"+scenario)
		mustWrite(t, filepath.Join(runDir, "card.md"), "do it\n")
		mustWrite(t, filepath.Join(runDir, "params.toml"), "")
		c := exec.Command(filepath.Join(kit, "runner"), "agent", filepath.Join(board, "agents", agent))
		c.Dir = project
		c.Env = []string{
			"PATH=" + filepath.Join(kit, "testdata", "bin") + ":/usr/bin:/bin",
			"HOME=" + t.TempDir(),
			"BERIMBAU_CONTRACT=1", "BERIMBAU_PROJECT=" + project, "BERIMBAU_CARD_ID=c-1",
			"BERIMBAU_CARD=" + filepath.Join(runDir, "card.md"), "BERIMBAU_STEP=build",
			"BERIMBAU_RUN_ID=r", "BERIMBAU_RUN_DIR=" + runDir, "BERIMBAU_ATTEMPT=1",
			"BERIMBAU_APPROVALS=" + filepath.Join(runDir, "approvals.json"),
			"BERIMBAU_PARAMS=" + filepath.Join(runDir, "params.toml"),
			"FAKE_CLAUDE_SCENARIO=" + scenario,
		}
		out, err := c.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("runner: %v\n%s", err, out)
		}
		m, err := contract.ReadMeta(runDir)
		if err != nil {
			t.Fatalf("ReadMeta: %v", err)
		}
		return code, m
	}

	code, m := run("a.md", "done")
	if code != contract.CodeDone {
		t.Fatalf("done scenario exit %d, summary %q", code, m.Text.Summary)
	}
	if m.ResumeToken == "" || m.Resume != "claude --resume "+m.ResumeToken {
		t.Errorf("resume %q token %q", m.Resume, m.ResumeToken)
	}
	if m.Usage == nil || m.Usage.Cost != 0.0421 || m.Usage.Model != "opus" || m.Usage.TokensIn != 157 {
		t.Errorf("usage %+v", m.Usage)
	}
	if len(m.Models) != 2 || m.Models[0].Model != "claude-haiku-4.5" || m.Models[1].Model != "opus" {
		t.Errorf("models %+v", m.Models)
	}
	if !strings.HasPrefix(m.Fingerprint, "git:") || !strings.Contains(m.Text.Changes, "README.md") || m.Text.Summary == "" {
		t.Errorf("fingerprint %q text %+v", m.Fingerprint, m.Text)
	}

	if code, m := run("a.md", "needs_human"); code != contract.CodeNeedsHuman || !strings.HasPrefix(m.Text.Summary, "which database?") {
		t.Errorf("needs_human: exit %d summary %q", code, m.Text.Summary)
	}
	if code, m := run("bad.md", "done"); code != contract.CodeNeedsHuman || !strings.HasPrefix(m.Text.Summary, "runner refused: ") || m.ResumeToken != "" {
		t.Errorf("refusal: exit %d meta %+v", code, m)
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
