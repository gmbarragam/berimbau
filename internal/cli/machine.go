package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
)

// machineFor is what the board at root shares with the others: the machine's wip, the
// launch lock and the count of the other registered boards' units. entry is what
// boards.toml says of this board, zero when it is not registered or when the registry does
// not load (Elsewhere then reports it). It is read even with no launch lock, so that a
// pause is never lost.
func machineFor(root, configPath string, cfg *config.Config, newRepo NewRepo) (*engine.Machine, boards.Board) {
	wip := cfg.WIP
	var wipErr error
	if configPath != "" {
		// A board with a config of its own still shares the machine's capacity.
		wip, wipErr = machineWIP(root)
	}
	var entry boards.Board
	if reg, err := boards.LoadDefault(); err == nil {
		entry, _ = reg.Find(root)
	}
	lockPath, err := machine.LockPath()
	if err != nil {
		return nil, entry
	}
	return &engine.Machine{WIP: max(wip, 1), LockPath: lockPath, Elsewhere: func(ctx context.Context) (int, error) {
		return machineUsed(ctx, boards.Real(root), newRepo)
	}, Err: wipErr}, entry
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

// machineUsed sums the units the registered boards other than self (a real path) use. It
// writes nothing. A missing board counts 0; one that does not read is an error. A board
// whose board.toml does not load counts the runs it has, 1 unit each.
func machineUsed(ctx context.Context, self string, newRepo NewRepo) (int, error) {
	reg, err := boards.LoadDefault()
	if err != nil {
		return 0, err
	}
	used := 0
	for _, b := range reg.Boards {
		if b.Path == self || !hasBoard(b.Path) {
			continue
		}
		// A board.toml that does not load (the ignored boardErr) does not stop the count:
		// it needs the log fold and the run directories, not the flow, and a run is then
		// weighed at 1 unit. Only a board whose count cannot be read is an error.
		e, _, err := openBoard(b.Path, b.Config, newRepo, false)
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

// openChecked is openBoard with a board.toml that does not load folded into err.
func openChecked(root, configPath string, newRepo NewRepo, fill bool) (*engine.Engine, error) {
	e, boardErr, err := openBoard(root, configPath, newRepo, fill)
	if err == nil && boardErr != nil {
		return nil, boardErr
	}
	return e, err
}
