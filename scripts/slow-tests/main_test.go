package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlowTestsMedian(t *testing.T) {
	t.Parallel()
	all := map[string]*timing{}
	for _, run := range [][]float64{{1, 5, 2, 2}, {9, 1, 2, 2}, {2, 4, 2, 2}} {
		var in strings.Builder
		for i, name := range []string{"TestA", "TestB", "TestD", "TestC"} {
			fmt.Fprintf(&in, `{"Action":"pass","Test":%q,"Elapsed":%g}`+"\n", name, run[i])
		}
		in.WriteString(`{"Action":"pass","Test":"TestA/sub","Elapsed":99}` + "\n")
		in.WriteString(`{"Action":"pass","Elapsed":99}` + "\n")
		read(strings.NewReader(in.String()), "p", all)
	}
	var got []string
	for _, x := range slowest(all, 10) {
		got = append(got, fmt.Sprintf("%s=%g", x.test, x.median()))
	}
	// A: 1 9 2, B: 5 1 4, C and D tie at 2.
	if want := "TestB=4 TestA=2 TestC=2 TestD=2"; strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

// module writes a throwaway module and makes it the working directory.
func module(t *testing.T, test string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":    "module fake\n\ngo 1.24\n",
		"x_test.go": "package fake\n\nimport \"testing\"\n\n" + test,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
}

func TestSlowTestsLimits(t *testing.T) {
	module(t, "func TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\n")
	var out, errb strings.Builder
	if code := run([]string{"--count", "1", "--top", "50", "."}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, name := range []string{"TestOne", "TestTwo"} {
		if !strings.Contains(out.String(), name) {
			t.Errorf("no %s in:\n%s", name, out.String())
		}
	}
	for _, args := range [][]string{{"--count", "0", "."}, {"--top", "0", "."}, {}} {
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
	}
}

func TestSlowTestsFailedRun(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"failing test":  {"func TestBroken(t *testing.T) { t.Fail() }\n", "TestBroken"},
		"build failure": {"func TestBroken(t *testing.T) { nope() }\n", "undefined: nope"},
	} {
		t.Run(name, func(t *testing.T) {
			module(t, c.src)
			var out, errb strings.Builder
			if code := run([]string{"--count", "1", "."}, &out, &errb); code != 1 || !strings.Contains(errb.String(), c.want) {
				t.Fatalf("exit %d, stderr:\n%s", code, errb.String())
			}
		})
	}
}
