package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
)

// machineFor is what the board at root shares with the others: the machine's wip, the
// launch lock and the count of the other registered boards' units. maxWIP is the cap
// boards.toml gives this board, 0 when none or when the registry does not load (the
// error then surfaces in Elsewhere).
func machineFor(root, configPath string, cfg *config.Config, newRepo NewRepo) (*engine.Machine, int) {
	wip := cfg.WIP
	var wipErr error
	if configPath != "" {
		// A board with a config of its own still shares the machine's capacity.
		wip, wipErr = machineWIP(root)
	}
	lockPath, err := machine.LockPath()
	if err != nil {
		return nil, 0
	}
	self := realPath(root)
	maxWIP := 0
	if file, err := boards.DefaultPath(); err == nil {
		if reg, err := boards.Load(file); err == nil {
			for _, b := range reg.Boards {
				if realPath(b.Path) == self {
					maxWIP = b.MaxWIP
				}
			}
		}
	}
	return &engine.Machine{WIP: max(wip, 1), LockPath: lockPath, Elsewhere: func(ctx context.Context) (int, error) {
		return machineUsed(ctx, self, newRepo)
	}, Err: wipErr}, maxWIP
}

// machineWIP is the machine's capacity from its config.toml. A missing file is the
// defaults (wip 1); a file that exists and does not load is an error, and the capacity
// returned with it is 1 so a caller that must go on has a number, never more room.
func machineWIP(root string) (int, error) {
	p, err := config.DefaultPath()
	if err != nil {
		return 1, err
	}
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return 1, nil // no machine config: the defaults
	}
	mc, err := loadNamed(p, root)
	if err != nil {
		return 1, err
	}
	return max(mc.WIP, 1), nil
}

// loadNamed is config.Load whose error names the file.
func loadNamed(p, root string) (*config.Config, error) {
	c, err := config.Load(p, root)
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), "config: ")
		if !strings.Contains(msg, p) {
			msg = p + ": " + msg
		}
		return nil, fmt.Errorf("config: %s", msg)
	}
	return c, nil
}

// machineUsed sums the units the registered boards other than self (a real path; ""
// counts all) use. It reads their runs and logs and writes nothing. A missing board
// counts 0; a registry or board that does not read is an error.
func machineUsed(ctx context.Context, self string, newRepo NewRepo) (int, error) {
	file, err := boards.DefaultPath()
	if err != nil {
		return 0, err
	}
	reg, err := boards.Load(file)
	if err != nil {
		return 0, err
	}
	used := 0
	for _, b := range reg.Boards {
		if self != "" && realPath(b.Path) == self || !hasBoard(b.Path) {
			continue
		}
		e, boardErr, err := openOther(b.Path, b.Config, newRepo)
		if err == nil {
			err = boardErr
		}
		if err != nil {
			return 0, err
		}
		o, err := e.Overview(ctx, false)
		if err != nil {
			return 0, err
		}
		used += o.Used
	}
	return used, nil
}

func realPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p
}
