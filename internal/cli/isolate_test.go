package cli

import (
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// isolatedVar names the one test a child of isolate runs.
const isolatedVar = "CLI_TEST_ISOLATED"

// Isolate is isolate for the tests in package cli_test.
var Isolate = isolate

// isolate lets a test that sets the working directory, the environment or a package
// variable run beside the others: it runs that test alone in its own copy of the test
// binary and reports false, and in that copy it reports true. Use it first:
//
//	if !isolate(t) {
//		return
//	}
func isolate(t *testing.T) bool {
	t.Helper()
	if os.Getenv(isolatedVar) == t.Name() {
		return true
	}
	t.Parallel()
	args := []string{"-test.run=^" + t.Name() + "$", "-test.v"}
	if end, ok := t.Deadline(); ok {
		args = append(args, "-test.timeout="+time.Until(end).String())
	}
	// The flags that change what the test does go to the child too. Coverage flags do
	// not: the child would overwrite the parent's profile.
	if testing.Short() {
		args = append(args, "-test.short")
	}
	if f := flag.Lookup("test.failfast"); f != nil && f.Value.String() == "true" {
		args = append(args, "-test.failfast")
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	// A state directory of its own: the launch lock and the wake file are there, and
	// one test's card would wake another's watch.
	cmd.Env = append(os.Environ(), isolatedVar+"="+t.Name(), "XDG_STATE_HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	switch {
	case err != nil:
		t.Fatalf("%s in its own process: %v\n%s", t.Name(), err, out)
	case strings.Contains(string(out), "--- SKIP: "+t.Name()+" "):
		t.Skipf("skipped in its own process:\n%s", out)
	case !strings.Contains(string(out), "--- PASS: "+t.Name()+" "):
		t.Fatalf("%s did not run in its own process:\n%s", t.Name(), out)
	}
	return false
}
