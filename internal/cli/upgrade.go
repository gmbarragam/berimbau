package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/upgrade"
)

// printVersion is `version`: the version and commit this binary was built with.
func printVersion(args []string, stdout, stderr io.Writer, _ NewRepo) int {
	a, err := parse("version", command{max: 0}, args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau version: %v\nusage: berimbau version [--json]\n", err)
		return exitInvalid
	}
	if a.json {
		b, _ := json.Marshal(struct {
			Version string `json:"version"`
			Commit  string `json:"commit"`
		}{engine.Version, engine.Commit})
		fmt.Fprintf(stdout, "%s\n", b)
		return exitOK
	}
	fmt.Fprintf(stdout, "berimbau %s (commit %s)\n", engine.Version, engine.Commit)
	return exitOK
}

// upgradeCmd is `upgrade [--from <checkout>]`.
func upgradeCmd(args []string, stdout, stderr io.Writer, _ NewRepo) int {
	a, err := parse("upgrade", command{max: 0, flags: "from"}, args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau upgrade: %v\nusage: berimbau upgrade [--from <checkout>]\n", err)
		return exitInvalid
	}
	if os.Getenv("BERIMBAU_CONTRACT") != "" {
		return exitCode(stderr, "upgrade", errors.New("people commands cannot run inside an agent or a check"))
	}
	installed, err := os.Executable()
	if err == nil {
		installed, err = filepath.EvalSymlinks(installed)
	}
	var cfgPath string
	if err == nil {
		cfgPath, err = config.DefaultPath()
	}
	if err != nil {
		return exitCode(stderr, "upgrade", err)
	}
	oldVersion, oldCommit := engine.Version, engine.Commit
	res, err := upgrade.Run(context.Background(), upgrade.Options{
		From:       a.from,
		Installed:  installed,
		RecordPath: filepath.Join(filepath.Dir(cfgPath), "upgrade-from"),
		Out:        stdout,
		ReleaseURL: os.Getenv("BERIMBAU_RELEASE_URL"),
		Current:    fmt.Sprintf("berimbau %s (commit %s)", oldVersion, oldCommit),
	})
	if err != nil {
		return exitCode(stderr, "upgrade", err)
	}
	if res.Current {
		return exitOK
	}
	fmt.Fprintf(stdout, "from: %s (commit %s)\n", oldVersion, oldCommit)
	fmt.Fprintf(stdout, "to:   %s (commit %s)\n", res.Version, res.Commit)
	fmt.Fprintf(stdout, "installed: %s\n", res.Installed)
	fmt.Fprintln(stdout, "a running 'tick --watch' keeps the old version until you restart it")
	return exitOK
}
