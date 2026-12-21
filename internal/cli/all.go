package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/store"
)

// boardRead is what status --all or inbox --all found at one registered path.
type boardRead struct {
	path    string
	missing bool
	err     error
	out     any // engine.Overview, []engine.InboxItem or pausedInbox
}

// allBoards is status --all and inbox --all: it reads every registered board, in file
// order. A board that is gone or does not read shows as such and never stops the others.
func allBoards(ctx context.Context, name string, a call, stdout, stderr io.Writer, newRepo NewRepo) int {
	reads, err := printBoards(ctx, name, a, stdout, newRepo)
	if err != nil {
		return exitCode(stderr, name, err)
	}
	code := exitOK
	for _, r := range reads {
		code = codeOfBoard(code, r.err)
	}
	return code
}

// printBoards reads every registered board and prints them. The error is one that is
// about no board: boards.toml or the output.
func printBoards(ctx context.Context, name string, a call, stdout io.Writer, newRepo NewRepo) ([]boardRead, error) {
	reg, err := boards.LoadDefault()
	if err != nil {
		return nil, err
	}
	var reads []boardRead
	for _, b := range reg.Boards {
		reads = append(reads, readBoard(ctx, name, a, b, newRepo))
	}
	var mi *machineInfo
	if name == "status" {
		mi = &machineInfo{}
		for _, r := range reads {
			if o, ok := r.out.(engine.Overview); ok && r.err == nil {
				mi.Used += o.Used
			}
		}
		if wip, err := machineWIP(""); err != nil {
			mi.Error = err.Error()
		} else {
			mi.WIP = wip
		}
	}
	return reads, renderAll(stdout, reads, mi, a)
}

// codeOfBoard is the exit code of a command that read every board, after one more whose
// read ended in err: a store that is unavailable wins over any other failure.
func codeOfBoard(code int, err error) int {
	switch {
	case err == nil:
	case errors.Is(err, store.ErrUnavailable):
		return exitUnavailable
	case code == exitOK:
		return exitInvalid
	}
	return code
}

func readBoard(ctx context.Context, name string, a call, b boards.Board, newRepo NewRepo) boardRead {
	r := boardRead{path: b.Path}
	if !hasBoard(b.Path) {
		r.missing = true
		return r
	}
	e, err := openChecked(b.Path, b.Config, newRepo, false)
	if err != nil {
		r.err = err
		return r
	}
	if name == "status" {
		r.out, r.err = e.Overview(ctx, a.mine)
	} else {
		r.out, r.err = inboxOf(ctx, e)
	}
	return r
}

// hasBoard reports whether the project at path has a .berimbau/ directory.
func hasBoard(path string) bool {
	fi, err := os.Stat(filepath.Join(path, ".berimbau"))
	return err == nil && fi.IsDir()
}

// machineInfo is the units the registered boards use of the machine's wip.
type machineInfo struct {
	Used  int    `json:"used"`
	WIP   int    `json:"wip"`
	Error string `json:"error,omitempty"` // the machine's config.toml does not load; WIP is then 0
}

func renderAll(w io.Writer, reads []boardRead, mi *machineInfo, a call) error {
	if a.json {
		list := []any{}
		for _, r := range reads {
			item := map[string]any{"path": r.path}
			switch {
			case r.missing:
				item["missing"] = true
			case r.err != nil:
				item["error"] = r.err.Error()
			default:
				for k, v := range jsonOf(r.out).(map[string]any) {
					if k != "v" { // the version is the whole output's, not each board's
						item[k] = v
					}
				}
			}
			list = append(list, item)
		}
		return render(w, boardsJSON{V: jsonVersion, Boards: list, Machine: mi}, true)
	}
	if len(reads) == 0 {
		if _, err := fmt.Fprintln(w, "no boards registered (berimbau init registers one)"); err != nil {
			return err
		}
		return machineLine(w, mi)
	}
	for _, r := range reads {
		var err error
		switch {
		case r.missing:
			_, err = fmt.Fprintf(w, "%s: missing (no .berimbau/ there)\n", r.path)
		case r.err != nil:
			_, err = fmt.Fprintf(w, "%s: error: %v\n", r.path, r.err)
		default:
			if _, err = fmt.Fprintln(w, r.path); err == nil {
				err = showStatus(w, r.out, a)
			}
		}
		if err != nil {
			return err
		}
	}
	return machineLine(w, mi)
}

func machineLine(w io.Writer, mi *machineInfo) error {
	if mi == nil {
		return nil
	}
	if mi.Error != "" {
		_, err := fmt.Fprintf(w, "machine (wip %d/?): error: %s\n", mi.Used, mi.Error)
		return err
	}
	_, err := fmt.Fprintf(w, "machine (wip %d/%d)\n", mi.Used, mi.WIP)
	return err
}

// boardsJSON is the --json output of status --all and inbox --all; only status has
// the machine.
type boardsJSON struct {
	V       int          `json:"v"`
	Boards  []any        `json:"boards"`
	Machine *machineInfo `json:"machine,omitempty"`
}
