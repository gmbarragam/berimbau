// Package graph draws a board's flow as Mermaid, Graphviz dot or terminal text, with a
// card's trail taken from its events. It is pure: no I/O and no clock.
// The edges are engine.Transitions; the engine does not import this package.
package graph

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"berimbau/internal/board"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// Move is one way a card went: the ends and the `on` of an engine.Edge.
type Move struct{ From, To, On string }

// Trail is where a card has been, from its events.
type Trail struct {
	Card   state.Card      // the fold: Step, Status, Reason, Visited, Attempts, Feedback
	Taken  map[Move]int    // how many times the card took each move
	Passed map[string]bool // steps whose latest visit passed
}

// Follow reads the moves of a card out of its history. A record the fold ignores counts
// nothing. A change to Decide, a person's command or engine.Transitions changes Follow
// in the same commit.
func Follow(h eventlog.History) Trail {
	t := Trail{Taken: map[Move]int{}, Passed: map[string]bool{}}
	// pending is the failure that the next claim of this visit retries, "" when none.
	pending := ""
	t.Card = state.Replay(h, func(before, after state.Card, r eventlog.Record) {
		s := before.Step
		take := func(from, to, on string) { t.Taken[Move{from, to, on}]++ }
		visit := func() {
			pending = ""
			delete(t.Passed, after.Step)
		}
		// leave is a step that passed: to the next one, or done.
		leave := func(to, on string) {
			if before.GateApproved {
				take(engine.NodeHuman, to, engine.OnGateApprove)
			} else {
				take(s, to, on)
			}
			t.Passed[s] = true
		}
		switch r.Kind {
		case event.CardCreated:
			take(engine.NodeNew, after.Step, engine.OnNew)
			visit()
		case event.StepEntered:
			leave(after.Step, engine.OnExitPass)
			visit()
		case event.CardDone:
			var d event.CardDoneData
			if json.Unmarshal(r.Data, &d) == nil && d.Landed != nil {
				// Not through a gate, even an approved one: the check ended it.
				take(s, engine.NodeDone, engine.OnLanded)
				t.Passed[s] = true
			} else {
				leave(engine.NodeDone, engine.OnDone)
			}
		case event.Parked:
			switch after.Reason {
			case engine.ReasonGate:
				take(s, engine.NodeHuman, engine.OnExitPass)
			case engine.ReasonAttemptsExhausted:
				to := engine.NodeHuman
				if after.Status == state.Failed {
					to = engine.NodeFailed
				}
				take(s, to, engine.OnExhausted)
			case engine.ReasonResumesExhausted, engine.ReasonNotYetRepeated:
				take(s, engine.NodeHuman, engine.OnExhausted)
			case engine.ReasonNoAgentMatched:
				take(s, engine.NodeHuman, engine.OnEnterFail)
			}
		case event.CheckResult:
			var d event.CheckResultData
			if json.Unmarshal(r.Data, &d) != nil {
				return
			}
			switch {
			case d.Phase == "enter" || d.Phase == "when":
				take(s, engine.NodeHuman, engine.OnEnterFail)
			case d.Outcome == "needs_human":
				take(s, engine.NodeHuman, engine.OnExitFail)
			case d.Outcome == "fail":
				pending = engine.OnExitFail
			}
		case event.RunEnded:
			var d event.RunEndedData
			if before.Active == nil || r.Run == nil || before.Active.ID != *r.Run || json.Unmarshal(r.Data, &d) != nil {
				return
			}
			switch d.Outcome {
			case "needs_human":
				take(s, engine.NodeHuman, engine.OnExitFail)
			case "failed", "timeout":
				pending = engine.OnTimeout
			}
		case event.Interrupted:
			pending = engine.OnTimeout
		case event.Claimed:
			if pending != "" {
				take(s, s, pending)
				pending = ""
			}
		case event.Approved:
			// At a gate the move is the step_entered or card_done that follows.
			if !before.AtGate() {
				take(engine.NodeHuman, s, engine.OnGateApprove)
			}
		case event.Rejected:
			switch {
			case before.AtGate() && after.Step == s:
				take(engine.NodeHuman, s, engine.OnGateReject)
			case before.Status == state.Failed:
				take(engine.NodeFailed, after.Step, engine.OnReject)
			case before.Status == state.Done:
				take(engine.NodeDone, after.Step, engine.OnReject)
			case before.Status == state.Running || before.Status == state.Idle || before.Status == state.Interrupted:
				take(s, after.Step, engine.OnReject)
			default:
				take(engine.NodeHuman, after.Step, engine.OnReject)
			}
			visit()
		case event.Moved:
			visit()
		case event.Stopped:
			if before.Status != state.Stopped {
				take(s, engine.NodeHuman, engine.OnStopped)
			}
		}
	})
	return t
}

// drawing is what Mermaid and Dot both draw, in the order they draw it.
type drawing struct {
	nodes   []node
	arrows  []arrow
	missing []string // taken moves this board has no edge for, one line each
}

type node struct {
	id    string // step id or engine.Node*
	lines []string
	class string // "" | visited | current
}

type arrow struct {
	from, to, label string
	dotted          bool
}

func draw(b *board.Board, t *Trail) drawing {
	var d drawing
	edges := engine.Transitions(b)
	checksOnly := map[string]bool{}
	gatedNext := map[string]bool{}
	var rejects []string
	canFail := false

	d.nodes = append(d.nodes, node{id: engine.NodeNew, lines: []string{"new"}})
	for _, s := range b.Steps {
		lines := []string{s.ID}
		if len(s.Agents) == 0 {
			checksOnly[s.ID] = true
			lines = append(lines, "checks only")
		} else {
			var names []string
			for _, a := range s.Agents {
				names = append(names, a.Name)
			}
			lines = append(lines, strings.Join(names, " · "))
		}
		if len(s.Enter) > 0 {
			lines = append(lines, "enter: "+checkList(s.Enter))
		}
		if len(s.Exit) > 0 {
			lines = append(lines, "exit: "+checkList(s.Exit))
		}
		d.nodes = append(d.nodes, node{id: s.ID, lines: lines})
		if s.Gate == "human" {
			gatedNext[cmp.Or(s.Next, engine.NodeDone)] = true
		}
		canFail = canFail || b.Limits(s.ID).OnExhausted == "failed"
	}
	for _, e := range edges {
		if e.From == engine.NodeHuman && e.On == engine.OnReject {
			rejects = append(rejects, e.To)
		}
	}
	human := []string{"waits for you"}
	if len(rejects) > 0 {
		human = append(human, "back: "+strings.Join(rejects, " · "))
	}
	d.nodes = append(d.nodes, node{id: engine.NodeDone, lines: []string{"done"}}, node{id: engine.NodeHuman, lines: human})
	if canFail {
		d.nodes = append(d.nodes, node{id: engine.NodeFailed, lines: []string{"failed"}})
	}

	onBoard := map[Move]bool{}
	for _, e := range edges {
		m := Move{e.From, e.To, e.On}
		onBoard[m] = true
		taken := 0
		if t != nil {
			taken = t.Taken[m]
		}
		a := arrow{from: e.From, to: e.To}
		always := false
		switch e.On {
		case engine.OnNew:
			always = true
		case engine.OnExitPass, engine.OnDone:
			always, a.label = true, "✓"
			if e.To == engine.NodeHuman {
				a.label = "gate"
			}
		case engine.OnGateApprove:
			always, a.label = gatedNext[e.To], "approve"
		case engine.OnExitFail:
			a.dotted = true
			switch {
			case e.From == e.To:
				always, a.label = true, fmt.Sprintf("✗ retry, up to %dx", b.Limits(e.From).MaxAttempts)
			case checksOnly[e.From]:
				always, a.label = true, "✗ check"
			default:
				a.label = "✗ asks for you"
			}
		case engine.OnExhausted:
			always, a.dotted, a.label = true, true, "✗ exhausted"
		case engine.OnEnterFail:
			a.dotted, a.label = true, "✗ enter"
		case engine.OnLanded:
			a.dotted, a.label = true, "landed"
		case engine.OnTimeout:
			a.dotted, a.label = true, "↻ timeout"
		case engine.OnStopped:
			a.dotted, a.label = true, "stopped"
		case engine.OnReject, engine.OnGateReject:
			a.dotted, a.label = true, "back"
		default:
			a.dotted, a.label = true, e.On
		}
		if taken > 0 {
			if a.label != "" {
				a.label += " · "
			}
			a.label += fmt.Sprintf("%dx", taken)
		}
		if always || taken > 0 {
			d.arrows = append(d.arrows, a)
		}
	}
	if t == nil {
		return d
	}
	d.missing = missing(t, onBoard)

	c := t.Card
	for i := range d.nodes {
		n := &d.nodes[i]
		_, isStep := b.Step(n.id)
		switch {
		case isStep && n.id == c.Step && c.Status != state.Done:
			n.class = "current"
		case isStep && slices.Contains(c.Visited, n.id):
			n.class = "visited"
		case n.id == engine.NodeDone && c.Status == state.Done,
			n.id == engine.NodeHuman && (c.Status == state.AwaitingHuman || c.Status == state.Stopped),
			n.id == engine.NodeFailed && c.Status == state.Failed:
			n.class = "current"
		}
	}
	return d
}

// missing are the lines for the moves t took that are not in onBoard, sorted.
func missing(t *Trail, onBoard map[Move]bool) []string {
	var gone []Move
	for m := range t.Taken {
		if !onBoard[m] {
			gone = append(gone, m)
		}
	}
	slices.SortFunc(gone, func(a, b Move) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.On, b.On))
	})
	var out []string
	for _, m := range gone {
		line := fmt.Sprintf("not on this board: %s → %s (%s) %dx", m.From, m.To, m.On, t.Taken[m])
		out = append(out, Clip(line, 1<<20))
	}
	return out
}

func checkList(refs []board.CheckRef) string {
	var names []string
	for _, r := range refs {
		names = append(names, r.Check)
	}
	return strings.Join(names, " · ")
}

// Mermaid is the board as a Mermaid flowchart. Node ids are positional, so no step
// name can break the syntax.
func Mermaid(b *board.Board, t *Trail) []byte {
	d := draw(b, t)
	ids := map[string]string{
		engine.NodeNew: "nnew", engine.NodeDone: "ndone", engine.NodeHuman: "nhuman", engine.NodeFailed: "nfailed",
	}
	for i, s := range b.Steps {
		ids[s.ID] = fmt.Sprintf("s%d", i)
	}
	escape := strings.NewReplacer("#", "#35;", `"`, "#quot;", "<", "#lt;", ">", "#gt;").Replace

	var w strings.Builder
	w.WriteString("flowchart LR\n")
	for _, n := range d.nodes {
		lines := make([]string, len(n.lines))
		for i, l := range n.lines {
			lines[i] = escape(l)
		}
		open, end := "[", "]"
		switch n.id {
		case engine.NodeNew, engine.NodeDone:
			open, end = "([", "])"
		case engine.NodeHuman, engine.NodeFailed:
			open, end = "{{", "}}"
		}
		fmt.Fprintf(&w, "  %s%s\"%s\"%s\n", ids[n.id], open, strings.Join(lines, "<br/>"), end)
	}
	for _, a := range d.arrows {
		line, label := "-->", ""
		if a.dotted {
			line = "-.->"
		}
		if a.label != "" {
			label = `|"` + escape(a.label) + `"|`
		}
		fmt.Fprintf(&w, "  %s %s%s %s\n", ids[a.from], line, label, ids[a.to])
	}
	if t != nil {
		w.WriteString("  classDef visited fill:#dcfce7,stroke:#16a34a,color:#14532d\n")
		w.WriteString("  classDef current fill:#fde68a,stroke:#d97706,stroke-width:3px,color:#451a03\n")
		for _, class := range []string{"visited", "current"} {
			var in []string
			for _, n := range d.nodes {
				if n.class == class {
					in = append(in, ids[n.id])
				}
			}
			if len(in) > 0 {
				fmt.Fprintf(&w, "  class %s %s\n", strings.Join(in, ","), class)
			}
		}
	}
	for _, m := range d.missing {
		fmt.Fprintf(&w, "  %%%% %s\n", m)
	}
	return []byte(w.String())
}

// Dot is the board as a Graphviz digraph.
func Dot(b *board.Board, t *Trail) []byte {
	d := draw(b, t)
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace
	quote := func(s string) string { return `"` + escape(s) + `"` }

	var w strings.Builder
	w.WriteString("digraph berimbau {\n  rankdir=LR;\n  node [shape=box];\n")
	for _, n := range d.nodes {
		lines := make([]string, len(n.lines))
		for i, l := range n.lines {
			lines[i] = escape(l)
		}
		attrs := `label="` + strings.Join(lines, `\n`) + `"`
		switch n.id {
		case engine.NodeNew, engine.NodeDone:
			attrs += ", shape=oval"
		case engine.NodeHuman, engine.NodeFailed:
			attrs += ", shape=hexagon"
		}
		switch n.class {
		case "visited":
			attrs += `, class="visited", style=filled, fillcolor="#dcfce7"`
		case "current":
			attrs += `, class="current", style=filled, fillcolor="#fde68a", penwidth=3`
		}
		fmt.Fprintf(&w, "  %s [%s];\n", quote(n.id), attrs)
	}
	for _, a := range d.arrows {
		var attrs []string
		if a.label != "" {
			attrs = append(attrs, "label="+quote(a.label))
		}
		if a.dotted {
			attrs = append(attrs, "style=dotted")
		}
		fmt.Fprintf(&w, "  %s -> %s", quote(a.from), quote(a.to))
		if len(attrs) > 0 {
			fmt.Fprintf(&w, " [%s]", strings.Join(attrs, ", "))
		}
		w.WriteString(";\n")
	}
	for _, m := range d.missing {
		fmt.Fprintf(&w, "  // %s\n", m)
	}
	w.WriteString("}\n")
	return []byte(w.String())
}
