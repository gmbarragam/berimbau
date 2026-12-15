package contract

import (
	"slices"
	"testing"
)

func TestRepoEnv(t *testing.T) {
	lookup := func(string) (string, bool) { return "from-caller", true }
	in := EnvInput{Repo: "core", RepoRemote: "u", RepoTest: "make test",
		Allow: []string{"BERIMBAU_REPO", "BERIMBAU_REPO_REMOTE", "BERIMBAU_REPO_TEST"}}
	for name, tc := range map[string]struct {
		env  []string
		want []string
	}{
		"job":  {Env(in, lookup), []string{"BERIMBAU_REPO=core", "BERIMBAU_REPO_REMOTE=u", "BERIMBAU_REPO_TEST=make test"}},
		"hook": {HookEnv(in, lookup), []string{"BERIMBAU_REPO=core", "BERIMBAU_REPO_REMOTE=u"}},
		"none": {Env(EnvInput{Allow: in.Allow}, lookup), nil},
	} {
		var got []string
		for _, kv := range tc.env {
			if len(kv) > 13 && kv[:13] == "BERIMBAU_REPO" {
				got = append(got, kv)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
