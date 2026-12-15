package cli

import (
	"io/fs"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// allowedBy reports whether cmd matches a Bash rule in allow, like Claude
// Code's `Bash(prefix *)` rules: a rule ending in " *" matches the prefix
// followed by a space and anything; a rule without "*" matches exactly.
// Entries that are not Bash rules never match.
func allowedBy(allow []string, cmd string) bool {
	for _, rule := range allow {
		rule = strings.TrimSpace(rule)
		if !strings.HasPrefix(rule, "Bash(") || !strings.HasSuffix(rule, ")") {
			continue
		}
		pat := strings.TrimSuffix(strings.TrimPrefix(rule, "Bash("), ")")
		if prefix, ok := strings.CutSuffix(pat, " *"); ok {
			if strings.HasPrefix(cmd, prefix+" ") {
				return true
			}
		} else if pat == cmd {
			return true
		}
	}
	return false
}

var backticked = regexp.MustCompile("`([^`]+)`")

// namedCommands collects every backticked span of body that starts with
// "git " or "sh ".
func namedCommands(body string) []string {
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(body, -1) {
		span := strings.Join(strings.Fields(m[1]), " ")
		if strings.HasPrefix(span, "git ") || strings.HasPrefix(span, "sh ") {
			out = append(out, span)
		}
	}
	return out
}

// splitTemplate returns the allow rules of the front matter and the body.
func splitTemplate(text string) (allow []string, body string) {
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return nil, text
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return nil, text
	}
	for _, line := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(line, "allow:"); ok {
			for _, r := range strings.Split(v, ",") {
				if r = strings.TrimSpace(r); r != "" {
					allow = append(allow, r)
				}
			}
		}
	}
	return allow, body
}

// uncoveredCommands returns the git and sh commands the template names that
// its allow line does not permit.
func uncoveredCommands(text string) []string {
	allow, body := splitTemplate(text)
	var bad []string
	for _, c := range namedCommands(body) {
		if !allowedBy(allow, c) {
			bad = append(bad, c)
		}
	}
	return bad
}

func TestAgentTemplatesNameOnlyAllowedCommands(t *testing.T) {
	n := 0
	err := fs.WalkDir(initFiles, "initfiles", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(p, "/agents/") || !strings.HasSuffix(p, ".md") {
			return err
		}
		n++
		data, err := initFiles.ReadFile(p)
		if err != nil {
			return err
		}
		for _, c := range uncoveredCommands(string(data)) {
			t.Errorf("%s names %q, which its allow line does not permit", p, c)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no agent templates found")
	}
}

func TestAllowedByPrefixRule(t *testing.T) {
	allow := []string{"Bash(git switch *)"}
	for cmd, want := range map[string]bool{
		"git switch card/ab12cd34":    true,
		"git switch -c card/ab12cd34": true,
		"git switch":                  false,
		"git switched x":              false,
	} {
		if got := allowedBy(allow, cmd); got != want {
			t.Errorf("allowedBy(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestAllowedByExactRule(t *testing.T) {
	allow := []string{"Bash(git status)"}
	if !allowedBy(allow, "git status") {
		t.Error("exact command should match")
	}
	if allowedBy(allow, "git status -s") {
		t.Error("longer command should not match an exact rule")
	}
}

func TestAllowedByIgnoresNonBashEntries(t *testing.T) {
	if allowedBy([]string{"Read", "Edit"}, "git status") {
		t.Error("non-Bash entries must not allow commands")
	}
}

func TestCheckoutBIsDenied(t *testing.T) {
	data, err := initFiles.ReadFile("initfiles/shared/claude/agents/builder.md")
	if err != nil {
		t.Fatal(err)
	}
	allow, _ := splitTemplate(string(data))
	if allowedBy(allow, "git checkout -B card/x") {
		t.Error("git checkout -B should be denied")
	}
	if !allowedBy(allow, "git checkout -b card/x") {
		t.Error("git checkout -b should be allowed")
	}
}

func TestNamedCommandsFindsBacktickedGitAndSh(t *testing.T) {
	got := namedCommands("run `git switch x` and `sh a/b` and `ls`")
	want := []string{"git switch x", "sh a/b"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := namedCommands(""); len(got) != 0 {
		t.Errorf("empty body: got %q", got)
	}
	if got := namedCommands("git switch x and sh a"); len(got) != 0 {
		t.Errorf("no backticks: got %q", got)
	}
}

const builderFront = "---\nharness: claude\nallow: Read, Bash(git switch *), Bash(git checkout -b *)\n---\n"

func TestTemplateWithCheckoutBFails(t *testing.T) {
	got := uncoveredCommands(builderFront + "1. Run `git checkout -B card/<id8>`.\n")
	if !reflect.DeepEqual(got, []string{"git checkout -B card/<id8>"}) {
		t.Errorf("got %q", got)
	}
	if got := uncoveredCommands(builderFront + "1. Run `git switch -c card/<id8>`.\n"); len(got) != 0 {
		t.Errorf("got %q, want none", got)
	}
}

func TestTemplateWithNoBashRulesNamingGitFails(t *testing.T) {
	got := uncoveredCommands("---\nallow: Read\n---\nRun `git status`.\n")
	if !reflect.DeepEqual(got, []string{"git status"}) {
		t.Errorf("got %q", got)
	}
}

func TestTemplateWithoutAllowLine(t *testing.T) {
	got := uncoveredCommands("---\nharness: claude\n---\nRun `sh x`.\n")
	if !reflect.DeepEqual(got, []string{"sh x"}) {
		t.Errorf("got %q", got)
	}
}
