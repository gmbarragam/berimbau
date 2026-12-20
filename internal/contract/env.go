package contract

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// EnvInput is what a run's environment is built from. Empty optional fields leave
// their variable unset.
type EnvInput struct {
	Project      string // BERIMBAU_PROJECT: the directory holding .berimbau/; the working directory without Workspace
	Workspace    string // optional: BERIMBAU_WORKSPACE, the card's own directory and then the working directory
	Config       string // optional: BERIMBAU_CONFIG, the absolute path of the engine's config.toml
	CardID       string
	Card         string // path of card.md
	Repo         string // optional: BERIMBAU_REPO, the card's repository; set with [repos]
	RepoRemote   string // optional: BERIMBAU_REPO_REMOTE, empty for the hub
	RepoTest     string // optional: BERIMBAU_REPO_TEST; jobs only
	Step         string
	RunID        string        // optional; for a check, the agent's last run in the step
	RunDir       string        // optional, with RunID
	JobDir       string        // optional: BERIMBAU_JOB_DIR, a check's own job directory; checks only
	Steer        string        // optional: BERIMBAU_STEER, where the runner finds steer messages; agents only
	Allowed      []string      // optional: BERIMBAU_ALLOWED, the .berimbau/ files a person granted the card, one per line; agents only
	Attempt      int           // optional (0): agents only
	Feedback     string        // optional: path of the feedback file
	Resume       string        // optional: the resume token of the run being resumed
	Approvals    string        // path, always a file
	Params       string        // path, always a file
	Timeout      time.Duration // optional (0): BERIMBAU_TIMEOUT, whole seconds rounded down, at least 1
	IsolatedHome bool          // HOME = RunDir/home instead of the caller's HOME
	Allow        []string
}

// Env builds a run's complete environment: PATH and HOME, the BERIMBAU_ variables,
// then the names in Allow that lookup finds. Allow never overrides a contract
// variable.
func Env(in EnvInput, lookup func(string) (string, bool)) []string {
	var env []string
	set := func(k, v string) { env = append(env, k+"="+v) }
	setOpt := func(k, v string) {
		if v != "" {
			set(k, v)
		}
	}
	if v, ok := lookup("PATH"); ok {
		set("PATH", v)
	}
	if in.IsolatedHome {
		set("HOME", filepath.Join(in.RunDir, HomeDir))
	} else if v, ok := lookup("HOME"); ok {
		set("HOME", v)
	}
	set("BERIMBAU_CONTRACT", "1")
	set("BERIMBAU_PROJECT", in.Project)
	setOpt("BERIMBAU_WORKSPACE", in.Workspace)
	set("BERIMBAU_CARD_ID", in.CardID)
	set("BERIMBAU_CARD", in.Card)
	set("BERIMBAU_STEP", in.Step)
	setOpt("BERIMBAU_RUN_ID", in.RunID)
	setOpt("BERIMBAU_RUN_DIR", in.RunDir)
	setOpt("BERIMBAU_JOB_DIR", in.JobDir)
	if in.Attempt > 0 {
		set("BERIMBAU_ATTEMPT", strconv.Itoa(in.Attempt))
	}
	setOpt("BERIMBAU_FEEDBACK", in.Feedback)
	setOpt("BERIMBAU_STEER", in.Steer)
	setOpt("BERIMBAU_RESUME", in.Resume)
	setOpt("BERIMBAU_ALLOWED", strings.Join(in.Allowed, "\n"))
	set("BERIMBAU_APPROVALS", in.Approvals)
	set("BERIMBAU_PARAMS", in.Params)
	if in.Timeout > 0 {
		set("BERIMBAU_TIMEOUT", strconv.FormatInt(max(1, int64(in.Timeout/time.Second)), 10))
	}
	setOpt("BERIMBAU_CONFIG", in.Config)
	setOpt("BERIMBAU_REPO", in.Repo)
	setOpt("BERIMBAU_REPO_REMOTE", in.RepoRemote)
	setOpt("BERIMBAU_REPO_TEST", in.RepoTest)

	allow := slices.Clone(in.Allow)
	slices.Sort(allow)
	for _, k := range slices.Compact(allow) {
		if k == "" || k == "PATH" || k == "HOME" || strings.HasPrefix(k, "BERIMBAU_") || strings.ContainsAny(k, "=\x00") {
			continue
		}
		if v, ok := lookup(k); ok {
			set(k, v)
		}
	}
	return env
}

// HookEnv is the workspace hook's environment: PATH, HOME, BERIMBAU_CONTRACT,
// BERIMBAU_PROJECT, BERIMBAU_CARD_ID, BERIMBAU_STEP and, when set, BERIMBAU_CONFIG,
// BERIMBAU_REPO and BERIMBAU_REPO_REMOTE.
// The hook runs before any job of the card, so it has no run, job or card file.
func HookEnv(in EnvInput, lookup func(string) (string, bool)) []string {
	var env []string
	for _, k := range []string{"PATH", "HOME"} {
		if v, ok := lookup(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "BERIMBAU_CONTRACT=1", "BERIMBAU_PROJECT="+in.Project, "BERIMBAU_CARD_ID="+in.CardID, "BERIMBAU_STEP="+in.Step)
	if in.Config != "" {
		env = append(env, "BERIMBAU_CONFIG="+in.Config)
	}
	if in.Repo != "" {
		env = append(env, "BERIMBAU_REPO="+in.Repo)
	}
	if in.RepoRemote != "" {
		env = append(env, "BERIMBAU_REPO_REMOTE="+in.RepoRemote)
	}
	return env
}
