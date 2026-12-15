package report_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/report"
)

// fix is one run of the fixer and the review that judged it.
func (s *story) fix(summary, verdict, findings string) {
	run := s.launch("fixer", nil)
	s.end(run, "done", 60_000, []event.Usage{opus(0.1, 1000, 100)}, map[string]string{"summary": summary, "changes": "diff of " + summary[:6]})
	s.check(run, "review", 0, verdict, 5_000, findings)
}

func (s *story) validate(summary, checkName string) {
	s.enter("validate", "validation")
	run := s.launch("validator", nil)
	s.end(run, "done", 1_000, nil, map[string]string{"summary": summary})
	s.check(nil, checkName, 0, "pass", 1_000, "")
}

// manyRuns is a card that went round many times: about 25 runs over plan, fix and
// validate, review findings of 40 KB, a parked card a person rejected, a final pass.
func manyRuns(t *testing.T) eventlog.History {
	s := newStory(t, "plan", "plan")
	s.plan()
	summary := func(i int) string { return fmt.Sprintf("run%03d %s", i, strings.Repeat("worked. ", 500)) }
	findings := func(i int) string { return fmt.Sprintf("finding %d\n%s", i, strings.Repeat("still wrong\n", 3400)) }
	for i := range 2 {
		s.fix(summary(i), "fail", findings(i))
	}
	s.event(engineActor, event.Parked, nil, event.ParkedData{Status: "awaiting_human", Reason: "attempts_exhausted"},
		map[string]string{"detail": "2 attempts used"})
	c := s.card()
	s.event(ana, event.Rejected, nil, event.RejectedData{Epoch: c.Epoch, From: "fix", To: "fix", Role: "execution"},
		map[string]string{"reason": "Use the shared escaper instead."})
	for i := 2; i < 19; i++ {
		s.fix(summary(i), "fail", "not yet")
	}
	s.fix(summary(19), "pass", "")
	s.validate("first validation", "first-tests")
	s.enter("fix", "execution")
	for i := 20; i < 22; i++ {
		s.fix(summary(i), "fail", "not yet")
	}
	s.fix("run022 the last fix", "pass", "")
	s.validate("the last validation", "last-tests")
	s.done()
	return s.h
}

// unbalanced is the fence b leaves open, or "".
func unbalanced(b []byte) string {
	open := ""
	for line := range strings.Lines(string(b)) {
		bare := strings.TrimSuffix(line, "\n")
		switch {
		case open == "" && strings.HasPrefix(bare, "```"):
			open = bare[:len(bare)-len(strings.TrimLeft(bare, "`"))]
		case bare == open:
			open = ""
		}
	}
	return open
}

// fits checks what holds for every cut report.
func fits(t *testing.T, got []byte, limit int) {
	t.Helper()
	if len(got) > limit {
		t.Fatalf("Fit(%d) gave %d bytes", limit, len(got))
	}
	if !utf8.Valid(got) {
		t.Errorf("Fit(%d) is not valid UTF-8", limit)
	}
	if f := unbalanced(got); f != "" {
		t.Errorf("Fit(%d) leaves the fence %s open", limit, f)
	}
}

func holds(t *testing.T, got []byte, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(string(got), w) {
			t.Errorf("the report lacks %q", w)
		}
	}
}

func TestFitLeavesAShortReport(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			r := report.Build(sc.history(t))
			want := r.Markdown()
			for _, limit := range []int{report.GitHubBodyMax, len(want)} {
				if got := r.Fit(limit); !bytes.Equal(got, want) {
					t.Errorf("Fit(%d) changed a report of %d bytes:\n%s", limit, len(want), got)
				}
			}
		})
	}
}

func TestFitManyRunsUnderGitHubLimit(t *testing.T) {
	r := report.Build(manyRuns(t))
	if n := len(r.Markdown()); n <= report.GitHubBodyMax {
		t.Fatalf("the full report is %d bytes: not above the limit", n)
	}
	got := r.Fit(report.GitHubBodyMax)
	fits(t, got, report.GitHubBodyMax)
	if !bytes.HasPrefix(got, []byte("# Report")) {
		t.Errorf("starts %q", got[:20])
	}
	holds(t, got,
		"Fix the `login` redirect",
		"Task: redirect to the `next` parameter",
		"Read the auth flow", // the plan step's last run
		"run022 the last fix",
		"the last validation",
		"check last-tests: pass",
		"Use the shared escaper instead.",
		"## Totals and notes", "| total |",
		"Cut to fit 65536 bytes", "check outputs", "runs, ",
		"`berimbau report "+r.Card+"`",
	)
	if i, j := bytes.Index(got, []byte("Cut to fit")), bytes.Index(got, []byte("## 1. Request")); i > j {
		t.Error("the notice is below the request")
	}
	if strings.Contains(string(got), "run000 worked.") || strings.Contains(string(got), "first validation") {
		t.Error("an earlier run kept its summary")
	}
	for _, v := range r.Visits {
		for _, run := range v.Runs {
			if v.Role != report.RoleValidation {
				holds(t, got, "### Run "+run.ID)
			}
		}
	}
}

func TestFitCutsLongOutputFirst(t *testing.T) {
	s := newStory(t, "fix", "")
	s.fix("early one", "fail", "not yet")
	s.fix("early two", "fail", "not yet")
	s.fix("the failing one", "fail", "FIRST LINE\n"+strings.Repeat("noise noise\n", 9000)+"LAST LINE")
	got := report.Build(s.h).Fit(report.GitHubBodyMax)
	fits(t, got, report.GitHubBodyMax)
	holds(t, got, "FIRST LINE", "LAST LINE", "bytes cut ...]", "early one", "early two",
		"Reduced to one line: 0 runs, 0 rounds and 0 validation visits")
}

func TestFitCutsHugeTexts(t *testing.T) {
	huge := func(name string) string { return name + "-HEAD\n" + strings.Repeat("words\n", 17000) + name + "-TAIL" }
	s := newStory(t, "plan", "plan")
	s.h.Records[0].Text["body"] = huge("BODY")
	run := s.launch("planner", nil)
	s.end(run, "done", 1_000, nil, map[string]string{"card": huge("TASK")})
	got := report.Build(s.h).Fit(report.GitHubBodyMax)
	fits(t, got, report.GitHubBodyMax)
	holds(t, got, "BODY-HEAD", "BODY-TAIL", "TASK-HEAD", "TASK-TAIL", "2 other texts")
}

func TestFitKeepsFencesAndRunes(t *testing.T) {
	noisy := strings.Repeat("é€😀 ``` ```` ü\n``````\n", 3000) + "\xff\xfe"
	s := newStory(t, "fix", "")
	for i := range 4 {
		// The leading bytes move every cut by one, so some fall inside a rune.
		s.fix("summary"+strings.Repeat("x", i)+noisy, "fail", strings.Repeat("y", i)+noisy)
	}
	r := report.Build(s.h)
	for limit := report.GitHubBodyMax; limit > 100; limit = limit * 9 / 10 {
		fits(t, r.Fit(limit), limit)
	}
}

func TestFitLastResort(t *testing.T) {
	r := report.Build(manyRuns(t))
	got := r.Fit(2000)
	fits(t, got, 2000)
	if !bytes.HasPrefix(got, []byte("# Report")) || !bytes.HasSuffix(got, []byte("\n[... the rest of the report is cut ...]\n")) {
		t.Errorf("Fit(2000):\n%s", got)
	}
	holds(t, got, "the end was cut", "`berimbau report "+r.Card+"`")
	for limit := 0; limit < 2000; limit += 13 {
		fits(t, r.Fit(limit), limit)
	}
}

func TestFitEmptyHistory(t *testing.T) {
	r := report.Build(eventlog.History{})
	if got, want := r.Fit(report.GitHubBodyMax), r.Markdown(); !bytes.Equal(got, want) {
		t.Errorf("Fit:\n%s\nMarkdown:\n%s", got, want)
	}
}

func TestFitSameHistorySameBytes(t *testing.T) {
	want := report.Build(manyRuns(t)).Fit(report.GitHubBodyMax)
	h := manyRuns(t)
	if got := report.Build(h).Fit(report.GitHubBodyMax); !bytes.Equal(got, want) {
		t.Fatal("building the story twice differs")
	}
	h.Records = slices.Clone(h.Records)
	rand.New(rand.NewSource(1)).Shuffle(len(h.Records), func(i, j int) { h.Records[i], h.Records[j] = h.Records[j], h.Records[i] })
	if got := report.Build(h).Fit(report.GitHubBodyMax); !bytes.Equal(got, want) {
		t.Fatal("shuffled records differ")
	}
}
