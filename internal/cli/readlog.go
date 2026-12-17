package cli

import "berimbau/internal/eventlog"

// ReadOnlyLog is the event log of the project at or above dir ("" is the current
// directory), for a program that only reads: it writes no identity into config.toml
// and never runs gh.
func ReadOnlyLog(dir string) (root string, log *eventlog.Log, err error) {
	if dir == "" {
		root, err = projectRoot()
	} else {
		root, err = findProject(dir)
	}
	if err != nil {
		return "", nil, err
	}
	_, pages, err := openStore(root, "", false)
	if err != nil {
		return "", nil, err
	}
	return root, &eventlog.Log{Pages: pages}, nil
}
