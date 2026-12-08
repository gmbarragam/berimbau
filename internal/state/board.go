package state

import (
	"encoding/json"
	"fmt"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
)

// FlowVersion is the board's active flow: the .berimbau/ tree every card runs on.
type FlowVersion struct {
	Event, Tree, Commit, Prev, MinEngine, By string
	At                                       stamp.Wall
}

// BoardState is the fold of the board's own events.
type BoardState struct {
	Flow     *FlowVersion // nil: never set
	Warnings []string
}

// FoldBoard replays the board's events, h from Log.LoadBoard. A flow_version_set
// applies only on top of the version its writer saw (prev), so of two racing sets the
// lower id wins.
func FoldBoard(h eventlog.History) BoardState {
	var b BoardState
	warn := func(format string, args ...any) { b.Warnings = append(b.Warnings, fmt.Sprintf(format, args...)) }
	for _, r := range h.Records {
		if r.Tampered {
			warn("%s %s: the page has more than one version; its first version counts", r.Kind, r.ID)
		}
		if why := b.apply(r); why != "" {
			warn("ignored %s %s: %s", r.Kind, r.ID, why)
		}
	}
	for _, s := range h.Skipped {
		warn("skipped %s: %s", s.Path, s.Why)
	}
	return b
}

func (b *BoardState) apply(r eventlog.Record) string {
	switch {
	case r.Kind.Reserved():
		return ""
	case r.Kind != event.FlowVersionSet:
		return "not a board kind"
	}
	if why := personCheck(r); why != "" {
		return why
	}
	var d event.FlowVersionSetData
	if err := json.Unmarshal(r.Data, &d); err != nil {
		return "data: " + err.Error()
	}
	active := ""
	if b.Flow != nil {
		active = b.Flow.Tree
	}
	switch {
	case !gitID(d.Tree) || !gitID(d.Commit):
		return fmt.Sprintf("tree %q and commit %q must be git ids", d.Tree, d.Commit)
	case d.Prev != active:
		return fmt.Sprintf("prev %q is not the active flow %q", d.Prev, active)
	}
	b.Flow = &FlowVersion{Event: r.ID, Tree: d.Tree, Commit: d.Commit, Prev: d.Prev, MinEngine: d.MinEngine,
		By: r.Actor.ID, At: r.TS}
	return ""
}

// gitID reports whether s is a git object id: lowercase hex, SHA-1 or SHA-256.
func gitID(s string) bool { return (len(s) == 40 || len(s) == 64) && event.IsHex(s) }
