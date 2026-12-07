package cli

import (
	"context"
	"time"
)

// SetPause replaces the watch's sleep with f until restore is called.
func SetPause(f func(context.Context, time.Duration)) (restore func()) {
	old := pause
	pause = f
	return func() { pause = old }
}
