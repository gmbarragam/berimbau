package cli

import (
	"context"
	"path/filepath"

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
	if configPath != "" {
		// A board with a config of its own still shares the machine's capacity.
		if p, err := config.DefaultPath(); err == nil {
			if mc, err := config.Load(p, root); err == nil {
				wip = mc.WIP
			}
		}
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
	}}, maxWIP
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
		e, boardErr, err := openAt(b.Path, b.Config, newRepo)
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
