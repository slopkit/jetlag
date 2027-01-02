//go:build linux && amd64

package clock

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bkaznowski/epochd/pkg/inject"
	"github.com/bkaznowski/epochd/pkg/procmem"
	"github.com/bkaznowski/epochd/pkg/trampoline"
)

// followers remembers, per pid, the Follower of the command a Start launched.
// It is process-wide because pids are, and so that every Epochd value shares it.
var followers struct {
	mu sync.Mutex
	m  map[int]*inject.Follower
}

func followerOf(pid int) *inject.Follower {
	followers.mu.Lock()
	defer followers.mu.Unlock()
	for _, f := range followers.m {
		if f.Has(pid) {
			return f
		}
	}
	return nil
}

// followerFor is the Follower that is to shift pid: the one that follows it, or
// for a Monotonic Shift also the one of the tree it belongs to. A tree is let go
// of by a Reset, and a process that a thread other than the main one started is not
// followed from the beginning.
func followerFor(pid int, d Desired) *inject.Follower {
	f := followerOf(pid)
	if f != nil || !d.Monotonic {
		return f
	}
	followers.mu.Lock()
	defer followers.mu.Unlock()
	for p, steps := pid, 0; p > 1 && steps < 1000; steps++ {
		if f := followers.m[p]; f != nil {
			select {
			case <-f.Done():
			default:
				return f
			}
		}
		p = parentOf(p)
	}
	return nil
}

// parentOf reads the parent pid from /proc/<pid>/stat, or returns 0.
func parentOf(pid int) int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(fields) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fields[1])
	return ppid
}

func stateOf(d Desired) inject.State {
	return inject.State{Frozen: d.Frozen, At: d.At, Offset: d.Offset, Monotonic: d.Monotonic}
}

// Epochd is the production Backend. It drives github.com/bkaznowski/epochd
// through its inject package. The clock state lives in the target process
// (epochd's trampoline page), so Epochd keeps no state of its own and a
// separate Jetlag invocation can find a process an earlier one shifted.
type Epochd struct {
	// Now returns real time. It defaults to time.Now.
	Now func() time.Time
}

var (
	_ Backend = Epochd{}
	_ Binder  = Epochd{}
)

func (e Epochd) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Read implements Backend.
func (e Epochd) Read(pid int) (State, error) {
	h, err := inject.Adopt(pid)
	if errors.Is(err, inject.ErrNotInjected) {
		return State{Mode: Real}, nil
	}
	if err != nil {
		return State{}, mapError(ifGone(pid, err))
	}
	buf := make([]byte, trampoline.StateSize)
	if _, err := procmem.ReadMem(pid, h.StateAddr, buf); err != nil {
		return State{}, mapError(err)
	}
	ts, err := trampoline.DecodeFullState(buf)
	if err != nil {
		return State{}, err
	}
	sec, nsec, mask := ts.Sec, ts.Nsec, ts.Mask
	st := State{Injected: true, Generation: ts.Generation, Monotonic: mask&trampoline.MaskMonotonic != 0}
	switch {
	case mask&trampoline.MaskEnabled == 0:
		st.Mode = Real
	case mask&(trampoline.MaskFrozen&^trampoline.MaskEnabled) != 0:
		st.Mode = Frozen
		st.At = time.Unix(sec, nsec).UTC()
		st.Offset = st.At.Sub(e.now())
	default:
		st.Mode = Advancing
		st.Offset = time.Duration(sec)*time.Second + time.Duration(nsec)
		if st.Offset == 0 {
			st.Mode = Real
		}
	}
	return st, nil
}

// Apply implements Backend. A process of a followed tree is set through its
// Follower, so a process that execs later keeps the shift.
func (e Epochd) Apply(pid int, d Desired) error {
	if f := followerFor(pid, d); f != nil {
		err := f.Shift(pid, stateOf(d), d.Wake)
		if !errors.Is(err, inject.ErrNotFollowed) {
			return mapError(ifGone(pid, err))
		}
	}
	_, err := inject.Shift(pid, stateOf(d), d.Wake)
	return mapError(ifGone(pid, err))
}

// Bound implements Binder.
func (e Epochd) Bound(pid int) bool {
	f := followerOf(pid)
	return f != nil && slices.Contains(f.Bound(), pid)
}

// Uninstall implements Backend.
//
// For a followed tree the first call ends the following and uninstalls the
// whole tree (ptrace cannot be attached twice, so it must stop first); the
// calls for its other processes then find nothing left to do.
//
// Once a process of the tree has had a Monotonic Shift, it must be followed until
// it exits (see inject.Follower), so each process is reset by itself: one that
// had such a shift keeps its Injection, with an Offset of zero.
func (e Epochd) Uninstall(pid int) error {
	if f := followerOf(pid); f != nil {
		if len(f.Bound()) > 0 {
			return mapError(f.ResetProcess(pid))
		}
		return mapError(f.Reset())
	}
	_, err := inject.Reset(pid)
	return mapError(err)
}

// ifGone adds ESRCH to an error from a process that has exited: what fails first
// depends on how far it got, such as the vDSO missing from an empty list of maps.
func ifGone(pid int, err error) error {
	if err == nil || errors.Is(err, syscall.ESRCH) || !procmem.TaskExited(procmem.LiveTask(pid)) {
		return err
	}
	return fmt.Errorf("%w: %w", syscall.ESRCH, err)
}

// mapError turns epochd and kernel errors into the package's sentinels, and
// keeps the original error in the chain.
func mapError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, inject.ErrHooksLost):
		return fmt.Errorf("%w: %w", ErrHooksLost, err)
	case errors.Is(err, syscall.ESRCH):
		return fmt.Errorf("%w: %w", ErrProcessGone, err)
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return fmt.Errorf("%w: %w", ErrPermission, err)
	default:
		return err
	}
}

// Start starts cmd with its Wall Clock already set to d, before the program
// runs any of its own code, and leaves it running. cmd must not have been
// started. The child stays a descendant of this process, so later operations
// on it need no extra privilege.
//
// With follow, the processes cmd starts are shifted too, from their first
// instruction (fork and exec are traced), and the returned Tree must be used
// to learn when the command exits, because the tracer reaps it. Without follow
// only the program itself is shifted and the Tree is nil.
func (e Epochd) Start(cmd *exec.Cmd, d Desired, follow bool) (Tree, error) {
	if !follow {
		return nil, e.startOne(cmd, d)
	}
	f, err := inject.Follow(cmd, stateOf(d))
	if err != nil {
		return nil, mapError(err)
	}
	followers.mu.Lock()
	if followers.m == nil {
		followers.m = map[int]*inject.Follower{}
	}
	followers.m[f.Root()] = f
	followers.mu.Unlock()
	return tree{f}, nil
}

type tree struct{ f *inject.Follower }

func (t tree) Done() <-chan struct{} { return t.f.Done() }
func (t tree) Stop() error           { return t.f.Stop() }
func (t tree) Bound() []int          { return t.f.Bound() }
func (t tree) Exit() (int, bool) {
	ws, reaped := t.f.Wait()
	if !reaped {
		return 0, false
	}
	if ws.Signaled() {
		return 128 + int(ws.Signal()), true
	}
	return ws.ExitStatus(), true
}

func (e Epochd) startOne(cmd *exec.Cmd, d Desired) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Ptrace = true
	_, err := inject.InjectFollowChild(cmd, stateOf(d))
	if err != nil {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		return mapError(err)
	}
	return nil
}
