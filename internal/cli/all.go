package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"berimbau/internal/boards"
	"berimbau/internal/store"
)

// boardRead is what status --all or inbox --all found at one registered path.
type boardRead struct {
	path    string
	missing bool
	err     error
	out     any // engine.Overview or []engine.InboxItem
}

// allBoards is status --all and inbox --all: it reads every registered board, in file
// order. A board that is gone or does not read shows as such and never stops the others.
func allBoards(name string, a call, stdout, stderr io.Writer, newRepo NewRepo) int {
	file, err := boards.DefaultPath()
	var reg *boards.Registry
	if err == nil {
		reg, err = boards.Load(file)
	}
	if err != nil {
		return exitCode(stderr, name, err)
	}
	var reads []boardRead
	for _, b := range reg.Boards {
		reads = append(reads, readBoard(name, a, b, newRepo))
	}
	code := exitOK
	for _, r := range reads {
		switch {
		case r.err == nil:
		case errors.Is(r.err, store.ErrUnavailable):
			code = exitUnavailable
		case code == exitOK:
			code = exitInvalid
		}
	}
	if err := renderAll(stdout, reads, a.json); err != nil {
		return exitCode(stderr, name, err)
	}
	return code
}

func readBoard(name string, a call, b boards.Board, newRepo NewRepo) boardRead {
	r := boardRead{path: b.Path}
	if !hasBoard(b.Path) {
		r.missing = true
		return r
	}
	e, boardErr, err := openAt(b.Path, b.Config, newRepo)
	if err == nil {
		err = boardErr
	}
	if err != nil {
		r.err = err
		return r
	}
	if name == "status" {
		r.out, r.err = e.Overview(context.Background(), a.mine)
	} else {
		r.out, r.err = e.Inbox(context.Background())
	}
	return r
}

// hasBoard reports whether the project at path has a .berimbau/ directory.
func hasBoard(path string) bool {
	fi, err := os.Stat(filepath.Join(path, ".berimbau"))
	return err == nil && fi.IsDir()
}

func renderAll(w io.Writer, reads []boardRead, asJSON bool) error {
	if asJSON {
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
					item[k] = v
				}
			}
			list = append(list, item)
		}
		return render(w, boardsJSON{list}, true)
	}
	if len(reads) == 0 {
		_, err := fmt.Fprintln(w, "no boards registered (berimbau init registers one)")
		return err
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
				err = render(w, r.out, false)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// boardsJSON is the --json output of status --all and inbox --all.
type boardsJSON struct {
	Boards []any `json:"boards"`
}
