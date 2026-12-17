package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"berimbau/internal/atomicfile"
	"berimbau/internal/contract"
	"berimbau/internal/event"
)

// A job's directory goes once its result is recorded. Its exit.json is kept first, as
// runs/<card>/checks/<event id>-<phase>-<index>.json, where the event is the one that
// records the result: local numbers that never go in an event. A crash between the
// event and the copy loses only the numbers, and a copy that fails only warns.

// keepCheck keeps the exit.json of the job in dir.
func (t *ticker) keepCheck(card, eventID string, phase CheckPhase, index int, dir string, ct *CardTick) {
	b, err := os.ReadFile(filepath.Join(dir, contract.ExitFile))
	if err == nil {
		to := contract.KeptCheck(t.runs, card, eventID, string(phase), index)
		if err = os.MkdirAll(filepath.Dir(to), 0o755); err == nil {
			err = atomicfile.Write(to, b, 0o644)
		}
	}
	if err != nil {
		ct.warn("check record of event %s: %v; its resource numbers are lost", eventID, err)
	}
}

// keepClaimChecks keeps the records of the enter and when checks that claimed
// records. index is the position in claimed's list: two agent entries can each have a
// when check of the same index, and their jobs are in the list in entry order.
func (t *ticker) keepClaimChecks(card string, claim event.Event, slot string, enter, when []event.CheckRun, ct *CardTick) {
	for i, r := range enter {
		t.keepCheck(card, claim.ID, EnterCheck, i, t.jobDir(card, JobID{Key: slot, Phase: EnterCheck, Index: r.Index}), ct)
	}
	if len(when) == 0 {
		return
	}
	var jobs []JobID
	dirs, err := os.ReadDir(t.jobsDir(card, slot))
	for _, d := range dirs {
		j := JobID{Key: slot, Phase: WhenCheck}
		if _, serr := fmt.Sscanf(d.Name(), string(WhenCheck)+"-%d-%d", &j.Entry, &j.Index); serr == nil {
			jobs = append(jobs, j)
		}
	}
	slices.SortFunc(jobs, func(a, b JobID) int {
		if a.Entry != b.Entry {
			return a.Entry - b.Entry
		}
		return a.Index - b.Index
	})
	if len(jobs) != len(when) {
		ct.warn("check records of event %s: %d when jobs for %d results (%v); their resource numbers are lost",
			claim.ID, len(jobs), len(when), err)
		return
	}
	for i, j := range jobs {
		t.keepCheck(card, claim.ID, WhenCheck, i, t.jobDir(card, j), ct)
	}
}
