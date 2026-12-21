package upgrade

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"berimbau/internal/atomicfile"
	"berimbau/internal/board"
)

// The check for a newer release keeps three files in its directory. The age of each
// is its mtime; no stamp is stored.
const (
	latestFile = "latest" // the latest release version, one line
	triedFile  = "tried"  // empty: when a request was last started
	shownFile  = "shown"  // empty: when the line was last printed
)

const (
	checkEvery     = 24 * time.Hour
	refreshTimeout = 5 * time.Second
	maxVersion     = 64 // bytes of VERSION read
)

var latestRE = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Refresh GETs VERSION from the release directory releaseURL ("" = the latest GitHub
// release) and keeps it in dir. On any error what dir held stays.
func Refresh(ctx context.Context, dir, releaseURL string) error {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	data, err := fetch(ctx, &http.Client{}, releaseBase(releaseURL)+"/VERSION", maxVersion)
	if err != nil {
		return err
	}
	v := strings.TrimSpace(string(data))
	if !latestRE.MatchString(v) {
		return fmt.Errorf("VERSION says %q, not MAJOR.MINOR.PATCH", v)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, latestFile), []byte(v+"\n"), 0o644)
}

// Notice reads what dir holds for the running version current. line is what to tell
// the person, "" when nothing; refresh says to start a Refresh now. Each is claimed
// in dir before it is reported, so a claim that cannot be written reports nothing. A
// current that is no version, such as "dev", touches nothing.
func Notice(dir, current, command string) (line string, refresh bool, err error) {
	if !board.IsVersion(current) { // EngineBelow calls what it cannot order "below"
		return "", false, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, err
	}
	if tried := filepath.Join(dir, triedFile); due(tried) {
		if err := claim(tried); err != nil {
			return "", false, err
		}
		refresh = true
	}
	data, err := os.ReadFile(filepath.Join(dir, latestFile))
	if os.IsNotExist(err) {
		return "", refresh, nil
	}
	if err != nil {
		return "", refresh, err
	}
	// Checked again: EngineBelow calls what it cannot read "below".
	latest := strings.TrimSpace(string(data))
	if !latestRE.MatchString(latest) || !board.EngineBelow(current, latest) {
		return "", refresh, nil
	}
	shown := filepath.Join(dir, shownFile)
	if !due(shown) {
		return "", refresh, nil
	}
	if err := claim(shown); err != nil {
		return "", refresh, err
	}
	return fmt.Sprintf("berimbau %s is out (you run %s): %s", latest, current, command), refresh, nil
}

// due reports whether the file at path is missing or its mtime is more than a day
// from now, on either side: a clock may have been set back.
func due(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return true
	}
	return time.Since(fi.ModTime()).Abs() > checkEvery
}

// claim writes the empty file at path, whose mtime is then now.
func claim(path string) error { return atomicfile.Write(path, nil, 0o644) }

// Homebrew reports whether exe, with symlinks resolved, is a file Homebrew keeps for
// the berimbau formula.
func Homebrew(exe string) bool {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return strings.Contains(exe, "/Cellar/berimbau/") // where every Homebrew keeps a formula's files
}

// Command is what a person runs to upgrade the binary at exe.
func Command(exe string) string {
	if Homebrew(exe) {
		return "brew upgrade berimbau"
	}
	return "berimbau upgrade"
}
