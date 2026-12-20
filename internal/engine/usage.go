package engine

import (
	"path/filepath"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/state"
)

// A card waits for a usage limit to reset at most maxUsageWait seconds ahead (the
// longest window is weekly), and maxUsageWaits times in a row: then a person is asked.
const (
	maxUsageWait  = 8 * 24 * 60 * 60
	maxUsageWaits = 3
)

// waitsFor reports whether a card waits, at now, for a reset at notBefore. Both are
// Unix seconds.
func waitsFor(notBefore, now int64) bool {
	return notBefore > now && notBefore-now <= maxUsageWait
}

// usageWait adds to env what HoldFor reads of c's usage limit: the not_before of its
// last run's meta.json, and the time. Without that file here there is no wait, so
// another machine may take the card.
func (e *Engine) usageWait(c state.Card, env Env) Env {
	env.NotBefore, env.Now = 0, 0
	if c.Limits == 0 || c.LastRun == nil {
		return env
	}
	m, err := contract.ReadMeta(filepath.Join(runsDir(e.d.Root), c.ID, c.LastRun.ID))
	if err != nil {
		return env
	}
	env.NotBefore, env.Now = m.NotBefore, e.d.Clock.Now().Unix()
	return env
}

func usageHold(card string, notBefore int64) *Hold {
	return &Hold{HoldUsageWait, "usage limit: runs again after " + time.Unix(notBefore, 0).Format("2006-01-02 15:04 MST") +
		"; `berimbau back " + card + ` "<reason>"` + "` runs it now"}
}
