//go:build !(linux && amd64)

package clock

import (
	"errors"
	"os/exec"
	"time"
)

// ErrUnsupportedPlatform is returned by every Epochd method off Linux x86-64,
// the only platform epochd supports.
var ErrUnsupportedPlatform = errors.New("epochd supports only Linux on x86-64")

// Epochd is the production Backend. On this platform it only returns
// ErrUnsupportedPlatform, so the rest of Jetlag still builds and tests.
type Epochd struct {
	Now func() time.Time
}

var _ Backend = Epochd{}

func (Epochd) Read(int) (State, error)        { return State{}, ErrUnsupportedPlatform }
func (Epochd) Apply(int, Desired) error       { return ErrUnsupportedPlatform }
func (Epochd) Uninstall(int) error            { return ErrUnsupportedPlatform }
func (Epochd) Start(*exec.Cmd, Desired, bool) (Tree, error) {
	return nil, ErrUnsupportedPlatform
}
