package cli

// What init learns about a repository before it writes: which template fits it and
// how it is tested.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// A platform is where the repository is hosted; it picks the template init writes.
const (
	platformLocal  = "local"
	platformGithub = "github"
)

// platforms are the values of --platform, each a directory of initfiles/.
var platforms = []string{platformLocal, platformGithub}

// githubHost reports whether a remote URL is on github.com: https://, ssh:// and the
// scp form git@github.com:owner/repo.
func githubHost(remote string) bool {
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		return err == nil && u.Hostname() == "github.com"
	}
	host, _, ok := strings.Cut(remote, ":")
	if !ok || strings.Contains(host, "/") {
		return false // a path on this machine
	}
	return host[strings.LastIndex(host, "@")+1:] == "github.com"
}

// githubUsable says whether the pull request steps can work in dir, and why. gh runs
// only for a GitHub origin.
func githubUsable(ctx context.Context, dir, origin string) (bool, string) {
	switch {
	case origin == "":
		return false, "there is no origin remote"
	case !githubHost(origin):
		return false, "origin is not on GitHub"
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return false, "origin is on GitHub but gh is not on PATH"
	}
	if _, err := gh(ctx, dir, "repo", "view", "--json", "name"); err != nil {
		return false, "origin is on GitHub but gh repo view failed: " + err.Error()
	}
	return true, "origin is on GitHub and gh works"
}

// detectTest is the command that tests the project in dir and the file that says so,
// or "" twice when init cannot tell.
func detectTest(dir string) (command, from string) {
	read := func(name string) ([]byte, bool) {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		return data, err == nil
	}
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name)))
		return !errors.Is(err, fs.ErrNotExist)
	}
	if has("scripts/test") {
		return "sh scripts/test", "scripts/test"
	}
	if has("go.mod") {
		return "go test ./...", "go.mod"
	}
	if data, ok := read("package.json"); ok {
		var pkg struct {
			Scripts struct {
				Test string `json:"test"`
			} `json:"scripts"`
		}
		if json.Unmarshal(data, &pkg) == nil && pkg.Scripts.Test != "" && !strings.Contains(pkg.Scripts.Test, "no test specified") {
			return "npm test", "package.json"
		}
	}
	for _, name := range []string{"pytest.ini", "conftest.py"} {
		if has(name) {
			return "pytest", name
		}
	}
	if data, ok := read("pyproject.toml"); ok && bytes.Contains(data, []byte("[tool.pytest")) {
		return "pytest", "pyproject.toml"
	}
	// Top level only: unittest does not discover a tests/ without __init__.py, and it
	// runs none of pytest's plain functions, so either would pass without testing.
	entries, _ := os.ReadDir(dir) // by name
	for _, e := range entries {
		if ok, _ := path.Match("test_*.py", e.Name()); !ok {
			continue
		}
		if data, ok := read(e.Name()); ok && bytes.Contains(data, []byte("TestCase)")) {
			return "python3 -m unittest", e.Name()
		}
	}
	return "", ""
}
