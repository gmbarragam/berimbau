package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/config"
)

func TestLoadWithoutProject(t *testing.T) {
	const ai = "identity = \"github:ana\"\nmachine = \"laptop\"\n[store]\nkind = \"ai-memory\"\nurl = \"http://127.0.0.1:1\"\nkey_file = \"key\"\n"
	for _, tc := range []struct {
		name, toml, project string
		wantProject         string
		wantErr             string
	}{
		{"no project key, no project", ai, "", "", ""},
		{"no project key, board", ai, "/x/My Board", config.MachineFromHostname("My Board"), ""},
		{"bad project, no project", ai + "project = \"Bad Name\"\n", "", "", "store: project"},
		{"bad project, board", ai + "project = \"Bad Name\"\n", "/x/board", "", "store: project"},
		{"no url, no project", strings.Replace(ai, "url = \"http://127.0.0.1:1\"\n", "", 1), "", "", "url is not set"},
		{"file store, no project", "identity = \"github:ana\"\nmachine = \"laptop\"\n", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.toml), 0o644); err != nil {
				t.Fatal(err)
			}
			c, err := config.Load(path, tc.project)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Store.Kind == "ai-memory" && c.Store.Project != tc.wantProject {
				t.Fatalf("project %q, want %q", c.Store.Project, tc.wantProject)
			}
		})
	}
}
