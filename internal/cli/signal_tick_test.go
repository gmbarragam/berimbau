package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A signal that arrives while a tick waits on a check ends the command after that tick:
// the check is still recorded. The check signals the ticking process, by its pid.
func TestSignalDuringATickLetsItFinish(t *testing.T) {
	for _, args := range [][]string{{"tick", "--watch", "--interval", "1s"}, {"serve", "--interval", "1s"}} {
		t.Run(args[0], func(t *testing.T) {
			p := newProject(t, checked, map[string]string{"agents/ok": "true",
				"checks/fine": fmt.Sprintf("kill -TERM %d\nsleep 1", os.Getpid())})
			p.run("update", "--yes")
			var c card
			p.ok(&c, "add", "hello")
			if args[0] == "serve" {
				// boards.toml sits beside the config the test points at.
				write(t, filepath.Join(p.root, "boards.toml"),
					"[[board]]\npath = \""+p.root+"\"\nconfig = \""+filepath.Join(p.root, "config.toml")+"\"\n", 0o644)
			}
			done := make(chan struct{})
			var out, errOut string
			var code int
			go func() {
				defer close(done)
				out, errOut, code = p.run(args...)
			}()
			select {
			case <-done:
			case <-time.After(60 * time.Second):
				t.Fatal("the signal did not end the command")
			}
			if code != 0 || strings.Contains(errOut, "context canceled") {
				t.Fatalf("exit %d\n%s%s", code, out, errOut)
			}
		})
	}
}
