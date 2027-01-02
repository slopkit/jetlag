package control

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
)

func TestShiftWithWakeIsMonotonic(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", Offset: "1h", Wake: true}))
	if !r.Processes[0].Monotonic || fmt.Sprint(h.be.woken) != "[10]" {
		t.Errorf("process %+v, woken %v; want a Monotonic Shift with wake", r.Processes[0], h.be.woken)
	}
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", Offset: "2h", Monotonic: true}))
	if len(h.be.woken) != 1 {
		t.Errorf("a shift without wake woke the process")
	}
}

// advance with wake changes nothing unless every process can have it.
func TestAdvanceWithWakeNeedsAMonotonicShift(t *testing.T) {
	h := newHarness()
	h.rs.set("tree:10", 10, 11)
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "tree:10", Offset: "1h", Wake: true}))
	h.rs.set("tree:10", 10, 11, 12)
	applied := len(h.be.applied)

	_, err := h.svc.Advance(ctx(), AdvanceRequest{Target: "tree:10", By: "1h", Wake: true})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeInvalid || !strings.Contains(e.Message, "process 12") || !strings.Contains(e.Message, "shift --wake") {
		t.Errorf("err = %v, want an invalid_request that names process 12 and shift --wake", err)
	}
	if len(h.be.applied) != applied {
		t.Errorf("the refused request changed %v", h.be.applied[applied:])
	}

	h.rs.set("tree:10", 10, 11)
	h.be.woken = nil
	r := must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "tree:10", By: "1h", Wake: true}))
	if !r.OK || r.Processes[1].Offset != "+2h" || fmt.Sprint(h.be.woken) != "[10 11]" {
		t.Errorf("result %+v, woken %v", r, h.be.woken)
	}
}

// A process that exits because its wait ended is what was asked for, not a failure.
func TestAProcessThatExitsWhenWokenIsSkipped(t *testing.T) {
	h := newHarness()
	h.rs.set("tree:10", 10, 11)
	h.be.applyErr[11] = clock.ErrProcessGone
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "tree:10", Offset: "1h", Wake: true}))
	if !r.OK || len(r.Processes) != 1 || len(r.Skipped) != 1 || r.Skipped[0].PID != 11 {
		t.Errorf("with wake: %+v", r)
	}
	r = must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "tree:10", Offset: "1h"}))
	if r.OK || len(r.Processes) != 2 {
		t.Errorf("without wake: %+v, want the failure reported", r)
	}
}

// A Monotonic Shift of a process Jetlag does not stay attached to warns about the
// waits it starts later.
func TestWarningAboutNewWaits(t *testing.T) {
	for _, tt := range []struct {
		name  string
		req   ShiftRequest
		bound bool
		warn  bool
	}{
		{"wall clock only", ShiftRequest{Offset: "1d"}, false, false},
		{"monotonic", ShiftRequest{Offset: "1d", Monotonic: true}, false, true},
		{"wake", ShiftRequest{Offset: "1d", Wake: true}, false, true},
		{"monotonic under jetlag run", ShiftRequest{Offset: "1d", Monotonic: true}, true, false},
		{"back to real time", ShiftRequest{Offset: "0s", Monotonic: true}, false, false},
	} {
		h := newHarness()
		h.be.bound = tt.bound
		h.rs.set("pid:10", 10)
		tt.req.Target = "pid:10"
		r := must(t)(h.svc.Shift(ctx(), tt.req))
		w := strings.Join(r.Warnings, "\n")
		if got := strings.Contains(w, "absolute deadline") && strings.Contains(w, "jetlag run"); got != tt.warn {
			t.Errorf("%s: warnings %q, want one about new waits: %v", tt.name, w, tt.warn)
		}
	}
}

// A process forked while its tree is being shifted gets the shift too, and an
// advance only once.
func TestAProcessForkedDuringAChangeIsIncluded(t *testing.T) {
	h := newHarness()
	h.rs.set("tree:10", 10)
	h.be.onApply = func(pid int) {
		if pid == 10 {
			h.rs.set("tree:10", 10, 11)
		}
	}
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "tree:10", Offset: "1d"}))
	if len(r.Processes) != 2 || r.Processes[1].Offset != "+1d" {
		t.Errorf("shift: %+v", r.Processes)
	}
	// 12 was forked after its parent was advanced, 13 before.
	h.rs.set("tree:10", 10, 11)
	h.be.onApply = func(pid int) {
		if pid == 11 {
			h.be.states[13] = clock.State{Mode: clock.Advancing, Offset: 24 * 3600e9, Injected: true}
			h.be.states[12] = clock.State{Mode: clock.Advancing, Offset: 25 * 3600e9, Injected: true}
			h.rs.set("tree:10", 10, 11, 12, 13)
		}
	}
	r = must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "tree:10", By: "1h"}))
	if len(r.Processes) != 4 {
		t.Fatalf("advance: %+v", r.Processes)
	}
	for _, p := range r.Processes {
		if p.Offset != "+1d1h" {
			t.Errorf("process %d at %s after the advance, want +1d1h", p.PID, p.Offset)
		}
	}
}
