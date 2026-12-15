package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"berimbau/internal/board"
)

// initRepo is one secondary repository of the board init writes.
type initRepo struct{ name, remote, test string }

// hubName is the name init gives the project itself in [repos].
func hubName(dir string) string {
	if name := filepath.Base(dir); board.ValidRepoName(name) {
		return name
	}
	return "hub"
}

// parseRepos pairs the --repo <name>=<remote> and --repo-test <name>=<command> flags.
func parseRepos(remotes, tests []string) ([]initRepo, error) {
	split := func(flag, v string) (string, string, error) {
		name, value, ok := strings.Cut(v, "=")
		switch {
		case !ok || strings.TrimSpace(value) == "":
			return "", "", fmt.Errorf("%s %q must be <name>=<value>", flag, v)
		case !board.ValidRepoName(name):
			return "", "", fmt.Errorf("%s: %q is not a repository name (lower case letters, digits, - and _)", flag, name)
		case strings.ContainsAny(value, "\r\n"):
			return "", "", fmt.Errorf("%s %s is one line", flag, name)
		}
		return name, value, nil
	}
	var repos []initRepo
	find := func(name string) int {
		return slices.IndexFunc(repos, func(r initRepo) bool { return r.name == name })
	}
	for _, v := range remotes {
		name, remote, err := split("--repo", v)
		switch {
		case err != nil:
			return nil, err
		case find(name) >= 0:
			return nil, fmt.Errorf("--repo %s is given twice", name)
		case strings.HasPrefix(remote, "-"):
			return nil, fmt.Errorf("--repo %s: the remote must not start with -", name)
		}
		repos = append(repos, initRepo{name: name, remote: remote})
	}
	for _, v := range tests {
		name, test, err := split("--repo-test", v)
		if err != nil {
			return nil, err
		}
		switch i := find(name); {
		case i < 0:
			return nil, fmt.Errorf("--repo-test %s has no --repo %s=<remote>", name, name)
		case repos[i].test != "":
			return nil, fmt.Errorf("--repo-test %s is given twice", name)
		default:
			repos[i].test = test
		}
	}
	for _, r := range repos {
		if r.test == "" {
			return nil, fmt.Errorf("--repo %s needs --repo-test %s=<command>", r.name, r.name)
		}
	}
	return repos, nil
}

// reposTable is the [repos] table init appends to board.toml.
func reposTable(hub, hubTest string, repos []initRepo) string {
	var b strings.Builder
	b.WriteString("\n# The repositories cards work in (berimbau help config). The one without a remote is\n# this project, the hub.\n[repos]\n")
	fmt.Fprintf(&b, "default = %s\n", tomlString(hub))
	if hubTest == "" {
		fmt.Fprintf(&b, "%s = {}\n", hub)
	} else {
		fmt.Fprintf(&b, "%s = { test = %s }\n", hub, tomlString(hubTest))
	}
	for _, r := range repos {
		fmt.Fprintf(&b, "%s = { remote = %s, test = %s }\n", r.name, tomlString(r.remote), tomlString(r.test))
	}
	return b.String()
}

// askRepos is the guide's question for more repositories, until the name is empty.
func (g guide) askRepos(dir string) ([]initRepo, error) {
	hub := hubName(dir)
	var repos []initRepo
	for {
		name, err := g.ask("Another repository for this board (name; Enter for none): ")
		if err != nil || name == "" {
			return repos, err
		}
		if !board.ValidRepoName(name) || name == hub || slices.ContainsFunc(repos, func(r initRepo) bool { return r.name == name }) {
			fmt.Fprintf(g.out, "a name is new, in lower case letters, digits, - and _ (%s is this project)\n", hub)
			continue
		}
		remote, err := g.ask("Its git remote: ")
		if err != nil {
			return nil, err
		}
		test, err := g.ask("Its test command: ")
		if err != nil {
			return nil, err
		}
		if remote == "" || strings.HasPrefix(remote, "-") || test == "" {
			fmt.Fprintln(g.out, "a repository needs a remote, which does not start with -, and a test command")
			continue
		}
		repos = append(repos, initRepo{name, remote, test})
	}
}
