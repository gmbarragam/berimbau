// Command release-next says what the next release is, from the commits since the last
// release tag, so a version number is a script's answer and not a person's guess.
//
// usage: go run ./scripts/release-next [--write]
//
// While berimbau is 0.x, a feat commit since the last tag v<X.Y.Z> raises the minor
// version, and only fix commits raise the patch; docs, test, chore and refactor make no
// release. With no tag yet, the VERSION file names the first release. --write puts the
// answer in VERSION; merging that change publishes it (.github/workflows/release.yml).
//
// Exit 0: a release is due (it prints "next: <version> ..."). Exit 1: none is due.
// Exit 2: usage or git error.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

func main() { os.Exit(run(os.Args[1:], ".")) }

func run(args []string, dir string) int {
	write := false
	for _, a := range args {
		if a != "--write" {
			fmt.Fprintln(os.Stderr, "usage: go run ./scripts/release-next [--write]")
			return 2
		}
		write = true
	}
	next, why, err := nextVersion(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "release-next:", err)
		return 2
	}
	if next == "" {
		fmt.Println("no release due:", why)
		return 1
	}
	fmt.Printf("next: %s (%s)\n", next, why)
	if write {
		if err := os.WriteFile(dir+"/VERSION", []byte(next+"\n"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "release-next:", err)
			return 2
		}
	}
	return 0
}

var semver = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)

// nextVersion is the version the commits since the last tag call for, "" when none is due.
func nextVersion(dir string) (next, why string, err error) {
	tag, err := git(dir, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*")
	if err != nil {
		raw, rerr := os.ReadFile(dir + "/VERSION")
		if rerr != nil {
			return "", "", fmt.Errorf("no release tag and no VERSION file: %w", rerr)
		}
		v := strings.TrimSpace(string(raw))
		if !semver.MatchString(v) {
			return "", "", fmt.Errorf("VERSION %q is not X.Y.Z", v)
		}
		return v, "no release tag yet: VERSION is the first release", nil
	}
	m := semver.FindStringSubmatch(tag)
	if m == nil {
		return "", "", fmt.Errorf("tag %q is not vX.Y.Z", tag)
	}
	log, err := git(dir, "log", "--no-merges", "--format=%s", tag+"..HEAD")
	if err != nil {
		return "", "", err
	}
	feats, fixes := 0, 0
	for _, s := range strings.Split(log, "\n") {
		switch kind(s) {
		case "feat":
			feats++
		case "fix":
			fixes++
		}
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	counts := fmt.Sprintf("since %s: %d feat, %d fix", tag, feats, fixes)
	switch {
	case feats > 0:
		return fmt.Sprintf("%d.%d.0", major, minor+1), counts, nil
	case fixes > 0:
		return fmt.Sprintf("%d.%d.%d", major, minor, patch+1), counts, nil
	}
	return "", counts, nil
}

// kind is a commit subject's type: "feat" in "feat(cli): ...", "fix" in "fix!: ...".
func kind(subject string) string {
	end := strings.IndexAny(subject, "(:!")
	if end < 0 {
		return ""
	}
	return subject[:end]
}

func git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}
