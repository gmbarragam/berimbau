package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// texts applies each mutant of src and returns the mutated sources of one operator.
func apply(t *testing.T, src, operator string) []string {
	t.Helper()
	var out []string
	for _, m := range mutants([]byte(src), "x.go") {
		if m.Operator == operator {
			out = append(out, string(m.apply([]byte(src))))
		}
	}
	return out
}

func TestMutantsEqFlip(t *testing.T) {
	got := apply(t, "package p\nfunc f(a, b int) bool { return a == b }\n", "eq-flip")
	if len(got) != 1 || !strings.Contains(got[0], "a != b") {
		t.Fatalf("== gave %q", got)
	}
	got = apply(t, "package p\nfunc f(a, b int) bool { return a != b }\n", "eq-flip")
	if len(got) != 1 || !strings.Contains(got[0], "a == b") {
		t.Fatalf("!= gave %q", got)
	}
}

func TestMutantsCmpFlip(t *testing.T) {
	for op, want := range map[string]string{"<": "<=", "<=": "<", ">": ">=", ">=": ">"} {
		got := apply(t, "package p\nfunc f(a, b int) bool { return a "+op+" b }\n", "cmp-flip")
		if len(got) != 1 || !strings.Contains(got[0], "a "+want+" b") {
			t.Errorf("%s gave %q, want one with %s", op, got, want)
		}
	}
}

func TestMutantsLogicFlip(t *testing.T) {
	got := apply(t, "package p\nfunc f(a, b bool) bool { return a && b }\n", "logic-flip")
	if len(got) != 1 || !strings.Contains(got[0], "a || b") {
		t.Fatalf("&& gave %q", got)
	}
	got = apply(t, "package p\nfunc f(a, b bool) bool { return a || b }\n", "logic-flip")
	if len(got) != 1 || !strings.Contains(got[0], "a && b") {
		t.Fatalf("|| gave %q", got)
	}
}

func TestMutantsBoolLiteral(t *testing.T) {
	got := apply(t, "package p\nvar x = true\n", "bool-lit")
	if len(got) != 1 || !strings.Contains(got[0], "x = false") {
		t.Fatalf("true gave %q", got)
	}
	got = apply(t, "package p\nvar x = false\n", "bool-lit")
	if len(got) != 1 || !strings.Contains(got[0], "x = true") {
		t.Fatalf("false gave %q", got)
	}
}

func TestMutantsDropErrReturn(t *testing.T) {
	got := apply(t, "package p\nfunc f() error {\n\tvar err error\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n", "drop-err-return")
	if len(got) != 1 {
		t.Fatalf("got %d mutants", len(got))
	}
	if strings.Contains(got[0], "return err") {
		t.Errorf("the return survived:\n%s", got[0])
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "x.go", got[0], 0); err != nil {
		t.Errorf("the mutant does not parse: %v", err)
	}
	two := "package p\nfunc f() {\n\tvar err error\n\tif err != nil {\n\t\tprintln()\n\t\treturn\n\t}\n}\n"
	if got := apply(t, two, "drop-err-return"); len(got) != 0 {
		t.Errorf("a two-statement body gave %q", got)
	}
	eq := "package p\nfunc f() {\n\tvar err error\n\tif err == nil {\n\t\treturn\n\t}\n}\n"
	if got := apply(t, eq, "drop-err-return"); len(got) != 0 {
		t.Errorf("err == nil gave %q", got)
	}
}

func TestMutantsZeroReturn(t *testing.T) {
	src := "package p\nfunc f() (int, error) { return 1, nil }\n"
	got := apply(t, src, "zero-return")
	if len(got) != 1 || !strings.Contains(got[0], "return 0, nil;") {
		t.Fatalf("got %q", got)
	}
	types := "package p\nfunc g() (string, bool, *int, []int, map[int]int, T, [2]int) { return }\ntype T struct{}\n"
	got = apply(t, types, "zero-return")
	if len(got) != 1 || !strings.Contains(got[0], `return "", false, nil, nil, nil, *new(T), *new([2]int);`) {
		t.Fatalf("got %q", got)
	}
	for name, src := range map[string]string{
		"no result":    "package p\nfunc f() { }\n",
		"named result": "package p\nfunc f() (n int) { return }\n",
		"main":         "package main\nfunc main() { }\n",
		"init":         "package p\nfunc init() { }\n",
		"TestMain":     "package p\nfunc TestMain() int { return 1 }\n",
	} {
		if got := apply(t, src, "zero-return"); len(got) != 0 {
			t.Errorf("%s gave %q", name, got)
		}
	}
}

func TestMutantsEmptyAndTestFiles(t *testing.T) {
	if got := mutants(nil, "x.go"); len(got) != 0 {
		t.Errorf("empty source gave %v", got)
	}
	if got := mutants([]byte("package p\nvar x = 1\n"), "x.go"); len(got) != 0 {
		t.Errorf("no operators gave %v", got)
	}
	dir := t.TempDir()
	for name, src := range map[string]string{
		"a.go":      "package p\nfunc a(x int) bool { return x == 1 }\n",
		"a_test.go": "package p\nfunc b(x int) bool { return x == 2 }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := newRunner(dir, 0, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if len(r.mutants) == 0 {
		t.Fatal("no mutants in a.go")
	}
	for _, m := range r.mutants {
		if strings.HasSuffix(m.File, "_test.go") {
			t.Errorf("mutated a test file: %v", m)
		}
	}
}

func TestMutantsAreStable(t *testing.T) {
	src := []byte("package p\nfunc f(a, b int) (bool, error) { if a < b && true { return a == b, nil }; return false, nil }\n")
	first, second := mutants(src, "x.go"), mutants(src, "x.go")
	if len(first) < 4 || !reflect.DeepEqual(first, second) {
		t.Fatalf("not stable:\n%v\n%v", first, second)
	}
	for i, m := range first {
		if m.ID != i+1 {
			t.Errorf("mutant %d has id %d", i, m.ID)
		}
	}
}

func TestSampleIsSeeded(t *testing.T) {
	var ms []Mutant
	for i := 1; i <= 10; i++ {
		ms = append(ms, Mutant{ID: i})
	}
	a, b, c := sample(ms, 3, 7), sample(ms, 3, 7), sample(ms, 3, 8)
	if len(a) != 3 || !reflect.DeepEqual(a, b) {
		t.Errorf("the same seed gave %v and %v", a, b)
	}
	if reflect.DeepEqual(a, c) {
		t.Errorf("seeds 7 and 8 gave the same %v", a)
	}
	if !slices.IsSortedFunc(a, func(x, y Mutant) int { return x.ID - y.ID }) {
		t.Errorf("not in id order: %v", a)
	}
	if got := sample(ms, 50, 1); len(got) != 10 {
		t.Errorf("n=50 gave %d", len(got))
	}
	none := sample(ms, 0, 1)
	if len(none) != 0 {
		t.Errorf("n=0 gave %d", len(none))
	}
	if s := summarize(nil, nil); len(s.PerTest)+len(s.Survivors)+len(s.ZeroUnique) != 0 {
		t.Errorf("an empty summary has %v", s)
	}
}

func TestParseTestJSON(t *testing.T) {
	stream := `{"Action":"run","Test":"TestA"}
{"Action":"run","Test":"TestA/sub"}
{"Action":"fail","Test":"TestA/sub"}
{"Action":"fail","Test":"TestA"}
{"Action":"pass","Test":"TestC"}
{"Action":"fail","Test":"TestB"}
{"Action":"fail","Test":"TestB"}
{"Action":"fail","Package":"p"}
`
	failed, built := parseTestJSON(strings.NewReader(stream))
	if !reflect.DeepEqual(failed, []string{"TestA", "TestB"}) || built {
		t.Errorf("got %v, %v", failed, built)
	}
	build := "# p\nx.go:3: undefined: y\n{\"Action\":\"output\",\"Output\":\"FAIL\\tp [build failed]\\n\"}\n{\"Action\":\"fail\",\"Package\":\"p\"}\n"
	failed, built = parseTestJSON(strings.NewReader(build))
	if len(failed) != 0 || !built {
		t.Errorf("build failure: got %v, %v", failed, built)
	}
	if failed, built := parseTestJSON(strings.NewReader("")); len(failed) != 0 || built {
		t.Errorf("empty stream: got %v, %v", failed, built)
	}
	// A package that fails with no compiler output is a dead test binary, not a build failure.
	if _, built := parseTestJSON(strings.NewReader(`{"Action":"fail","Package":"p"}` + "\n")); built {
		t.Error("a bare package failure is not a build failure")
	}
}

func mut(id int) Mutant {
	return Mutant{ID: id, File: "x.go", Line: id, Operator: "eq-flip"}
}

func TestSummarizeUniqueKills(t *testing.T) {
	results := []Result{
		{mut(1), "killed", []string{"A"}},
		{mut(2), "killed", []string{"A", "B"}},
		{mut(3), "survived", nil},
		{mut(4), "killed", nil},
	}
	s := summarize(results, []string{"A", "B", "C"})
	want := []TestRow{{"A", 2, 1}, {"B", 1, 0}, {"C", 0, 0}}
	if !reflect.DeepEqual(s.PerTest, want) {
		t.Errorf("per test %v, want %v", s.PerTest, want)
	}
	if len(s.Survivors) != 1 || s.Survivors[0].ID != 3 {
		t.Errorf("survivors %v", s.Survivors)
	}
	if !reflect.DeepEqual(s.ZeroUnique, []string{"B", "C"}) {
		t.Errorf("zero unique %v", s.ZeroUnique)
	}
}

func TestSummarizeSkipsNotViable(t *testing.T) {
	s := summarize([]Result{{mut(1), "notviable", []string{"A"}}}, []string{"A"})
	if len(s.Survivors) != 0 || s.PerTest[0].Kills != 0 || s.PerTest[0].Unique != 0 {
		t.Errorf("a not viable mutant counted: %+v", s)
	}
}

func TestReportFormat(t *testing.T) {
	results := []Result{
		{Mutant{ID: 1, File: "x.go", Line: 4, Operator: "eq-flip"}, "killed", []string{"A", "B"}},
		{Mutant{ID: 2, File: "x.go", Line: 9, Operator: "bool-lit"}, "survived", nil},
	}
	var b strings.Builder
	writeReport(&b, results, summarize(results, []string{"A", "B", "C"}))
	want := "id\tfile:line\toperator\tstatus\tkilled_by\n" +
		"1\tx.go:4\teq-flip\tkilled\tA,B\n" +
		"2\tx.go:9\tbool-lit\tsurvived\t\n" +
		"\n# per test\nA\t1\t0\nB\t1\t0\nC\t0\t0\n" +
		"\n# survivors\nx.go:9\tbool-lit\n" +
		"\n# zero unique kills\nA\nB\nC\n"
	if b.String() != want {
		t.Errorf("got:\n%q\nwant:\n%q", b.String(), want)
	}
}
