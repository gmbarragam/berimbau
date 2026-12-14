package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/engine"
)

// copyResult is what copy-store prints: the report, the destination config and the step
// that switches the board over.
type copyResult struct {
	engine.CopyReport
	Config string `json:"config"`
	Next   string `json:"next"`
}

// copyStore copies the board's events into the store of the config.toml it is given. It
// reads that config and never writes it: gh does not run for it.
func copyStore(ctx context.Context, e *engine.Engine, a call) (any, error) {
	root, err := projectRoot()
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(a.pos[0])
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no config file %s", path)
	} else if err != nil {
		return nil, err
	}
	cfg, dest, err := openStore(root, path, false)
	if err != nil {
		return nil, err
	}
	if cfg.Store.ID() == e.StoreID() {
		return nil, fmt.Errorf("the board already uses this store: %s names it", path)
	}
	next, err := switchStep(root, path)
	if err != nil {
		return nil, err
	}
	report, err := e.CopyStore(ctx, dest, cfg.Identity)
	if err != nil {
		return nil, err
	}
	return copyResult{CopyReport: report, Config: path, Next: next}, nil
}

// switchStep says how to make the project at root use the config.toml at path. It names
// the boards.toml read with BERIMBAU_CONFIG unset.
func switchStep(root, path string) (string, error) {
	user, err := config.UserPath()
	if err != nil {
		return "", err
	}
	file := filepath.Join(filepath.Dir(user), "boards.toml")
	reg, err := boards.LoadReal(file)
	if err != nil {
		return "", fmt.Errorf("boards.toml: %w", err)
	}
	root = boards.Real(root)
	next := fmt.Sprintf("the source store is untouched. Next: set config = %q in the [[board]] entry with path = %q in %s", path, root, file)
	if _, ok := reg.Find(root); !ok {
		next = fmt.Sprintf("the source store is untouched. Next: add a [[board]] entry with path = %q and config = %q to %s", root, path, file)
	}
	if os.Getenv("BERIMBAU_CONFIG") != "" {
		next += fmt.Sprintf(". BERIMBAU_CONFIG is set and overrides boards.toml: point it at %s or unset it", path)
	}
	return next, nil
}
