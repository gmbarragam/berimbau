package cli_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusAndInboxSayCannotRun(t *testing.T) {
	p := newProject(t, "runner = \"r\"\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\" }]\n", map[string]string{"agents/ok": "true"})
	write(t, filepath.Join(p.root, ".berimbau", "runners", "r"),
		"#!/bin/sh\n# berimbau-runner: can-run\necho 'no such tool'\nexit 75\n", 0o755)
	write(t, filepath.Join(p.root, ".berimbau", "agents", "a.md"), "work", 0o644)
	p.autoTake(true)
	var v any
	p.ok(&v, "update", "--yes")
	id := p.newID("a card")

	if out := p.text("status"); !strings.Contains(out, "cannot_run") || !strings.Contains(out, "a: no such tool") {
		t.Errorf("status:\n%s", out)
	}
	var in struct {
		Items []struct {
			Kind, Card, Reason, Detail string
		}
	}
	p.ok(&in, "inbox")
	if len(in.Items) != 1 || in.Items[0].Kind != "blocked" || in.Items[0].Reason != "cannot_run" ||
		in.Items[0].Card != id || in.Items[0].Detail != "a: no such tool" {
		t.Errorf("inbox %+v", in)
	}
	// The kind it is listed under says so in the help topic.
	_, blocked, _ := strings.Cut(p.text("help", "inbox"), "\n  blocked ")
	blocked, _, _ = strings.Cut(blocked, "\n  flow_behind ")
	if !strings.Contains(blocked, "cannot_run") {
		t.Errorf("help inbox, blocked: %q", blocked)
	}
}
