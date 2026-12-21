package scripts

import (
	"regexp"
	"testing"
)

// status, inbox and card learn of a new release from the VERSION file published with it.
func TestReleasePublishesVersionFile(t *testing.T) {
	// The block of `release:` is every indented line after it.
	block := regexp.MustCompile(`(?m)^release:\n((?:[ \t].*\n)+)`).FindStringSubmatch(readFile(t, "../.goreleaser.yaml"))
	if block == nil || !regexp.MustCompile(`(?m)^  extra_files:\n(?:    .*\n)*?    - glob: VERSION\n`).MatchString(block[1]) {
		t.Error(".goreleaser.yaml does not list VERSION in release.extra_files")
	}
}
