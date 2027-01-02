package control

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

var t0 = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

// fakeBackend keeps a Wall Clock per pid in memory.
type fakeBackend struct {
	mu       sync.Mutex
	now      func() time.Time
	states   map[int]clock.State
	applyErr map[int]error
	applied  []int // pids Apply was called for, in order
	woken    []int // those with Wake
	bound    bool  // what Bound says of every pid
	onApply  func(pid int)
}

func newFakeBackend(now func() time.Time) *fakeBackend {
	return &fakeBackend{now: now, states: map[int]clock.State{}, applyErr: map[int]error{}}
}

func (b *fakeBackend) Read(pid int) (clock.State, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.states[pid]
	if st.Mode == "" {
		st.Mode = clock.Real
	}
	if st.Mode == clock.Frozen {
		st.Offset = st.At.Sub(b.now())
	}
	return st, nil
}

func (b *fakeBackend) Apply(pid int, d clock.Desired) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.applyErr[pid]; err != nil {
		return err
	}
	b.applied = append(b.applied, pid)
	if d.Wake {
		b.woken = append(b.woken, pid)
	}
	if b.onApply != nil {
		b.onApply(pid)
	}
	gen := b.states[pid].Generation + 1
	if d.Frozen {
		b.states[pid] = clock.State{Mode: clock.Frozen, At: d.At, Injected: true, Generation: gen, Monotonic: d.Monotonic}
	} else {
		b.states[pid] = clock.State{Mode: clock.Advancing, Offset: d.Offset, Injected: true, Generation: gen, Monotonic: d.Monotonic}
	}
	return nil
}

// Bound implements clock.Binder.
func (b *fakeBackend) Bound(int) bool { return b.bound }

func (b *fakeBackend) Uninstall(pid int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.states, pid)
	return nil
}

// fakeResolver returns a fixed process list per target.
type fakeResolver struct {
	mu    sync.Mutex
	procs map[string][]int
}

func (r *fakeResolver) set(spec string, pids ...int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.procs == nil {
		r.procs = map[string][]int{}
	}
	r.procs[spec] = pids
}

func (r *fakeResolver) Resolve(t target.Target) (target.Resolution, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pids, ok := r.procs[t.String()]
	if !ok {
		return target.Resolution{}, target.ErrNotFound
	}
	var res target.Resolution
	for _, pid := range pids {
		res.Processes = append(res.Processes, target.Process{PID: pid, Comm: "app"})
	}
	return res, nil
}

type harness struct {
	svc *Service
	be  *fakeBackend
	rs  *fakeResolver
	now time.Time
}

func newHarness() *harness {
	h := &harness{now: t0, rs: &fakeResolver{}}
	now := func() time.Time { return h.now }
	h.be = newFakeBackend(now)
	h.svc = &Service{Backend: h.be, Resolver: h.rs, Now: now}
	return h
}

func ctx() context.Context { return context.Background() }

// must unwraps a (*Result, error) pair: must(t)(svc.Shift(...)).
func must(t *testing.T) func(*Result, error) *Result {
	return func(r *Result, err error) *Result {
		t.Helper()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return r
	}
}

func TestShiftOffset(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", Offset: "30d"}))
	if !r.OK || len(r.Processes) != 1 {
		t.Fatalf("result = %+v", r)
	}
	p := r.Processes[0]
	if p.Mode != clock.Advancing || p.Offset != "+30d" || p.OffsetSeconds != 30*86400 || !p.Time.Equal(t0.Add(30*24*time.Hour)) || !p.Injected {
		t.Errorf("process state = %+v", p)
	}
}

func TestShiftAtAndFreeze(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	at := t0.Add(48 * time.Hour).Format(time.RFC3339)
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", At: at, Freeze: true}))
	p := r.Processes[0]
	if p.Mode != clock.Frozen || !p.Time.Equal(t0.Add(48*time.Hour)) {
		t.Errorf("process state = %+v", p)
	}
	// Real time moves on; the frozen clock does not.
	h.now = h.now.Add(time.Hour)
	st := must(t)(h.svc.Status(ctx(), TargetRequest{Target: "pid:10"})).Processes[0]
	if st.Mode != clock.Frozen || !st.Time.Equal(t0.Add(48*time.Hour)) {
		t.Errorf("status after an hour = %+v", st)
	}
}

func TestShiftRejects(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	tests := []struct {
		name string
		req  ShiftRequest
		code string
	}{
		{"neither offset nor at", ShiftRequest{Target: "pid:10"}, CodeInvalid},
		{"both", ShiftRequest{Target: "pid:10", Offset: "1d", At: "2030-01-01T00:00:00Z"}, CodeInvalid},
		{"bad offset", ShiftRequest{Target: "pid:10", Offset: "tomorrow"}, CodeInvalid},
		{"bad at", ShiftRequest{Target: "pid:10", At: "next week"}, CodeInvalid},
		{"wake and freeze", ShiftRequest{Target: "pid:10", Offset: "1d", Freeze: true, Wake: true}, CodeInvalid},
		{"bad target", ShiftRequest{Target: "nonsense", Offset: "1d"}, CodeInvalid},
		{"unknown target", ShiftRequest{Target: "pid:99", Offset: "1d"}, CodeNotFound},
	}
	for _, tt := range tests {
		_, err := h.svc.Shift(ctx(), tt.req)
		var e *Error
		if !errors.As(err, &e) || e.Code != tt.code {
			t.Errorf("%s: err = %v, want code %s", tt.name, err, tt.code)
		}
	}
	if len(h.be.applied) != 0 {
		t.Errorf("a rejected request must not touch any process, applied = %v", h.be.applied)
	}
}

func TestFreezeDefaultsToCurrentWallClock(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10, 11)
	// pid 10 is shifted +10d, pid 11 is real. Freeze with no --at stops both at
	// what the lowest pid shows.
	h.be.states[10] = clock.State{Mode: clock.Advancing, Offset: 240 * time.Hour, Injected: true}
	r := must(t)(h.svc.Freeze(ctx(), FreezeRequest{Target: "cgroup:/app"}))
	want := t0.Add(240 * time.Hour)
	for _, p := range r.Processes {
		if p.Mode != clock.Frozen || !p.Time.Equal(want) {
			t.Errorf("pid %d = %+v, want frozen at %v", p.PID, p, want)
		}
	}
}

func TestFreezeAtGivenInstantAndUnfreeze(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	must(t)(h.svc.Freeze(ctx(), FreezeRequest{Target: "pid:10", At: "2030-06-15T12:00:00Z"}))
	h.now = h.now.Add(3 * time.Hour)
	r := must(t)(h.svc.Unfreeze(ctx(), TargetRequest{Target: "pid:10"}))
	p := r.Processes[0]
	wantNow := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)
	if p.Mode != clock.Advancing || !p.Time.Equal(wantNow) {
		t.Errorf("after unfreeze = %+v, want advancing from %v", p, wantNow)
	}
	// Unfreezing a clock that is not frozen changes nothing.
	gen := p.Generation
	r = must(t)(h.svc.Unfreeze(ctx(), TargetRequest{Target: "pid:10"}))
	if r.Processes[0].Generation != gen {
		t.Errorf("unfreeze of a running clock wrote to the process")
	}
}

func TestAdvance(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10, 11, 12)
	h.be.states[10] = clock.State{Mode: clock.Advancing, Offset: 24 * time.Hour, Injected: true}
	h.be.states[11] = clock.State{Mode: clock.Frozen, At: t0.Add(100 * time.Hour), Injected: true}
	// 12 is not injected.
	r := must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "cgroup:/app", By: "1h"}))
	byPID := map[int]ProcessState{}
	for _, p := range r.Processes {
		byPID[p.PID] = p
	}
	if p := byPID[10]; p.Mode != clock.Advancing || p.OffsetSeconds != 25*3600 {
		t.Errorf("advancing pid = %+v", p)
	}
	if p := byPID[11]; p.Mode != clock.Frozen || !p.Time.Equal(t0.Add(101*time.Hour)) {
		t.Errorf("frozen pid = %+v", p)
	}
	if p := byPID[12]; p.Mode != clock.Advancing || p.OffsetSeconds != 3600 {
		t.Errorf("real pid should move one hour ahead of real time, got %+v", p)
	}
}

func TestAdvanceRewindsAndRejectsBadInput(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", Offset: "2d"}))
	r := must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "pid:10", By: "-1d"}))
	if r.Processes[0].OffsetSeconds != 86400 {
		t.Errorf("offset after rewind = %d", r.Processes[0].OffsetSeconds)
	}
	if _, err := h.svc.Advance(ctx(), AdvanceRequest{Target: "pid:10", By: ""}); err == nil {
		t.Error("empty by must be rejected")
	}
}

func TestResetUninstalls(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", Offset: "30d"}))
	r := must(t)(h.svc.Reset(ctx(), TargetRequest{Target: "pid:10"}))
	p := r.Processes[0]
	if p.Mode != clock.Real || p.Injected || p.OffsetSeconds != 0 {
		t.Errorf("after reset = %+v", p)
	}
	if _, still := h.be.states[10]; still {
		t.Error("reset must uninstall the process")
	}
}

func TestPerProcessErrorsDoNotHideOthers(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10, 11, 12)
	h.be.applyErr[10] = clock.ErrPermission
	h.be.applyErr[12] = errors.New("boom")
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "cgroup:/app", Offset: "1d"}))
	if r.OK || r.Failed() != 2 {
		t.Fatalf("ok = %v failed = %d", r.OK, r.Failed())
	}
	codes := map[int]string{}
	for _, p := range r.Processes {
		if p.Error != nil {
			codes[p.PID] = p.Error.Code
		}
	}
	if codes[10] != "permission_denied" || codes[12] != "failed" || codes[11] != "" {
		t.Errorf("codes = %v", codes)
	}
	if h.be.states[11].Mode != clock.Advancing {
		t.Error("the healthy process must still be shifted")
	}
}

func TestResolveIsADryRun(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10, 11)
	res, err := h.svc.Resolve(ctx(), TargetRequest{Target: "cgroup:/app"})
	if err != nil || len(res.Processes) != 2 {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	if len(h.be.applied) != 0 || len(h.be.states) != 0 {
		t.Error("resolve must not touch processes")
	}
	h.rs.set("cgroup:/empty")
	res, err = h.svc.Resolve(ctx(), TargetRequest{Target: "cgroup:/empty"})
	if err != nil || res.Processes == nil || len(res.Processes) != 0 {
		t.Errorf("empty resolution must be an empty list, got %+v, %v", res, err)
	}
}

func TestCgroupWarnsWhenOneShot(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10)
	r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "cgroup:/app", Offset: "1d"}))
	if len(r.Warnings) == 0 {
		t.Error("a one-shot cgroup shift should warn that later processes are not covered")
	}
	h.svc.Continuous = true
	r = must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "cgroup:/app", Offset: "1d"}))
	if len(r.Warnings) != 0 {
		t.Errorf("warnings with a reconciler = %v", r.Warnings)
	}
}

func TestReconcileCoversNewProcesses(t *testing.T) {
	h := newHarness()
	h.svc.Continuous = true
	h.rs.set("cgroup:/app", 10)
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "cgroup:/app", Offset: "30d"}))

	if n := h.svc.Reconcile(ctx()); n != 0 {
		t.Errorf("nothing new, but reconcile touched %d", n)
	}
	// A new process starts in the cgroup.
	h.rs.set("cgroup:/app", 10, 20)
	if n := h.svc.Reconcile(ctx()); n != 1 {
		t.Errorf("reconcile touched %d, want 1", n)
	}
	if st := h.be.states[20]; st.Mode != clock.Advancing || st.Offset != 30*24*time.Hour {
		t.Errorf("new process = %+v", st)
	}
	// pid 10 exec'd and lost its hooks.
	delete(h.be.states, 10)
	if n := h.svc.Reconcile(ctx()); n != 1 || h.be.states[10].Mode != clock.Advancing {
		t.Errorf("exec'd process not re-injected (touched %d)", n)
	}
}

func TestReconcileFollowsFreezeAdvanceAndReset(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10)
	must(t)(h.svc.Freeze(ctx(), FreezeRequest{Target: "cgroup:/app", At: "2030-01-01T00:00:00Z"}))
	must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "cgroup:/app", By: "1h"}))

	h.rs.set("cgroup:/app", 10, 20)
	h.svc.Reconcile(ctx())
	st := h.be.states[20]
	if st.Mode != clock.Frozen || !st.At.Equal(time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("new process = %+v, want frozen at 01:00", st)
	}

	must(t)(h.svc.Reset(ctx(), TargetRequest{Target: "cgroup:/app"}))
	if w := h.svc.Watched(); len(w) != 0 {
		t.Errorf("reset must stop watching, still watching %v", w)
	}
	h.rs.set("cgroup:/app", 10, 20, 30)
	if n := h.svc.Reconcile(ctx()); n != 0 {
		t.Errorf("after reset reconcile touched %d", n)
	}
}

func TestEmptyCgroupIsWatchedAndAdjusted(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app")
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "cgroup:/app", Offset: "1d"}))
	must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "cgroup:/app", By: "1d"}))
	h.rs.set("cgroup:/app", 5)
	h.svc.Reconcile(ctx())
	if st := h.be.states[5]; st.Offset != 48*time.Hour {
		t.Errorf("late process = %+v, want +2d", st)
	}
}

func TestReconcileLogsAFailingProcessOnce(t *testing.T) {
	h := newHarness()
	h.rs.set("cgroup:/app", 10)
	must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "cgroup:/app", Offset: "1d"}))
	h.rs.set("cgroup:/app", 10, 20)
	h.be.applyErr[20] = clock.ErrPermission
	for i := 0; i < 3; i++ {
		if n := h.svc.Reconcile(ctx()); n != 0 {
			t.Fatalf("pass %d touched %d", i, n)
		}
	}
	if len(h.svc.reconcileErrs) != 1 {
		t.Errorf("reconcileErrs = %v", h.svc.reconcileErrs)
	}
}

func TestChildTargetMeansTheRunCommand(t *testing.T) {
	h := newHarness()
	h.rs.set("tree:42", 42)
	if _, err := h.svc.Status(ctx(), TargetRequest{Target: "child"}); err == nil {
		t.Fatal("`child` must be refused outside jetlag run")
	}
	h.svc.Child = 42
	for _, spec := range []string{"child", ""} {
		r := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: spec, Offset: "1d"}))
		if r.Target != "tree:42" || len(r.Processes) != 1 {
			t.Fatalf("target %q: result = %+v", spec, r)
		}
	}
}

// A Monotonic Shift is a per-process option that every later change keeps.
func TestMonotonicShiftIsKeptByLaterChanges(t *testing.T) {
	h := newHarness()
	h.rs.set("pid:10", 10)
	h.rs.set("pid:11", 11)

	res := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:10", Offset: "1d", Monotonic: true}))
	if !res.Processes[0].Monotonic {
		t.Fatalf("shift --monotonic: %+v", res.Processes[0])
	}
	if must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "pid:11", Offset: "1d"})).Processes[0].Monotonic {
		t.Error("a shift without --monotonic reports one")
	}

	for name, op := range map[string]func() (*Result, error){
		"advance":  func() (*Result, error) { return h.svc.Advance(ctx(), AdvanceRequest{Target: "pid:10", By: "1h"}) },
		"freeze":   func() (*Result, error) { return h.svc.Freeze(ctx(), FreezeRequest{Target: "pid:10"}) },
		"unfreeze": func() (*Result, error) { return h.svc.Unfreeze(ctx(), TargetRequest{Target: "pid:10"}) },
	} {
		r, err := op()
		if err != nil || !r.Processes[0].Monotonic {
			t.Errorf("%s dropped the Monotonic Shift: %+v, %v", name, r, err)
		}
	}
	if r := must(t)(h.svc.Advance(ctx(), AdvanceRequest{Target: "pid:11", By: "1h"})); r.Processes[0].Monotonic {
		t.Error("advance added a Monotonic Shift")
	}
	if r := must(t)(h.svc.Reset(ctx(), TargetRequest{Target: "pid:10"})); r.Processes[0].Monotonic {
		t.Errorf("reset left a Monotonic Shift: %+v", r.Processes[0])
	}
}

// The Target `child` of a `jetlag run` is the program and what it started.
func TestChildTargetIsTheTree(t *testing.T) {
	h := newHarness()
	h.svc.Child = 50
	h.rs.set("tree:50", 50, 51, 52)
	res := must(t)(h.svc.Shift(ctx(), ShiftRequest{Target: "child", Offset: "1d"}))
	if len(res.Processes) != 3 || res.Target != "tree:50" {
		t.Errorf("child resolved to %s with %d processes, want tree:50 with 3", res.Target, len(res.Processes))
	}
	if res = must(t)(h.svc.Status(ctx(), TargetRequest{})); len(res.Processes) != 3 {
		t.Errorf("an empty Target should mean the child tree: %+v", res)
	}
}
