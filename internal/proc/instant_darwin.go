package proc

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// now reads CLOCK_MONOTONIC with kern.bootsessionuuid.
func now() (Instant, error) {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil || id == "" {
		return Instant{}, fmt.Errorf("proc: no boot session id: %v", err)
	}
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return Instant{}, err
	}
	return Instant{Boot: id, Nanos: ts.Nano()}, nil
}
