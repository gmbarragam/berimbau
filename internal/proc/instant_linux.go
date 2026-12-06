package proc

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// now reads CLOCK_BOOTTIME, which keeps counting through suspend, with boot_id.
func now() (Instant, error) {
	id := bootID()
	if id == "" {
		return Instant{}, fmt.Errorf("proc: no boot id")
	}
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return Instant{}, err
	}
	return Instant{Boot: id, Nanos: ts.Nano()}, nil
}
