//go:build linux && amd64

package clock

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"

	"github.com/bkaznowski/epochd/pkg/inject"
	"github.com/bkaznowski/epochd/pkg/procmem"
	"github.com/bkaznowski/epochd/pkg/trampoline"
)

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
	sec, nsec, mask, gen, err := trampoline.DecodeState(buf)
	if err != nil {
		return State{}, err
	}
	st := State{Injected: true, Generation: gen}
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

// Apply implements Backend.
func (e Epochd) Apply(pid int, d Desired) error {
	h, err := inject.Adopt(pid)
	switch {
	case err == nil:
		if d.Frozen {
			return mapError(h.Freeze(d.At))
		}
		return mapError(h.SetTime(e.now().Add(d.Offset)))
	case errors.Is(err, inject.ErrNotInjected):
		if d.Frozen {
			_, err = inject.InjectFrozen(pid, d.At)
		} else {
			_, err = inject.InjectAtTime(pid, e.now().Add(d.Offset))
		}
		return mapError(err)
	default:
		return mapError(err)
	}
}

// Uninstall implements Backend.
func (e Epochd) Uninstall(pid int) error {
	h, err := inject.Adopt(pid)
	if errors.Is(err, inject.ErrNotInjected) {
		return nil
	}
	if err != nil {
		return mapError(err)
	}
	return mapError(h.Uninstall())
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
func (e Epochd) Start(cmd *exec.Cmd, d Desired) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Ptrace = true
	var err error
	if d.Frozen {
		_, err = inject.InjectFrozenFollowChild(cmd, d.At)
	} else {
		_, err = inject.InjectAtTimeFollowChild(cmd, e.now().Add(d.Offset))
	}
	if err != nil {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		return mapError(err)
	}
	return nil
}
