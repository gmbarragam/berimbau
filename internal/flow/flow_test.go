package flow_test

import (
	"strings"
	"testing"

	"berimbau/internal/flow"
)

var (
	t1, t2, t3 = strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	c1, c2, c3 = strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
)

// TestPlanUpdate is one case per rule of PlanUpdate, plus the near misses that tell
// neighbouring rules apart.
func TestPlanUpdate(t *testing.T) {
	clean := func(tree, commit string) flow.Local { return flow.Local{Tree: tree, Commit: commit} }
	for _, tc := range []struct {
		name string
		f    flow.Facts
		want flow.Plan
	}{
		{"dirty", flow.Facts{Local: flow.Local{Tree: t1, Commit: c1, Problem: flow.Dirty}, LocalBehind: true},
			flow.Plan{Action: flow.Refuse, Reason: "`.berimbau/` has uncommitted changes"}},
		{"not git", flow.Facts{Local: flow.Local{Problem: flow.NotGit}},
			flow.Plan{Action: flow.Refuse, Reason: "`.berimbau/` is not committed: commit it first"}},
		{"uncommitted", flow.Facts{Local: flow.Local{Commit: c1, Problem: flow.Uncommitted}},
			flow.Plan{Action: flow.Refuse, Reason: "`.berimbau/` is not committed: commit it first"}},
		{"diverged", flow.Facts{Local: clean(t2, c2), Up: flow.Ref{Commit: c3, Tree: t3}, Active: flow.Ref{Commit: c1, Tree: t1}},
			flow.Plan{Action: flow.Refuse, Reason: "branch has diverged from upstream: merge or rebase by hand"}},
		{"bootstrap, local at upstream", flow.Facts{Local: clean(t1, c1), Up: flow.Ref{Commit: c1, Tree: t1}, LocalBehind: true},
			flow.Plan{Action: flow.Publish, To: t1}},
		{"bootstrap, local behind", flow.Facts{Local: clean(t1, c1), Up: flow.Ref{Commit: c2, Tree: t2}, LocalBehind: true},
			flow.Plan{Action: flow.Publish, FastForward: true, To: t2}},
		{"up to date", flow.Facts{Local: clean(t1, c1), Up: flow.Ref{Commit: c2, Tree: t1}, Active: flow.Ref{Commit: c1, Tree: t1},
			LocalBehind: true, ActiveBehind: true},
			flow.Plan{Action: flow.None, Reason: "flow up to date (" + t1[:12] + ")"}},
		{"pull", flow.Facts{Local: clean(t1, c1), Up: flow.Ref{Commit: c2, Tree: t2}, Active: flow.Ref{Commit: c2, Tree: t2},
			LocalBehind: true, ActiveBehind: true},
			flow.Plan{Action: flow.Pull, FastForward: true, From: t1, To: t2}},
		{"publish, local at upstream", flow.Facts{Local: clean(t2, c2), Up: flow.Ref{Commit: c2, Tree: t2},
			Active: flow.Ref{Commit: c1, Tree: t1}, LocalBehind: true, ActiveBehind: true},
			flow.Plan{Action: flow.Publish, From: t1, To: t2}},
		{"publish, local behind", flow.Facts{Local: clean(t1, c1), Up: flow.Ref{Commit: c2, Tree: t2},
			Active: flow.Ref{Commit: c1, Tree: t1}, LocalBehind: true, ActiveBehind: true},
			flow.Plan{Action: flow.Publish, FastForward: true, From: t1, To: t2}},
		{"rollback", flow.Facts{Local: clean(t1, c1), Up: flow.Ref{Commit: c1, Tree: t1}, Active: flow.Ref{Commit: c2, Tree: t2},
			LocalBehind: true, UpBehind: true},
			flow.Plan{Action: flow.Refuse, Reason: "upstream is behind the active flow: refusing to roll the board back"}},
		{"rewritten: the active commit is in neither history", flow.Facts{Local: clean(t2, c2), Up: flow.Ref{Commit: c2, Tree: t2},
			Active: flow.Ref{Commit: c1, Tree: t1}, LocalBehind: true},
			flow.Plan{Action: flow.Publish, From: t1, To: t2,
				Reason: "the active flow's commit " + c1[:12] + " is not in upstream's history (rewritten?): publishing replaces it"}},
		{"active commit not in this clone", flow.Facts{Local: clean(t2, c2), Up: flow.Ref{Commit: c2, Tree: t2},
			Active: flow.Ref{Commit: c1, Tree: t1}, LocalBehind: true, ActiveGone: true},
			flow.Plan{Action: flow.Refuse, Reason: "the active flow's commit " + c1[:12] + " is not in this clone: fetch the branch that has it"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := flow.PlanUpdate(tc.f); got != tc.want {
				t.Errorf("PlanUpdate = %+v\nwant         %+v", got, tc.want)
			}
		})
	}
}
