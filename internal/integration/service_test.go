//go:build linux && amd64

package integration

import (
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

const day = 24 * time.Hour

// lifecycle drives one child through every operation and checks what it prints.
func lifecycle(t *testing.T, c *child) {
	t.Helper()
	svc := newService()
	tg := pidTarget(c)

	if s := c.skew(); !within(s, 0, tolerance) {
		t.Fatalf("baseline skew = %v", s)
	}

	// Offset +30d.
	res, err := svc.Shift(bg, control.ShiftRequest{Target: tg, Offset: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		skipIfPtraceBlocked(t, errString(res))
		t.Fatalf("shift failed: %+v", res.Processes)
	}
	if s := c.skew(); !within(s, 30*day, tolerance) {
		t.Errorf("after shift +30d, skew = %v", s)
	}
	a := c.fresh()
	time.Sleep(600 * time.Millisecond)
	b := c.fresh()
	if b.wall.Sub(a.wall) < 500*time.Millisecond {
		t.Errorf("a shifted clock must keep running, advanced %v", b.wall.Sub(a.wall))
	}

	// Status reads the state from the process itself, through a fresh Service.
	st, err := newService().Status(bg, control.TargetRequest{Target: tg})
	if err != nil || !st.OK || st.Processes[0].Mode != clock.Advancing || !within(time.Duration(st.Processes[0].OffsetSeconds)*time.Second, 30*day, 2*time.Second) {
		t.Errorf("status = %+v, %v", st, err)
	}

	// Without the opt-in, the monotonic clock really is untouched.
	m1, w1 := c.fresh().mono, time.Now()
	time.Sleep(600 * time.Millisecond)
	m2, w2 := c.fresh().mono, time.Now()
	if !within(m2-m1, w2.Sub(w1), 400*time.Millisecond) {
		t.Errorf("monotonic clock moved %v in %v of real time", m2-m1, w2.Sub(w1))
	}

	// Freeze at an instant.
	at := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)
	if res, err = svc.Freeze(bg, control.FreezeRequest{Target: tg, At: at.Format(time.RFC3339)}); err != nil || !res.OK {
		t.Fatalf("freeze: %+v %v", res, err)
	}
	a = c.fresh()
	time.Sleep(600 * time.Millisecond)
	b = c.fresh()
	if !a.wall.Equal(at) || !b.wall.Equal(at) {
		t.Errorf("frozen clock read %v then %v, want %v", a.wall.UTC(), b.wall.UTC(), at)
	}

	// Advance the frozen clock by 1h.
	if res, err = svc.Advance(bg, control.AdvanceRequest{Target: tg, By: "1h"}); err != nil || !res.OK {
		t.Fatalf("advance: %+v %v", res, err)
	}
	if got := c.fresh().wall; !got.Equal(at.Add(time.Hour)) {
		t.Errorf("after advance, frozen clock reads %v, want %v", got.UTC(), at.Add(time.Hour))
	}

	// Unfreeze: runs again from there.
	if res, err = svc.Unfreeze(bg, control.TargetRequest{Target: tg}); err != nil || !res.OK {
		t.Fatalf("unfreeze: %+v %v", res, err)
	}
	a = c.fresh()
	time.Sleep(600 * time.Millisecond)
	b = c.fresh()
	if b.wall.Sub(a.wall) < 500*time.Millisecond || !within(a.wall.Sub(at.Add(time.Hour)), 0, tolerance) {
		t.Errorf("unfrozen clock: %v then %v, want to run on from %v", a.wall.UTC(), b.wall.UTC(), at.Add(time.Hour))
	}

	// Reset: real time again, and no trace of Injection.
	if res, err = svc.Reset(bg, control.TargetRequest{Target: tg}); err != nil || !res.OK {
		t.Fatalf("reset: %+v %v", res, err)
	}
	if s := c.skew(); !within(s, 0, tolerance) {
		t.Errorf("after reset, skew = %v", s)
	}
	if p := res.Processes[0]; p.Mode != clock.Real || p.Injected {
		t.Errorf("after reset the process still carries Injection: %+v", p)
	}
	st, err = newService().Status(bg, control.TargetRequest{Target: tg})
	if err != nil || st.Processes[0].Injected {
		t.Errorf("status after reset = %+v, %v", st, err)
	}
}

func errString(res *control.Result) error {
	for _, p := range res.Processes {
		if p.Error != nil {
			return &stringError{p.Error.Message}
		}
	}
	return nil
}

type stringError struct{ s string }

func (e *stringError) Error() string { return e.s }

func TestLifecycleStaticGoBinary(t *testing.T) {
	lifecycle(t, goTarget(t))
}

func TestLifecycleRustBinary(t *testing.T) {
	lifecycle(t, rustTarget(t))
}

func TestShiftByAbsoluteTime(t *testing.T) {
	c := goTarget(t)
	svc := newService()
	at := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	res, err := svc.Shift(bg, control.ShiftRequest{Target: pidTarget(c), At: at})
	if err != nil || !res.OK {
		skipIfPtraceBlocked(t, errString(res))
		t.Fatalf("shift: %+v %v", res, err)
	}
	if s := c.skew(); !within(s, -48*time.Hour, tolerance) {
		t.Errorf("skew = %v, want about -48h", s)
	}
}

func TestResolveDoesNotTouchTheProcess(t *testing.T) {
	c := goTarget(t)
	res, err := newService().Resolve(bg, control.TargetRequest{Target: pidTarget(c)})
	if err != nil || len(res.Processes) != 1 || res.Processes[0].PID != c.pid {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	if s := c.skew(); !within(s, 0, tolerance) {
		t.Errorf("resolve changed the clock: %v", s)
	}
	st, _ := newService().Status(bg, control.TargetRequest{Target: pidTarget(c)})
	if st.Processes[0].Injected {
		t.Error("resolve injected the process")
	}
}

func TestResetOfAnUntouchedProcessIsANoOp(t *testing.T) {
	c := goTarget(t)
	res, err := newService().Reset(bg, control.TargetRequest{Target: pidTarget(c)})
	if err != nil || !res.OK || res.Processes[0].Mode != clock.Real {
		t.Errorf("reset = %+v, %v", res, err)
	}
}

func TestShiftOfAMissingProcessIsNotFound(t *testing.T) {
	_, err := newService().Shift(bg, control.ShiftRequest{Target: "pid:4194303", Offset: "1d"})
	var ce *control.Error
	if e, ok := err.(*control.Error); !ok || e.Code != control.CodeNotFound {
		t.Errorf("err = %v (%T) %v", err, err, ce)
	}
}

// A Monotonic Shift moves the monotonic clock too; advance and freeze keep it,
// a plain shift or Reset ends it.
func TestMonotonicShift(t *testing.T) {
	c := goTarget(t)
	svc := newService()
	tg := pidTarget(c)
	res, err := svc.Shift(bg, control.ShiftRequest{Target: tg, Offset: "2d", Monotonic: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		skipIfPtraceBlocked(t, errString(res))
		t.Fatalf("shift failed: %+v", res.Processes)
	}
	if !res.Processes[0].Monotonic {
		t.Errorf("result does not report the Monotonic Shift: %+v", res.Processes[0])
	}
	if r := c.fresh(); !within(r.mono, 2*day, tolerance) || !within(time.Until(r.wall), 2*day, tolerance) {
		t.Errorf("wall skew %v, monotonic %v; want both 2d", time.Until(r.wall), r.mono)
	}
	if _, err := svc.Advance(bg, control.AdvanceRequest{Target: tg, By: "1d"}); err != nil {
		t.Fatal(err)
	}
	if r := c.fresh(); !within(r.mono, 3*day, tolerance) {
		t.Errorf("monotonic %v after advancing 1d, want 3d", r.mono)
	}
	at := time.Now().Add(4 * day).Truncate(time.Second)
	if _, err := svc.Freeze(bg, control.FreezeRequest{Target: tg, At: at.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	a := c.fresh()
	time.Sleep(400 * time.Millisecond)
	b := c.fresh()
	if !a.wall.Equal(at) || !b.wall.Equal(at) {
		t.Errorf("frozen wall clock read %v then %v, want %v", a.wall.UTC(), b.wall.UTC(), at.UTC())
	}
	if !within(a.mono, 4*day, tolerance) || b.mono <= a.mono {
		t.Errorf("monotonic %v then %v while the wall clock is frozen: want about 4d and still running", a.mono, b.mono)
	}
	rr, err := svc.Reset(bg, control.TargetRequest{Target: tg})
	if err != nil {
		t.Fatal(err)
	}
	if rr.Processes[0].Injected {
		t.Error("Reset must uninstall the hooks, but the process still reports them")
	}
	if r := c.fresh(); r.mono > time.Minute || !within(time.Until(r.wall), 0, tolerance) {
		t.Errorf("after reset: wall skew %v, monotonic %v", time.Until(r.wall), r.mono)
	}
}
