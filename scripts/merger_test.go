package scripts

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"berimbau"
)

const (
	policyPath  = ".berimbau/auto-merge"
	validPolicy = "enabled = true\nreview_by = 9999-12-31\nstop_on_revert = true\n" // never expires
	autoBody    = "auto-merged: two-way door"
)

// mainRepo is the work tree of mergerRepo while it still is on main.
type mainRepo struct {
	t   *testing.T
	dir string
}

func (r mainRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r mainRepo) write(name, text string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

// commit writes name and commits it, and returns the commit.
func (r mainRepo) commit(name, text, message string) string {
	r.t.Helper()
	r.write(name, text)
	r.git("add", ".")
	r.git("commit", "-q", "-m", message)
	return r.git("rev-parse", "HEAD")
}

// merge commits name on a branch and merges it into main with a merge commit whose body
// is body. It returns the merge and the commit it brought in.
func (r mainRepo) merge(name, body string) (merge, brought string) {
	r.t.Helper()
	r.git("checkout", "-q", "-b", "b/"+name)
	brought = r.commit(name, "x\n", "add "+name)
	r.git("checkout", "-q", "main")
	r.git("merge", "-q", "--no-ff", "-m", "Merge pull request #1 from x/"+name, "-m", body, "b/"+name)
	return r.git("rev-parse", "HEAD"), brought
}

// revert reverts a commit on main and returns the revert.
func (r mainRepo) revert(args ...string) string {
	r.t.Helper()
	r.git(append([]string{"revert", "--no-edit"}, args...)...)
	return r.git("rev-parse", "HEAD")
}

// mergerRepo is a clone whose origin/main has scripts/two-way-door and a valid policy,
// after the onMain hooks had their say, and whose HEAD adds path, with text, on a
// branch, with a fake gh on PATH that logs its arguments.
func mergerRepo(t *testing.T, path, text string, onMain ...func(mainRepo)) (dir, ghLog string, env []string) {
	t.Helper()
	return variantRepo(t, thisRepo(t), path, text, onMain...)
}

// variant is one copy of the merger with the door script it runs.
type variant struct {
	name     string
	merger   string // the merger's text; "" is this repository's file
	doorPath string // where main has the door script
	door     string
	base     string
}

// thisRepo is this repository's board.
func thisRepo(t *testing.T) variant {
	t.Helper()
	return variant{name: "this repository", doorPath: "scripts/two-way-door", door: readFile(t, "two-way-door"), base: "main"}
}

// initCopy is what `berimbau init --auto-merge` writes for the base branch base.
func initCopy(t *testing.T, base string) variant {
	t.Helper()
	const path = ".berimbau/two-way-door"
	merger, err := berimbau.Merger(base, path)
	if err != nil {
		t.Fatal(err)
	}
	door := strings.ReplaceAll(readFile(t, "../internal/cli/initfiles/auto-merge/two-way-door"), "@BASE_SH@", "'"+base+"'")
	return variant{name: "init copy on " + base, merger: string(merger), doorPath: path, door: door, base: base}
}

func variants(t *testing.T) []variant {
	t.Helper()
	return []variant{thisRepo(t), initCopy(t, "main"), initCopy(t, "trunk")}
}

// variantRepo is mergerRepo for v.
func variantRepo(t *testing.T, v variant, path, text string, onMain ...func(mainRepo)) (dir, ghLog string, env []string) {
	t.Helper()
	root := t.TempDir()
	origin, dir, bin := filepath.Join(root, "origin.git"), filepath.Join(root, "work"), filepath.Join(root, "bin")
	repo := mainRepo{t, dir}
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", v.base, origin).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	repo.git("init", "-q", "-b", v.base)
	repo.git("remote", "add", "origin", origin)
	repo.write(policyPath, validPolicy)
	repo.commit(v.doorPath, v.door, "base")
	for _, hook := range onMain {
		hook(repo)
	}
	repo.git("push", "-q", "origin", v.base)
	repo.git("checkout", "-q", "-b", "card/x")
	repo.commit(path, text, "change")

	ghLog = filepath.Join(root, "gh.log")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"$*\" >> " + ghLog + "\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(root, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + root,
		"BERIMBAU_WORKSPACE=" + dir, "BERIMBAU_CARD_ID=01card", "BERIMBAU_RUN_DIR=" + runDir}
	if v.merger != "" {
		script := filepath.Join(root, "merger")
		if err := os.WriteFile(script, []byte(v.merger), 0o755); err != nil {
			t.Fatal(err)
		}
		env = append(env, "MERGER_UNDER_TEST="+script)
	}
	return dir, ghLog, env
}

// onPolicy is a hook that commits text as main's policy.
func onPolicy(text string) func(mainRepo) {
	return func(r mainRepo) { r.commit(policyPath, text, "policy") }
}

// fakeDate is env with a date on PATH, ahead of the real one, that prints day.
func fakeDate(t *testing.T, env []string, day string) []string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "date"), []byte("#!/bin/sh\necho "+day+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := ""
	for _, v := range env {
		if p, ok := strings.CutPrefix(v, "PATH="); ok {
			path = p
		}
	}
	return append(env[:len(env):len(env)], "PATH="+bin+":"+path)
}

func runMerger(t *testing.T, env []string) (string, int) {
	t.Helper()
	merger, err := filepath.Abs("../.berimbau/agents/merger")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range env {
		if p, ok := strings.CutPrefix(v, "MERGER_UNDER_TEST="); ok {
			merger = p
		}
	}
	cmd := exec.Command("sh", merger)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	}
	t.Fatalf("merger: %v\n%s", err, out)
	return "", 0
}

// fakeGh replaces the gh of mergerRepo: it logs its arguments, then runs the shell
// text merge for `pr merge` and view for `pr view`.
func fakeGh(t *testing.T, ghLog, merge, view string) {
	t.Helper()
	fake := "#!/bin/sh\necho \"$*\" >> " + ghLog + "\ncase \"$1 $2\" in\n\"pr merge\")\n" + merge +
		"\n;;\n\"pr view\")\n" + view + "\n;;\nesac\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(ghLog), "bin", "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
}

// metaPath is the meta.json of the run that mergerRepo's env names.
func metaPath(env []string) string {
	runDir := ""
	for _, v := range env {
		if d, ok := strings.CutPrefix(v, "BERIMBAU_RUN_DIR="); ok {
			runDir = d
		}
	}
	return filepath.Join(runDir, "meta.json")
}

// metaSummary is the text.summary of the run's meta.json.
func metaSummary(t *testing.T, env []string) string {
	t.Helper()
	data, err := os.ReadFile(metaPath(env))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Text struct{ Summary string } `json:"text"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	return meta.Text.Summary
}

func wantNoMeta(t *testing.T, env []string) {
	t.Helper()
	if data, err := os.ReadFile(metaPath(env)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("meta.json %q (%v), want none", data, err)
	}
}

func TestMergerParksARefusedMerge(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
	const first = "X Pull request #1 is not mergeable: the base branch policy prohibits the merge."
	const second = "To have the pull request merged after all the requirements have been met, add the --auto flag."
	const third = "To use administrator privileges to immediately merge the pull request, add the --admin flag."
	fakeGh(t, ghLog, "printf '%s\\n' '"+first+"' '"+second+"' '"+third+"' >&2\nexit 1", "echo OPEN")
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	summary := metaSummary(t, env)
	question, detail, _ := strings.Cut(summary, "\n")
	if want := "GitHub did not merge the PR: " + first + "; merge it yourself, then berimbau ok 01card"; question != want {
		t.Errorf("first summary line %q, want %q", question, want)
	}
	if want := first + "\n" + second + "\n" + third; detail != want {
		t.Errorf("detail %q, want every gh line %q", detail, want)
	}
	calls, _ := os.ReadFile(ghLog)
	if n := strings.Count(string(calls), "pr merge"); n != 1 {
		t.Errorf("%d pr merge calls, want 1: %q", n, calls)
	}
}

func TestMergerParksARefusedMergeWithoutOutput(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
	fakeGh(t, ghLog, "exit 1", "exit 1")
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	question, _, _ := strings.Cut(metaSummary(t, env), "\n")
	if !strings.Contains(question, "gh printed nothing") {
		t.Errorf("first summary line %q, want gh printed nothing", question)
	}
}

func TestMergerAcceptsAnAlreadyMergedPR(t *testing.T) {
	for _, c := range []struct{ name, merge, view string }{
		{"gh says so", "echo '! Pull request #1 was already merged' >&2\nexit 1", "echo OPEN"},
		{"pr view says so", "echo 'something else went wrong' >&2\nexit 1", "echo MERGED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
			fakeGh(t, ghLog, c.merge, c.view)
			out, code := runMerger(t, env)
			if code != 0 {
				t.Fatalf("exit %d, want 0:\n%s", code, out)
			}
			wantNoMeta(t, env)
		})
	}
}

func TestMergerFailsBeforeTheMerge(t *testing.T) {
	// pushMain puts the change made by the git commands on origin's main.
	pushMain := func(t *testing.T, dir string, commands ...[]string) {
		t.Helper()
		commands = append(commands, []string{"commit", "-q", "-m", "change main"}, []string{"push", "-q", "origin", "HEAD:main"})
		for _, args := range commands {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	for _, c := range []struct {
		name    string
		breakIt func(t *testing.T, dir string)
	}{
		{"the fetch fails", func(t *testing.T, dir string) {
			cmd := exec.Command("git", "remote", "set-url", "origin", filepath.Join(dir, "nowhere"))
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		}},
		{"main has no two-way-door", func(t *testing.T, dir string) {
			pushMain(t, dir, []string{"rm", "-q", "scripts/two-way-door"})
		}},
		{"two-way-door exits 2", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "scripts", "two-way-door"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			pushMain(t, dir, []string{"add", "scripts/two-way-door"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
			c.breakIt(t, dir)
			out, code := runMerger(t, env)
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, out)
			}
			if calls, err := os.ReadFile(ghLog); err == nil {
				t.Errorf("gh was called: %q", calls)
			}
			wantNoMeta(t, env)
		})
	}
}

// parks runs the merger, which must exit 76 without calling gh, and returns the summary.
func parks(t *testing.T, env []string, ghLog string, want ...string) string {
	t.Helper()
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	if calls, err := os.ReadFile(ghLog); err == nil {
		t.Errorf("a parked merger called gh: %q", calls)
	}
	got := metaSummary(t, env)
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("summary %q: want %q in it", got, w)
		}
	}
	return got
}

// merges runs the merger, which must merge.
func merges(t *testing.T, env []string, ghLog string) {
	t.Helper()
	out, code := runMerger(t, env)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	calls, _ := os.ReadFile(ghLog)
	if want := "pr merge --merge --body " + autoBody + "\n"; string(calls) != want {
		t.Errorf("gh calls %q, want %q", calls, want)
	}
}

func TestMergerMergesATwoWayDoor(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
	merges(t, env, ghLog)
	wantNoMeta(t, env)
}

func TestMergerParksAOneWayDoorForTheOwner(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/event/event.go", "change\n")
	got := parks(t, env, ghLog, "internal/event/event.go")
	if first, _, _ := strings.Cut(got, "\n"); !strings.Contains(first, "berimbau ok 01card") {
		t.Errorf("summary %q: want the ok command first", got)
	}
}

// A PR that rewrites the gate to call everything a two-way door is still judged by
// main's copy, which says the gate is one-way.
func TestMergerJudgesWithMainsCopyOfTheGate(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "scripts/two-way-door", "#!/bin/sh\necho two-way door\nexit 0\n")
	parks(t, env, ghLog, "one-way door")
}

func TestMergerParksWithoutAPolicy(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "file", "change\n", func(r mainRepo) {
		r.git("rm", "-q", policyPath)
		r.git("commit", "-q", "-m", "no policy")
	})
	parks(t, env, ghLog, "is not on origin/main", "berimbau ok 01card")
}

func TestMergerParksWhenDisabled(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "file", "change\n",
		onPolicy("enabled = false\nreview_by = 9999-12-31\nstop_on_revert = true\n"))
	parks(t, env, ghLog, "enabled = false", "berimbau ok 01card")
}

const reviewSummary = "auto-merge policy needs review: set a new review_by in .berimbau/auto-merge"

func TestMergerParksPastReviewBy(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "file", "change\n",
		onPolicy("enabled = true\nreview_by = 2000-01-01\nstop_on_revert = true\n"))
	if first, _, _ := strings.Cut(parks(t, env, ghLog), "\n"); first != reviewSummary {
		t.Errorf("first line %q, want %q", first, reviewSummary)
	}
}

func TestMergerMergesOnTheReviewByDate(t *testing.T) {
	policy := onPolicy("enabled = true\nreview_by = 2027-01-15\nstop_on_revert = true\n")
	_, ghLog, env := mergerRepo(t, "file", "change\n", policy)
	merges(t, fakeDate(t, env, "20270115"), ghLog)
	_, ghLog, env = mergerRepo(t, "file", "change\n", policy)
	parks(t, fakeDate(t, env, "20270116"), ghLog, reviewSummary)
}

func TestMergerParksOnAMalformedPolicy(t *testing.T) {
	const rest = "review_by = 9999-12-31\nstop_on_revert = true\n"
	for _, c := range []struct{ name, policy, want string }{
		{"no equals", "enabled true\n" + rest, "malformed line 1 in .berimbau/auto-merge: enabled true"},
		{"bad bool", "enabled = yes\n" + rest, "malformed line 1 in .berimbau/auto-merge: enabled = yes"},
		{"bad date", "enabled = true\nreview_by = soon\n", "malformed line 2 in .berimbau/auto-merge: review_by = soon"},
		{"unknown key", validPolicy + "colour = red\n", "malformed line 4 in .berimbau/auto-merge: colour = red"},
		{"duplicate", validPolicy + "enabled = true\n", "malformed line 4 in .berimbau/auto-merge: enabled = true"},
		{"trailing comment", "enabled = true # yes\n" + rest, "malformed line 1 in .berimbau/auto-merge: enabled = true # yes"},
		{"empty file", "", "missing enabled in .berimbau/auto-merge"},
		{"no stop_on_revert", "enabled = true\nreview_by = 9999-12-31\n", "missing stop_on_revert in .berimbau/auto-merge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, ghLog, env := mergerRepo(t, "file", "change\n", onPolicy(c.policy))
			parks(t, env, ghLog, c.want, "berimbau ok 01card")
		})
	}
}

func TestMergerAcceptsCommentsAndSpacing(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "file", "change\n",
		onPolicy("  # indented\n\n\t\nenabled=true\n  review_by   =9999-12-31\nstop_on_revert= true"))
	merges(t, env, ghLog)
}

func TestMergerStopsOnARevertOfAnAutoMerge(t *testing.T) {
	for name, history := range map[string]func(mainRepo) string{
		"the merge": func(r mainRepo) string {
			m, _ := r.merge("feature", autoBody)
			return r.revert("-m", "1", m)
		},
		"a commit it brought in": func(r mainRepo) string {
			_, c := r.merge("feature", autoBody)
			return r.revert(c)
		},
		"an old trial body": func(r mainRepo) string {
			m, _ := r.merge("feature", autoBody+" (rung 6 trial)")
			return r.revert("-m", "1", m)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var revert string
			_, ghLog, env := mergerRepo(t, "file", "change\n", func(r mainRepo) { revert = history(r) })
			parks(t, env, ghLog, "auto-merge stopped: "+revert+` Revert "`, "reverts an auto-merge")
		})
	}
}

func TestMergerIgnoresOtherReverts(t *testing.T) {
	for name, history := range map[string]func(mainRepo){
		"of a merge without the line": func(r mainRepo) {
			m, _ := r.merge("feature", "by hand")
			r.revert("-m", "1", m)
		},
		"that the auto-merge brought in": func(r mainRepo) {
			r.git("checkout", "-q", "-b", "own")
			r.commit("own", "x\n", "add own")
			r.revert("HEAD")
			r.git("checkout", "-q", "main")
			r.git("merge", "-q", "--no-ff", "-m", "Merge pull request #2 from x/own", "-m", autoBody, "own")
		},
		"subject without the body line": func(r mainRepo) {
			r.merge("feature", autoBody)
			r.git("commit", "-q", "--allow-empty", "-m", `Revert "x"`)
		},
		"body line under another subject": func(r mainRepo) {
			m, _ := r.merge("feature", autoBody)
			r.git("commit", "-q", "--allow-empty", "-m", "fix: undo", "-m", "This reverts commit "+m+".")
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, ghLog, env := mergerRepo(t, "file", "change\n", history)
			merges(t, env, ghLog)
		})
	}
}

func TestMergerKeepsMergingWhenStopOnRevertIsFalse(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "file", "change\n",
		onPolicy("enabled = true\nreview_by = 9999-12-31\nstop_on_revert = false\n"),
		func(r mainRepo) {
			m, _ := r.merge("feature", autoBody)
			r.revert("-m", "1", m)
		})
	merges(t, env, ghLog)
}

// A shallow clone hides history, so it cannot say there was no revert.
func TestMergerFailsOnAShallowClone(t *testing.T) {
	dir, ghLog, env := mergerRepo(t, "file", "change\n")
	repo := mainRepo{t, dir}
	repo.write(".git/shallow", repo.git("rev-parse", "origin/main")+"\n")
	out, code := runMerger(t, env)
	if code != 1 || !strings.Contains(out, "shallow clone") {
		t.Fatalf("exit %d, want 1 naming the shallow clone:\n%s", code, out)
	}
	if calls, err := os.ReadFile(ghLog); err == nil {
		t.Errorf("a shallow clone called gh: %q", calls)
	}
}

func TestMergerReadsThePolicyFromMain(t *testing.T) {
	const (
		off  = "enabled = false\nreview_by = 9999-12-31\nstop_on_revert = true\n"
		past = "enabled = true\nreview_by = 2000-01-01\nstop_on_revert = true\n"
	)
	for _, c := range []struct{ name, main, pr, want string }{
		{"the PR turns it on", off, validPolicy, "auto-merge is off: enabled = false"},
		{"the PR moves the review date", past, validPolicy, reviewSummary},
		{"the PR turns it off", validPolicy, off, "one-way door"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var hooks []func(mainRepo)
			if c.main != validPolicy {
				hooks = append(hooks, onPolicy(c.main))
			}
			_, ghLog, env := mergerRepo(t, policyPath, c.pr, hooks...)
			got := parks(t, env, ghLog, c.want)
			if c.want == "one-way door" && (!strings.Contains(got, policyPath) || strings.Contains(got, "enabled = false")) {
				t.Errorf("summary %q: want the one-way door on %s", got, policyPath)
			}
		})
	}
}

func TestMergerVariantsParkWhenDisabled(t *testing.T) {
	for _, v := range variants(t) {
		t.Run(v.name, func(t *testing.T) {
			_, ghLog, env := variantRepo(t, v, "file", "change\n",
				onPolicy("enabled = false\nreview_by = 9999-12-31\nstop_on_revert = true\n"))
			parks(t, env, ghLog, "enabled = false")
		})
	}
}

func TestMergerVariantsMergeATwoWayDoor(t *testing.T) {
	for _, v := range variants(t) {
		t.Run(v.name, func(t *testing.T) {
			_, ghLog, env := variantRepo(t, v, "src/a.go", "change\n")
			merges(t, env, ghLog)
		})
	}
}

func TestMergerVariantsParkAOneWayDoor(t *testing.T) {
	const off = "enabled = false\nreview_by = 9999-12-31\nstop_on_revert = true\n"
	const lenient = "#!/bin/sh\necho two-way door\nexit 0\n"
	for _, v := range variants(t) {
		cases := []struct {
			path, text, want string
			onMain           []func(mainRepo)
		}{{"internal/event/event.go", "change\n", "one-way door", nil}}
		if v.merger != "" {
			cases = []struct {
				path, text, want string
				onMain           []func(mainRepo)
			}{
				{".github/workflows/ci.yml", "change\n", "one-way door", nil},
				{v.doorPath, lenient, "one-way door", nil},
				{policyPath, validPolicy, "enabled = false", []func(mainRepo){onPolicy(off)}},
			}
		}
		for _, c := range cases {
			t.Run(v.name+" "+c.path, func(t *testing.T) {
				_, ghLog, env := variantRepo(t, v, c.path, c.text, c.onMain...)
				parks(t, env, ghLog, c.want)
			})
		}
	}
}

// runDoor runs the door script init writes, for main, in dir with stdin.
func runDoor(t *testing.T, dir, stdin string, args ...string) (string, int) {
	t.Helper()
	door := filepath.Join(t.TempDir(), "two-way-door")
	if err := os.WriteFile(door, []byte(initCopy(t, "main").door), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{door}, args...)...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func TestInitDoorPaths(t *testing.T) {
	for _, c := range []struct {
		paths string
		code  int
	}{
		{"src/a.go\n", 0},
		{"", 0},
		{".github/x\n", 1},
		{".berimbau/board.toml\n", 1},
		{`"\303\251"` + "\n", 1},
		{".github/a b.yml\n", 1},
	} {
		out, code := runDoor(t, "", c.paths, "-")
		if code != c.code {
			t.Errorf("%q: exit %d, want %d:\n%s", c.paths, code, c.code, out)
		}
		if p := strings.TrimSuffix(c.paths, "\n"); c.code == 1 && !strings.HasPrefix(out, p+": ") {
			t.Errorf("%q: want the path whole:\n%s", c.paths, out)
		}
	}
}

func TestInitDoorSeesNonASCIINames(t *testing.T) {
	dir, _, _ := variantRepo(t, initCopy(t, "main"), ".github/é.yml", "change\n")
	out, code := runDoor(t, dir, "")
	if code != 1 || !strings.HasPrefix(out, ".github/é.yml: CI") {
		t.Errorf("exit %d, want 1 for the CI path:\n%s", code, out)
	}
}

func TestInitDoorBadBase(t *testing.T) {
	dir, _, _ := variantRepo(t, initCopy(t, "main"), "file", "change\n")
	if out, code := runDoor(t, dir, "", "no-such-ref"); code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, out)
	}
}

// The committed file must parse whatever the owner's switch says: stopping auto-merge
// with enabled = false must not turn the tests check red.
func TestCommittedPolicyParses(t *testing.T) {
	off := regexp.MustCompile(`(?m)^([ \t]*enabled[ \t]*=[ \t]*)false([ \t]*)$`)
	policy := off.ReplaceAllString(readFile(t, "../.berimbau/auto-merge"), "${1}true${2}")
	_, ghLog, env := mergerRepo(t, "file", "change\n", onPolicy(policy))
	merges(t, fakeDate(t, env, "20260101"), ghLog)
}
