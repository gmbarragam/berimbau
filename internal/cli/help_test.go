package cli

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// run calls Main with no input and returns its exit code and both outputs.
func run(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = Main(args, strings.NewReader(""), &out, &errb, nil)
	return code, out.String(), errb.String()
}

// commandNames is every command that has help: the two tables Main dispatches from.
func commandNames() []string {
	names := slices.AppendSeq(slices.Collect(maps.Keys(commands)), maps.Keys(ownCommands))
	slices.Sort(names)
	return names
}

func TestEveryCommandHasHelp(t *testing.T) {
	for _, name := range commandNames() {
		t.Run(name, func(t *testing.T) {
			ask := []string{"help", name}
			if slices.Contains(topics, name) {
				// `help <name>` is the topic, so the command's help is `<name> --help`.
				code, topic, errs := run(ask...)
				if code != exitOK || errs != "" || topic != helpText("topic-"+name) || !strings.Contains(topic, "berimbau "+name+" --json") {
					t.Errorf("help %s: exit %d, stderr %q: want the topic, naming the command", name, code, errs)
				}
				ask = []string{name, "--help"}
			}
			code, out, errs := run(ask...)
			if code != exitOK || errs != "" {
				t.Fatalf("%v: exit %d, stderr %q", ask, code, errs)
			}
			first, _, _ := strings.Cut(out, "\n")
			if !strings.HasPrefix(first, "usage: berimbau "+name) {
				t.Errorf("first line %q is not the usage line of %s", first, name)
			}
			if !strings.Contains(out, "\nexample:\n") {
				t.Errorf("help %s has no example", name)
			}
			if cmd, ok := commands[name]; ok {
				if !strings.Contains(first, cmd.args) {
					t.Errorf("usage line %q lacks the arguments %q", first, cmd.args)
				}
				for _, f := range append(strings.Fields(cmd.flags), "json") {
					if !strings.Contains(first, "--"+f) {
						t.Errorf("usage line %q lacks --%s", first, f)
					}
					if !strings.Contains(out, "\n  --"+f) {
						t.Errorf("help %s does not describe --%s", name, f)
					}
				}
			}
			for _, flag := range []string{"--help", "-h"} {
				c, o, e := run(name, flag)
				if c != exitOK || o != out || e != "" {
					t.Errorf("%s %s: exit %d, output differs from help %s", name, flag, c, name)
				}
			}
		})
	}
}

func TestOverview(t *testing.T) {
	code, out, errs := run("help")
	if code != exitOK || errs != "" {
		t.Fatalf("help: exit %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, commandList) {
		t.Error("the overview does not hold the command list")
	}
	if !strings.Contains(out, "\nberimbau help search <words> finds a page by words.\n") {
		t.Error("the overview does not say how to search")
	}
	for _, flag := range []string{"--help", "-h"} {
		if c, o, _ := run(flag); c != exitOK || o != out {
			t.Errorf("%s differs from help", flag)
		}
	}
	for _, name := range commandNames() {
		if !strings.Contains(out, "berimbau "+name) {
			t.Errorf("the overview lists no command %s", name)
		}
	}
}

func TestEveryListedTopicResolves(t *testing.T) {
	_, out, _ := run("help")
	_, after, ok := strings.Cut(out, "topics (")
	if !ok {
		t.Fatal("the overview has no topic list")
	}
	var listed []string
	entry := regexp.MustCompile(`^  (\w+)\s+\S`)
	for _, line := range strings.Split(after, "\n")[1:] {
		m := entry.FindStringSubmatch(line)
		if m == nil {
			break
		}
		listed = append(listed, m[1])
	}
	if !slices.Equal(listed, topics) {
		t.Fatalf("overview lists topics %v, the code knows %v", listed, topics)
	}
	for _, topic := range listed {
		code, text, errs := run("help", topic)
		if code != exitOK || errs != "" || len(text) < 200 {
			t.Errorf("help %s: exit %d, %d bytes, stderr %q", topic, code, len(text), errs)
		}
	}
}

func TestUnknownTopic(t *testing.T) {
	for _, args := range [][]string{{"help", "nope"}, {"help", "../go.mod"}, {"help", "__run"}, {"help", "a", "b"}} {
		code, out, errs := run(args...)
		if code != exitInvalid || out != "" {
			t.Errorf("%v: exit %d, stdout %q", args, code, out)
		}
		for _, topic := range topics {
			if !strings.Contains(errs, "\n  "+topic+"\n") {
				t.Errorf("%v: stderr does not list topic %s: %q", args, topic, errs)
			}
		}
	}
}

// TestStartHelpNamesServeAndService: the first guide teaches the way to keep boards
// running, not only tick --watch.
func TestStartHelpNamesServeAndService(t *testing.T) {
	_, out, _ := run("help", "start")
	for _, want := range []string{"berimbau serve", "berimbau service install"} {
		if !strings.Contains(out, want) {
			t.Errorf("help start does not name %q", want)
		}
	}
}

func TestHelpStartFirstCardPath(t *testing.T) {
	_, out, _ := run("help", "start")
	_, path, ok := strings.Cut(out, "5. A FIRST CARD")
	if !ok {
		t.Fatal("help start has no section 5. A FIRST CARD")
	}
	steps := []string{"berimbau update --yes", "berimbau service install", `berimbau add "`,
		"berimbau status", "berimbau report"}
	last := -1
	for _, step := range steps {
		at := strings.Index(path, step)
		if at <= last {
			t.Errorf("%q first at %d, want it after %d (the order is %q)", step, at, last, steps)
		}
		last = at
	}
	add := strings.Index(path, `berimbau add "`)
	for _, want := range []string{"berimbau serve", "macOS"} {
		if at := strings.Index(path, want); at < 0 || at > add {
			t.Errorf("%q first at %d, want it before add at %d", want, at, add)
		}
	}
}

// TestPreviewIsMarked: README and help config define preview once, and each
// place that names an unproven part says it is preview.
func TestPreviewIsMarked(t *testing.T) {
	const definition = "Preview: it works in tests; it has not been run by a team or with real agy work yet."
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, config, _ := run("help", "config")
	for _, doc := range []struct {
		name, text string
		parts      [][2]string // where a part that names one starts and ends
	}{
		{"README", string(readme), [][2]string{
			{"- A file store by default, an ai-memory store", "\n"},
			{"| an ai-memory server", "\n"},
			{"- Agents per step", "\n"},
			{"| the `agy` CLI", "\n"},
		}},
		{"help config", config, [][2]string{
			{"\n  ai-memory   ", "\n\n"},
			{"\n  kind = \"ai-memory\"", "url "},
			{"harness: agy", "\n"},
		}},
	} {
		// help wraps at 80 columns, so the one line of the definition may wrap there.
		if n := strings.Count(strings.Join(strings.Fields(doc.text), " "), definition); n != 1 {
			t.Errorf("%s has the definition of preview %d times, want 1", doc.name, n)
		}
		for _, p := range doc.parts {
			_, rest, ok := strings.Cut(doc.text, p[0])
			part, _, closed := strings.Cut(rest, p[1])
			if !ok || !closed {
				t.Errorf("%s has no part starting %q", doc.name, p[0])
				continue
			}
			if !strings.Contains(strings.ToLower(part), "preview") {
				t.Errorf("%s does not mark preview: %q", doc.name, p[0]+part)
			}
		}
	}
}

func TestHelpStartInstallSentence(t *testing.T) {
	_, out, _ := run("help", "start")
	text := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"From a release, with no Go needed:", "From source, in a checkout of its repository:"} {
		if !strings.Contains(text, want) {
			t.Errorf("help start does not say %q", want)
		}
	}
	if strings.Contains(text, "From a checkout of its repository. From a release") {
		t.Error("help start has a sentence with no verb before the release install")
	}
}

func TestNoOrphanHelpFiles(t *testing.T) {
	want := map[string]bool{"help/overview.txt": true}
	for _, topic := range topics {
		if topic != "setup" { // docs/agent-setup.md
			want["help/topic-"+topic+".txt"] = true
		}
	}
	for _, name := range commandNames() {
		want["help/cmd-"+name+".txt"] = true
	}
	files, err := fs.Glob(helpFiles, "help/*.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !want[f] {
			t.Errorf("%s is not the help of a topic or command", f)
		}
		delete(want, f)
	}
	for f := range want {
		t.Errorf("%s is missing", f)
	}
}

func TestTextsArePlain(t *testing.T) {
	files, _ := fs.Glob(helpFiles, "help/*.txt")
	for _, f := range files {
		b, _ := helpFiles.ReadFile(f)
		for i, line := range strings.Split(string(b), "\n") {
			switch {
			case len(line) > 80:
				t.Errorf("%s:%d is %d columns", f, i+1, len(line))
			case strings.TrimRight(line, " \t") != line:
				t.Errorf("%s:%d has trailing space", f, i+1)
			case strings.ContainsFunc(line, func(r rune) bool { return r > 126 || r < 32 && r != '\t' }):
				t.Errorf("%s:%d is not plain ASCII", f, i+1)
			}
		}
		if !strings.HasSuffix(string(b), "\n") {
			t.Errorf("%s does not end with a newline", f)
		}
	}
}

// codeConsts reads the string constants the engine and the fold name states with:
// the Status constants of internal/state, and the Reason* and Hold* constants of
// internal/state and internal/engine. A new one is a new line here without anyone
// editing this test.
func codeConsts(t *testing.T) (statuses, reasons, holds []string) {
	t.Helper()
	for _, pkg := range []string{"state", "engine"} {
		dir := filepath.Join("..", pkg)
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no Go files in %s: %v", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, id := range vs.Names {
						if i >= len(vs.Values) {
							continue
						}
						lit, ok := vs.Values[i].(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue // ReasonGate = state.ReasonGate is counted once, in state
						}
						v, _ := strconv.Unquote(lit.Value)
						switch {
						case pkg == "state" && vs.Type != nil && fmtExpr(vs.Type) == "Status":
							statuses = append(statuses, v)
						case strings.HasPrefix(id.Name, "Reason"):
							reasons = append(reasons, v)
						case pkg == "engine" && strings.HasPrefix(id.Name, "Hold"):
							holds = append(holds, v)
						}
					}
				}
			}
		}
	}
	return statuses, reasons, holds
}

func fmtExpr(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func TestFlowHelpNamesEveryEdge(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "engine", "transitions.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	edges := map[string]string{} // constant name to value
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, id := range vs.Names {
			if !strings.HasPrefix(id.Name, "On") || i >= len(vs.Values) {
				continue
			}
			if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				edges[id.Name], _ = strconv.Unquote(lit.Value)
			}
		}
		return true
	})
	if len(edges) < 12 {
		t.Fatalf("read too few edge constants: %v", edges)
	}
	// Only the ON section: `done` is also under NODES.
	_, on, found := strings.Cut(helpText("cmd-flow"), "\nON:")
	if !found {
		t.Fatal("internal/cli/help/cmd-flow.txt has no line starting ON:")
	}
	on, _, _ = strings.Cut(on, "\n\n")
	for _, name := range slices.Sorted(maps.Keys(edges)) {
		v := edges[name]
		if !regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(v) + `\s`).MatchString(on) {
			t.Errorf("internal/cli/help/cmd-flow.txt does not name the edge of engine.%s: add under ON: a line %q",
				name, "  "+v+"  <what moves the card>")
		}
	}
}

func TestCardsTopicNamesEveryStatusAndHold(t *testing.T) {
	statuses, reasons, holds := codeConsts(t)
	// Reasons made at run time: "<phase>_check_<outcome>" in state.checkResult and the
	// agent's own exit 76 in state.runEnded. They are not constants, so they are listed.
	reasons = append(reasons, "enter_check_fail", "enter_check_needs_human", "when_check_needs_human",
		"agent_needs_human", "exit_check_needs_human")
	if len(statuses) < 8 || len(reasons) < 8 || len(holds) < 8 {
		t.Fatalf("read too few constants: %v %v %v", statuses, reasons, holds)
	}
	cards := helpText("topic-cards")
	for _, name := range slices.Concat(statuses, reasons, holds) {
		if !regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(name) + `\s*$`).MatchString(cards) {
			t.Errorf("topic cards has no entry for %q (a line holding only its name, indented two spaces)", name)
		}
	}
}

// commandGroup is one heading of commandList and the command names listed under it.
type commandGroup struct {
	heading string
	names   []string
}

// listedGroups parses commandList: `<group>:` headings, then `  berimbau <name> ...` lines.
func listedGroups(t *testing.T) []commandGroup {
	t.Helper()
	var groups []commandGroup
	heading := regexp.MustCompile(`^[a-z ]+:$`)
	usageLine := regexp.MustCompile(`^  berimbau (\S+)`)
	for _, line := range strings.Split(strings.TrimRight(commandList, "\n"), "\n") {
		m := usageLine.FindStringSubmatch(line)
		switch {
		case line == "  berimbau": // no arguments: the panel, not a command
		case heading.MatchString(line):
			groups = append(groups, commandGroup{heading: strings.TrimSuffix(line, ":")})
		case m != nil && len(groups) > 0:
			last := &groups[len(groups)-1]
			last.names = append(last.names, m[1])
		case m != nil:
			t.Fatalf("usage line %q comes before any heading", line)
		case !strings.HasPrefix(line, "   "):
			t.Fatalf("line %q is neither a heading nor a usage line", line)
		}
	}
	return groups
}

func TestCommandListIsGrouped(t *testing.T) {
	want := []commandGroup{
		{"start and keep a board", []string{"backup", "boards", "copy-store", "init", "notify-desktop", "restore", "serve", "service", "uninstall", "update", "upgrade", "version"}},
		{"move cards", []string{"add", "allow", "assign", "back", "cancel", "move", "ok", "steer", "stop", "take"}},
		{"see", []string{"card", "flow", "graph", "inbox", "lessons", "report", "stats", "status"}},
		{"run by hand", []string{"tick"}},
		{"help", []string{"help"}},
	}
	got := listedGroups(t)
	for _, g := range got {
		if len(g.names) == 0 {
			t.Errorf("group %q has no commands", g.heading)
		}
	}
	if !slices.EqualFunc(got, want, func(a, b commandGroup) bool {
		return a.heading == b.heading && slices.Equal(a.names, b.names)
	}) {
		t.Errorf("command list groups:\n got %v\nwant %v", got, want)
	}
}

func TestCommandListIsSorted(t *testing.T) {
	for _, g := range listedGroups(t) {
		if !slices.IsSorted(g.names) {
			t.Errorf("group %q is not alphabetical: %v", g.heading, g.names)
		}
	}
}

func TestEveryCommandIsInAGroup(t *testing.T) {
	var listed []string
	for _, g := range listedGroups(t) {
		listed = append(listed, g.names...)
	}
	slices.Sort(listed)
	if !slices.Equal(listed, commandNames()) {
		t.Errorf("listed commands %v, want each of %v exactly once", listed, commandNames())
	}
}

func TestOverviewHasNoBoardsParagraph(t *testing.T) {
	const paragraph = "boards lists the boards of this machine"
	if _, out, _ := run("help"); strings.Contains(out, paragraph) {
		t.Errorf("help still has the boards paragraph")
	}
	// The page of the command says it all, so the overview does not repeat it.
	if _, out, _ := run("help", "boards"); out != helpText("cmd-boards") || !strings.Contains(out, "Lists the boards registered") {
		t.Errorf("help boards is not the page of the command:\n%s", out)
	}
}
