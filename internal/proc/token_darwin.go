package proc

import (
	"fmt"

	"golang.org/x/sys/unix"
)

const sZomb = 5 // p_stat of a zombie, <sys/proc.h>

// token is <kern.boottime>:<p_starttime>, both as seconds.microseconds.
func token(pid int) (string, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return "", false
	}
	bt, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return "", false
	}
	st := kp.Proc.P_starttime
	return fmt.Sprintf("%d.%06d:%d.%06d", bt.Sec, bt.Usec, st.Sec, st.Usec), kp.Proc.P_stat != sZomb
}
