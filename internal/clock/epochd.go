//go:build linux && amd64

package clock

import (
	"errors"
	"fmt"
	"os/exec"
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

var _ Backend = Epochd{}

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
		return State{}, mapError(err)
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
	if f := followerOf(pid); f != nil {
		return mapError(f.Set(pid, stateOf(d)))
	}
	h, err := inject.Adopt(pid)
	switch {
	case err == nil:
		return mapError(h.SetState(stateOf(d)))
	case errors.Is(err, inject.ErrNotInjected):
		_, err = inject.Inject(pid, stateOf(d))
		return mapError(err)
	default:
		return mapError(err)
	}
}

// Uninstall implements Backend.
//
// For a followed tree the first call ends the following and uninstalls the
// whole tree (ptrace cannot be attached twice, so it must stop first); the
// calls for its other processes then find nothing left to do.
func (e Epochd) Uninstall(pid int) error {
	if f := followerOf(pid); f != nil {
		return mapError(f.Reset())
	}
	_, err := inject.Reset(pid)
	return mapError(err)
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
