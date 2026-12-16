package contract

import (
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Exit codes with a meaning in the contract. Any other code is a failure.
const (
	CodeDone       = 0
	CodeNotYet     = 75
	CodeNeedsHuman = 76
	CodeLanded     = 77 // from an enter or exit check: the card's work is already delivered
	CodeExecFailed = 127
)

// Class is what an exit means to the engine.
type Class string

const (
	ClassStopped    Class = "stopped"
	ClassTimeout    Class = "timeout"
	ClassDone       Class = "done"
	ClassNotYet     Class = "not_yet"
	ClassNeedsHuman Class = "needs_human"
	ClassFailed     Class = "failed"
	ClassLanded     Class = "landed"
)

// Class classifies the exit: a stop or a timeout first, then the code.
func (e Exit) Class() Class {
	switch {
	case e.Stopped:
		return ClassStopped
	case e.TimedOut:
		return ClassTimeout
	}
	switch e.Code {
	case CodeDone:
		return ClassDone
	case CodeNotYet:
		return ClassNotYet
	case CodeNeedsHuman:
		return ClassNeedsHuman
	case CodeLanded:
		return ClassLanded
	}
	return ClassFailed
}

// ExitOf turns a wait status into Code and Signal: the exit status, or 128+n and
// the signal's name when signal n ended the process.
func ExitOf(ws syscall.WaitStatus) Exit {
	if ws.Signaled() {
		sig := ws.Signal()
		return Exit{Code: 128 + int(sig), Signal: SignalName(sig)}
	}
	return Exit{Code: ws.ExitStatus()}
}

// SignalName is the lowercase name without "sig" ("term", "kill"), or "sig<n>" for
// a signal without a name.
func SignalName(sig syscall.Signal) string {
	if n := unix.SignalName(sig); n != "" {
		return strings.ToLower(strings.TrimPrefix(n, "SIG"))
	}
	return "sig" + strconv.Itoa(int(sig))
}
