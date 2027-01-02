// Package clock is Jetlag's boundary with epochd. It reads and writes the
// Wall Clock state of one process and nothing else: which processes to touch
// is the job of packages target and control.
package clock

import (
	"errors"
	"time"
)

// Mode is how a process currently reads the Wall Clock.
type Mode string

const (
	// Real means the process reads real time. It is either not injected, or
	// injected and set to an Offset of zero.
	Real Mode = "real"
	// Advancing means the Wall Clock runs at the normal rate, Offset ahead of
	// real time.
	Advancing Mode = "advancing"
	// Frozen means the Wall Clock is stopped at At.
	Frozen Mode = "frozen"
)

// State is the Wall Clock of one process.
type State struct {
	Mode Mode
	// Offset is how far the Wall Clock is ahead of real time (negative for
	// behind). For a Frozen clock it is At minus the real time of the read, so
	// it keeps changing; it is informational there.
	Offset time.Duration
	// At is the instant a Frozen clock is stopped at. It is the zero time in
	// the other modes.
	At time.Time
	// Monotonic reports a Monotonic Shift: the monotonic clocks are moved too.
	Monotonic bool
	// Injected reports whether epochd's hooks are present in the process.
	Injected bool
	// Generation counts the writes epochd has made to the process's clock.
	Generation uint32
}

// Time returns the Wall Clock the process sees when real time is now.
func (s State) Time(now time.Time) time.Time {
	switch s.Mode {
	case Frozen:
		return s.At
	case Advancing:
		return now.Add(s.Offset)
	default:
		return now
	}
}

// Desired is a Wall Clock to write. Exactly one of the modes applies.
type Desired struct {
	Frozen bool
	Offset time.Duration // used when !Frozen
	At     time.Time     // used when Frozen
	// Monotonic also moves the monotonic clocks (a Monotonic Shift).
	Monotonic bool
	// Wake ends the kernel waits a jump forward makes due, and takes the jump off
	// longer ones. It is about this one write and needs Monotonic.
	Wake bool
}

// Backend reads and writes the Wall Clock of a single process.
type Backend interface {
	// Read returns the state of pid. A process without hooks reads as Real
	// with Injected false.
	Read(pid int) (State, error)
	// Apply makes pid's Wall Clock match d, injecting the hooks first if the
	// process does not carry them yet.
	Apply(pid int, d Desired) error
	// Uninstall removes every trace of Injection from pid. It succeeds for a
	// process that was never injected, and for one that has already exited.
	Uninstall(pid int) error
}

// Binder is a Backend that can tell whether the waits a process starts are kept
// to length under a Monotonic Shift.
type Binder interface {
	// Bound reports whether Jetlag stays attached to pid and translates the
	// deadlines it waits for.
	Bound(pid int) bool
}

// Tree is a command Start launched and the processes it started. Every
// process of it is shifted from its first instruction.
type Tree interface {
	// Done is closed when the command has exited, or following has stopped.
	Done() <-chan struct{}
	// Exit returns the shell-style exit code (128+signal when killed) of the
	// command, and false when Jetlag did not see it exit: following stopped
	// first, so the caller waits for the process itself.
	Exit() (code int, ok bool)
	// Bound lists the processes that have had a Monotonic Shift. They cannot run
	// without Jetlag attached: Stop, and Jetlag's own end, kills them.
	Bound() []int
	// Stop detaches from the other processes and leaves them running as they are.
	Stop() error
}

var (
	// ErrProcessGone means the process exited before or during the operation.
	ErrProcessGone = errors.New("process is gone")
	// ErrPermission means the kernel refused ptrace or process memory access.
	ErrPermission = errors.New("permission denied: Jetlag needs to be an ancestor of the process, or have CAP_SYS_PTRACE (and CAP_DAC_OVERRIDE for a process of another user)")
	// ErrHooksLost means the process was injected but exec replaced its
	// address space, so the hooks are gone and the process reads real time.
	ErrHooksLost = errors.New("the process exec'd and lost its Injection")
)
