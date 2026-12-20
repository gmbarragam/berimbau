package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"berimbau/internal/atomicfile"
	"berimbau/internal/backup"
	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
)

// backupResult is what backup prints.
type backupResult struct {
	File     string   `json:"file"`
	Events   int      `json:"events"`
	Cards    int      `json:"cards"`
	Running  []string `json:"running"`   // cards whose run had not ended
	OnlyHere []string `json:"only_here"` // one line per unfinished card whose work is on no remote
}

func (r backupResult) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "backed up %d cards, %d events: %s\n", r.Cards, r.Events, r.File)
	if len(r.Running) > 0 {
		fmt.Fprintf(&b, "running now, so the result of the run is not in it: %s\n", strings.Join(r.Running, ", "))
	}
	if len(r.OnlyHere) > 0 {
		fmt.Fprintf(&b, "a backup has no code, and these unfinished cards have work that is only on this machine:\n  %s\n", strings.Join(r.OnlyHere, "\n  "))
	}
	return b.String()
}

// backupBoard writes the board's events to a new file, readable by its owner only.
func backupBoard(ctx context.Context, e *engine.Engine, a call) (any, error) {
	path, err := filepath.Abs(a.pos[0])
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("%s exists: a backup never replaces a file", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	b, err := e.Backup(ctx)
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	if err := backup.Write(&data, b.File); err != nil {
		return nil, err
	}
	if err := atomicfile.Write(path, data.Bytes(), 0o600); err != nil {
		return nil, err
	}
	onlyHere, err := workOnlyHere(ctx, b.Unfinished)
	if err != nil {
		return nil, err
	}
	return backupResult{path, len(b.Pages), b.Cards, append([]string{}, b.Running...), onlyHere}, nil
}

// workOnlyHere is one line per worktree of cards whose work is on no remote.
func workOnlyHere(ctx context.Context, cards []string) ([]string, error) {
	state, err := machine.StateDir()
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for _, card := range cards {
		dirs, err := filepath.Glob(filepath.Join(state, "trees", "*", card))
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			lines = append(lines, worktreeBlock(ctx, dir)...)
		}
	}
	return lines, nil
}

// restoreResult is what restore prints.
type restoreResult struct {
	engine.Restored
	Next string `json:"next"`
}

// restoreBoard writes the events of a backup into this project's empty board. The board
// is registered and paused before the first event is written, so that no service runs a
// card of half a board, nor one the old machine may still run.
func restoreBoard(ctx context.Context, e *engine.Engine, a call) (any, error) {
	file, err := os.Open(a.pos[0])
	if err != nil {
		return nil, err
	}
	defer file.Close()
	f, err := backup.Read(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a.pos[0], err)
	}
	root, err := projectRoot()
	if err != nil {
		return nil, err
	}
	report, err := e.Restore(ctx, f, func() error { return registerPaused(root) })
	if err != nil {
		return nil, err
	}
	if report.Restored == 0 {
		return restoreResult{report, "every event was already here: nothing changed"}, nil
	}
	next := "the board is paused. Once no other machine runs it: berimbau boards resume . and then berimbau take <card> for each card to go on with"
	if len(f.Running) > 0 {
		next += "\nthese were running when the backup was made, so berimbau stop <card> before its take: " + strings.Join(f.Running, ", ")
	}
	return restoreResult{report, next}, nil
}

func registerPaused(root string) error {
	path, err := boards.DefaultPath()
	if err != nil {
		return err
	}
	reg, err := boards.Load(path)
	if err != nil {
		return err
	}
	added, err := reg.Add(root)
	if err != nil {
		return err
	}
	if paused := reg.SetPaused(root, true); !added && !paused {
		return nil
	}
	return reg.Save()
}
