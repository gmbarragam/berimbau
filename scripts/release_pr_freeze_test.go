package scripts

import (
	"os"
	"strings"
	"testing"
)

func TestReleasePRFreezesTheCompatFolder(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/release-pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	write := strings.Index(text, "release-next --write")
	freeze := strings.Index(text, `scripts/freeze-release "$(cat VERSION)"`)
	commit := strings.Index(text, "git add -A testdata/compat")
	if write < 0 || freeze < write || commit < freeze || !strings.Contains(text[commit:], "VERSION testdata/compat") {
		t.Errorf("release-pr.yml must run release-next --write, then freeze-release, then commit VERSION and testdata/compat (at %d, %d, %d)", write, freeze, commit)
	}
}
