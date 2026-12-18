//go:build !linux

package supervise

import (
	"slices"

	"berimbau/internal/contract"
)

// Containment needs cgroup v2 under a user systemd: off here.
func wrap(self []string, dir string, _ contract.Contain) (argv []string, unit, off string) {
	return append(slices.Clone(self), dir), "", "not linux"
}

func ownCgroup(string) (string, string) { return "", "not linux" }

func sweep(string, int) ([]int, error) { return nil, nil }

func taskLimitHit(string, int) int { return 0 }
