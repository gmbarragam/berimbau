package cli

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"text/template"

	"berimbau/internal/config"
	"berimbau/internal/flow"
)

// The files `berimbau init` writes. board.toml.tmpl is a template, claude/ and none/
// hold one tree each, and claude-runner is a copy of kit/claude/runner (a test keeps
// them equal: go:embed cannot reach outside this package).
//
//go:embed initfiles
var initFiles embed.FS

// ignored are the local data directories of a project: never part of the flow.
var ignored = []string{".berimbau/runs/", ".berimbau/store/"}

// initFile is one file init writes, relative to the project root.
type initFile struct {
	path string
	data []byte
	mode os.FileMode
}

// initPlan is every file `init --runner <runner>` writes under .berimbau/.
func initPlan(runner string) ([]initFile, error) {
	var board bytes.Buffer
	tmpl, err := template.ParseFS(initFiles, "initfiles/board.toml.tmpl")
	if err != nil {
		return nil, err
	}
	if err := tmpl.Execute(&board, struct{ Claude bool }{runner == "claude"}); err != nil {
		return nil, err
	}
	files := []initFile{{".berimbau/board.toml", board.Bytes(), 0o644}}
	err = fs.WalkDir(initFiles, "initfiles/"+runner, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := initFiles.ReadFile(p)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o755)
		if strings.HasSuffix(p, ".md") {
			mode = 0o644
		}
		rel := strings.TrimPrefix(p, "initfiles/"+runner+"/")
		files = append(files, initFile{path.Join(".berimbau", rel), data, mode})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if runner == "claude" {
		data, err := initFiles.ReadFile("initfiles/claude-runner")
		if err != nil {
			return nil, err
		}
		files = append(files, initFile{".berimbau/runners/claude", data, 0o755})
	}
	return files, nil
}

// initCmd runs `berimbau init [--runner claude|none]` in the working directory.
func initCmd(args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("init", command{max: 0, flags: "runner"}, args)
	if err == nil && a.json {
		err = errors.New("init has no --json")
	}
	if err == nil && a.runner != "claude" && a.runner != "none" {
		err = fmt.Errorf("--runner %q must be claude or none", a.runner)
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau init: %v\nusage: berimbau init [--runner claude|none]\n", err)
		return exitInvalid
	}
	wd, err := os.Getwd()
	if err == nil {
		err = initBoard(context.Background(), wd, a.runner, stdout, newRepo)
	}
	return exitCode(stderr, "init", err)
}

func initBoard(ctx context.Context, dir, runner string, stdout io.Writer, newRepo NewRepo) error {
	if found, err := findProject(dir); err == nil {
		return fmt.Errorf("%s already has a .berimbau/: init never overwrites a board", found)
	}
	local, err := newRepo(dir).Local(ctx)
	if err != nil {
		return err
	}
	if local.Problem == flow.NotGit {
		return fmt.Errorf("%s is not in a git repository: run git init first, a board is versioned with the code", dir)
	}
	files, err := initPlan(runner)
	if err != nil {
		return err
	}
	if err := writeInitFiles(dir, files); err != nil {
		os.RemoveAll(filepath.Join(dir, ".berimbau"))
		return err
	}
	if err := ignoreLocalData(filepath.Join(dir, ".gitignore")); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "created .berimbau/ with runner %s:\n", runner)
	for _, f := range files {
		fmt.Fprintf(stdout, "  %s\n", f.path)
	}
	fmt.Fprint(stdout, nextSteps(runner))
	return nil
}

func writeInitFiles(dir string, files []initFile) error {
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			return err
		}
	}
	return nil
}

// ignoreLocalData adds the lines of ignored that .gitignore lacks, creating it.
func ignoreLocalData(file string) error {
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(old), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var add strings.Builder
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		add.WriteString("\n")
	}
	for _, l := range ignored {
		if !have[l] {
			add.WriteString(l + "\n")
		}
	}
	if add.Len() == 0 || add.String() == "\n" {
		return nil
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(add.String())
	return errors.Join(err, f.Close())
}

func nextSteps(runner string) string {
	var b strings.Builder
	b.WriteString("\n.gitignore now ignores .berimbau/runs/ and .berimbau/store/.\n")
	if path, err := config.DefaultPath(); err == nil {
		if _, err := os.Stat(path); err != nil {
			fmt.Fprintf(&b, "\nfirst, say who you are: %s needs the line\n  identity = \"github:your-login\"\n(berimbau help config)\n", path)
		}
	}
	if runner == "claude" {
		b.WriteString("\nThe agents run the claude CLI, which needs python3 and a login: that costs money. To\n" +
			"see a card go through for free, run init --runner none in another repository.\n")
	}
	b.WriteString(`
next:
  git add .berimbau .gitignore && git commit -m "add berimbau board"
  berimbau update --yes           make the committed board the active flow
  berimbau new "<title>" --take   create a card and run it from this checkout
  berimbau tick --watch           keep it moving until it waits for you
  berimbau approve <card>         pass the gate at the review step
`)
	return b.String()
}
