package cli

import (
	"os"
	"path/filepath"
)

// jobProjectRoot is projectRoot, except in a job whose working directory is in the
// card's workspace: the .berimbau/ found there is a copy of the committed files, without
// the project's local data (the default store is .berimbau/store, which git ignores), so
// the project is BERIMBAU_PROJECT.
func jobProjectRoot() (string, error) {
	root, err := projectRoot()
	project, ws := os.Getenv("BERIMBAU_PROJECT"), os.Getenv("BERIMBAU_WORKSPACE")
	if err != nil || os.Getenv("BERIMBAU_CONTRACT") == "" || project == "" || ws == "" {
		return root, err
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	if rel, err := filepath.Rel(real(ws), real(root)); err != nil || !filepath.IsLocal(rel) {
		return root, nil
	}
	return project, nil
}
