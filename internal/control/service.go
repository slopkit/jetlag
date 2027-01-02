package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// Service runs Jetlag's operations in this process.
//
// A Service keeps no record of which processes it shifted: it asks them. The
// one exception is the watch list of cgroup Targets, which Reconcile uses to
// cover processes that start inside a Target while a shift is active.
type Service struct {
	Backend  clock.Backend
	Resolver Resolver
	// Now returns real time. It defaults to time.Now.
	Now func() time.Time
	// Continuous says a reconciler runs for this Service (jetlag serve), so
	// processes that start later in a cgroup Target get the shift too. When
	// false, results for cgroup Targets carry a warning that they will not.
	Continuous bool
	Logger     *slog.Logger
	// Child is the pid `jetlag run` started. When set, the Target `child`
	// (or no Target at all) means `tree:<Child>`, the program and the
	// processes it started, so callers of a run's API need not know the pid.
	Child int

	mu      sync.Mutex
	watches map[string]watch
	// reconcileErrs remembers the last error logged per pid so a process
	// that cannot be shifted is reported once, not on every pass.
	reconcileErrs map[int]string
}

// ChildTarget names the command a `jetlag run` started (see Service.Child).
const ChildTarget = "child"

// Resolver turns a Target into processes. target.Resolver is the real one.
type Resolver interface {
	Resolve(target.Target) (target.Resolution, error)
}

type watch struct {
	target  target.Target
	desired clock.Desired
}

var _ Controller = (*Service)(nil)

// NewService returns a Service over the real epochd, /proc and cgroup tree.
func NewService() *Service {
	return &Service{Backend: clock.Epochd{}, Resolver: target.Resolver{}}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// resolve parses and resolves a Target, mapping failures to *Error.
func (s *Service) resolve(spec string) (target.Target, target.Resolution, error) {
	if s.Child != 0 && (spec == "" || spec == ChildTarget) {
		spec = fmt.Sprintf("tree:%d", s.Child)
	}
	t, err := target.Parse(spec)
	if err != nil {
		return t, target.Resolution{}, invalid("%v", err)
	}
	res, err := s.Resolver.Resolve(t)
	if errors.Is(err, target.ErrNotFound) {
		return t, res, &Error{Code: CodeNotFound, Message: err.Error()}
	}
	if err != nil {
		return t, res, invalid("%v", err)
	}
	return t, res, nil
}

// Resolve implements Controller.
func (s *Service) Resolve(_ context.Context, req TargetRequest) (*Resolution, error) {
	t, res, err := s.resolve(req.Target)
	if err != nil {
		return nil, err
	}
	return &Resolution{Target: t.String(), Processes: nonNil(res.Processes), Skipped: res.Skipped, Notes: res.Notes}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Status implements Controller.
func (s *Service) Status(_ context.Context, req TargetRequest) (*Result, error) {
	t, res, err := s.resolve(req.Target)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := s.newResult(t, res, now)
	for _, p := range res.Processes {
		out.Processes = append(out.Processes, s.observe(p, now, nil))
	}
	finish(out)
	return out, nil
}

// Shift implements Controller.
func (s *Service) Shift(_ context.Context, req ShiftRequest) (*Result, error) {
	if (req.Offset == "") == (req.At == "") {
		return nil, invalid("exactly one of offset and at is required")
	}
	if req.Wake && req.Freeze {
		return nil, invalid("wake cannot be combined with freeze: a Freeze makes no wait due. Shift with wake first, then freeze")
	}
	now := s.now()
	var offset time.Duration
	if req.Offset != "" {
		d, err := clock.ParseOffset(req.Offset)
		if err != nil {
			return nil, invalid("%v", err)
		}
		offset = d
	} else {
		at, err := parseTime(req.At)
		if err != nil {
			return nil, invalid("%v", err)
		}
		offset = at.Sub(now)
	}
	want := clock.Desired{Offset: offset, Monotonic: req.Monotonic || req.Wake, Wake: req.Wake}
	if req.Freeze {
		want = clock.Desired{Frozen: true, At: now.Add(offset), Monotonic: req.Monotonic}
	}
	t, res, err := s.resolve(req.Target)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.newResult(t, res, now)
	s.each(t, res, func(p target.Process) {
		ps := s.observe(p, now, func() error { return s.Backend.Apply(p.PID, want) })
		out.add(ps, req.Wake)
	})
	s.setWatch(t, want)
	s.warnNotContinuous(out, t)
	s.warnNewWaits(out)
	finish(out)
	return out, nil
}

// each calls f for the processes of res, and for a tree also for those started
// meanwhile: a fork copies the clock its parent has at that moment, so a child
// forked just before its parent's turn would be left behind.
func (s *Service) each(t target.Target, res target.Resolution, f func(target.Process)) {
	seen := map[int]bool{}
	for round := 0; ; round++ {
		more := false
		for _, p := range res.Processes {
			if !seen[p.PID] {
				seen[p.PID], more = true, true
				f(p)
			}
		}
		if !more || t.Kind != target.Tree || round == maxRounds {
			return
		}
		var err error
		if res, err = s.Resolver.Resolve(t); err != nil {
			return
		}
	}
}

// maxRounds bounds how often each looks for new processes.
const maxRounds = 5

// Freeze implements Controller.
func (s *Service) Freeze(_ context.Context, req FreezeRequest) (*Result, error) {
	var at time.Time
	if req.At != "" {
		v, err := parseTime(req.At)
		if err != nil {
			return nil, invalid("%v", err)
		}
		at = v
	}
	t, res, err := s.resolve(req.Target)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	// Freezing keeps a Monotonic Shift the lowest pid has.
	mono := false
	explicit := !at.IsZero()
	if !explicit {
		at = now
	}
	for _, p := range res.Processes { // lowest pid first
		if st, err := s.Backend.Read(p.PID); err == nil {
			if !explicit {
				at = st.Time(now)
			}
			mono = st.Monotonic
			break
		}
	}
	want := clock.Desired{Frozen: true, At: at, Monotonic: mono}
	out := s.newResult(t, res, now)
	s.each(t, res, func(p target.Process) {
		out.Processes = append(out.Processes, s.observe(p, now, func() error { return s.Backend.Apply(p.PID, want) }))
	})
	s.setWatch(t, want)
	s.warnNotContinuous(out, t)
	finish(out)
	return out, nil
}

// Unfreeze implements Controller.
func (s *Service) Unfreeze(_ context.Context, req TargetRequest) (*Result, error) {
	return s.change(req.Target, false, func(st clock.State, now time.Time) (clock.Desired, bool) {
		if st.Mode != clock.Frozen {
			return clock.Desired{}, false // nothing to unfreeze
		}
		return clock.Desired{Offset: st.At.Sub(now), Monotonic: st.Monotonic}, true
	})
}

// Advance implements Controller.
func (s *Service) Advance(_ context.Context, req AdvanceRequest) (*Result, error) {
	by, err := clock.ParseOffset(req.By)
	if err != nil {
		return nil, invalid("by: %v", err)
	}
	return s.change(req.Target, req.Wake, func(st clock.State, now time.Time) (clock.Desired, bool) {
		d := advanced(st, by)
		d.Wake = req.Wake
		return d, true
	})
}

// advanced is the Wall Clock st moved by by. A process on real time moves from
// real time.
func advanced(st clock.State, by time.Duration) clock.Desired {
	if st.Mode == clock.Frozen {
		return clock.Desired{Frozen: true, At: st.At.Add(by), Monotonic: st.Monotonic}
	}
	return clock.Desired{Offset: st.Offset + by, Monotonic: st.Monotonic}
}

// change applies a per-process transformation of the current state. With wake, f
// asks for waits to be ended, which every process must be able to have.
func (s *Service) change(spec string, wake bool, f func(clock.State, time.Time) (clock.Desired, bool)) (*Result, error) {
	t, res, err := s.resolve(spec)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if wake {
		for _, p := range res.Processes {
			if st, err := s.Backend.Read(p.PID); err == nil && !st.Monotonic {
				return nil, invalid("advance with wake needs a Monotonic Shift, and process %d (%s) has none: use shift with wake (jetlag shift --wake) instead. Nothing was changed", p.PID, p.Comm)
			}
		}
	}
	out := s.newResult(t, res, now)
	var remembered *clock.Desired
	first := map[int]bool{}
	for _, p := range res.Processes {
		first[p.PID] = true
	}
	var given []clock.Desired
	s.each(t, res, func(p target.Process) {
		st, rerr := s.Backend.Read(p.PID)
		var op func() error
		if rerr == nil {
			// A process started meanwhile may have copied the clock its parent got
			// from this very change.
			done := !first[p.PID] && slices.ContainsFunc(given, func(d clock.Desired) bool { return matches(st, d) })
			if want, ok := f(st, now); ok && !done {
				op = func() error { return s.Backend.Apply(p.PID, want) }
				given = append(given, want)
				if remembered == nil {
					remembered = &want
				}
			}
		} else {
			op = func() error { return rerr }
		}
		out.add(s.observe(p, now, op), wake)
	})
	if remembered != nil {
		s.setWatch(t, *remembered)
	} else if len(res.Processes) == 0 {
		s.adjustWatch(t, now, f)
	}
	s.warnNotContinuous(out, t)
	if wake {
		s.warnNewWaits(out)
	}
	finish(out)
	return out, nil
}

// matches reports whether a process in state st has the clock d asks for.
func matches(st clock.State, d clock.Desired) bool {
	if st.Monotonic != d.Monotonic || (st.Mode == clock.Frozen) != d.Frozen {
		return false
	}
	if d.Frozen {
		return st.At.Equal(d.At)
	}
	return st.Offset == d.Offset
}

// Reset implements Controller.
func (s *Service) Reset(_ context.Context, req TargetRequest) (*Result, error) {
	t, res, err := s.resolve(req.Target)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := s.newResult(t, res, now)
	s.each(t, res, func(p target.Process) {
		out.Processes = append(out.Processes, s.observe(p, now, func() error { return s.Backend.Uninstall(p.PID) }))
	})
	delete(s.watches, t.String())
	finish(out)
	return out, nil
}

func (s *Service) newResult(t target.Target, res target.Resolution, now time.Time) *Result {
	return &Result{Target: t.String(), Now: now, Processes: []ProcessState{}, Skipped: res.Skipped, Warnings: append([]string(nil), res.Notes...)}
}

// add appends a process. With wake, one that is gone is no failure: it ran on and
// exited because its wait, or that of a process it waited for, ended.
func (r *Result) add(ps ProcessState, wake bool) {
	if wake && ps.Error != nil && ps.Error.Code == "process_gone" {
		r.Skipped = append(r.Skipped, target.Skipped{PID: ps.PID, Comm: ps.Comm, Reason: "exited after it was woken"})
		return
	}
	r.Processes = append(r.Processes, ps)
}

func finish(r *Result) {
	r.OK = r.Failed() == 0
}

// warnNotContinuous adds the warning that a one-shot shift of a cgroup misses
// processes that start later.
func (s *Service) warnNotContinuous(r *Result, t target.Target) {
	if t.Kind.Watchable() && !s.Continuous {
		r.Warnings = append(r.Warnings, "one-shot: processes that start in this Target later are not shifted; run jetlag serve to cover them")
	}
	if t.Kind == target.Cgroup && len(r.Processes) == 0 {
		r.Warnings = append(r.Warnings, "the cgroup has no shiftable processes right now")
	}
}

// warnNewWaits adds the warning that waits which start under a Monotonic Shift take
// too long in processes Jetlag does not stay attached to.
func (s *Service) warnNewWaits(r *Result) {
	binder, _ := s.Backend.(clock.Binder)
	var pids []string
	for _, p := range r.Processes {
		if p.Error == nil && p.Monotonic && p.OffsetSeconds != 0 && (binder == nil || !binder.Bound(p.PID)) {
			pids = append(pids, strconv.Itoa(p.PID))
		}
	}
	if len(pids) == 0 {
		return
	}
	who := "process " + pids[0]
	if n := len(pids); n > 1 {
		who = fmt.Sprintf("%d processes (%s", n, strings.Join(pids[:min(n, 5)], ", "))
		if n > 5 {
			who += ", ..."
		}
		who += ")"
	}
	r.Warnings = append(r.Warnings, "Jetlag does not stay attached to "+who+": a wait started from now on with an absolute deadline (Python's time.sleep, Rust's recv_timeout) lasts longer by the Offset, or ends at once if the Offset is negative. Start the program with jetlag run to keep new waits to their length")
}

// observe runs op (if any) on the process and reports its resulting state.
func (s *Service) observe(p target.Process, now time.Time, op func() error) ProcessState {
	ps := ProcessState{PID: p.PID, Comm: p.Comm, Cmdline: p.Cmdline, Pod: p.Pod, Node: p.Node}
	if op != nil {
		if err := op(); err != nil {
			ps.Error = classify(err)
			return ps
		}
	}
	st, err := s.Backend.Read(p.PID)
	if err != nil {
		ps.Error = classify(err)
		return ps
	}
	ps.Mode = st.Mode
	ps.Monotonic = st.Monotonic
	ps.Injected = st.Injected
	ps.Generation = st.Generation
	ps.Time = st.Time(now).UTC()
	off := ps.Time.Sub(now)
	ps.Offset = clock.FormatOffset(off)
	ps.OffsetSeconds = int64(off.Round(time.Second) / time.Second)
	return ps
}

func classify(err error) *ProcessError {
	pe := &ProcessError{Code: "failed", Message: err.Error()}
	switch {
	case errors.Is(err, clock.ErrPermission):
		pe.Code = "permission_denied"
	case errors.Is(err, clock.ErrProcessGone):
		pe.Code = "process_gone"
	case errors.Is(err, clock.ErrHooksLost):
		pe.Code = "injection_lost"
	}
	return pe
}

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, errors.New("at: want an RFC 3339 time such as 2030-01-01T00:00:00Z")
	}
	return t, nil
}

// --- watches and the reconciler -------------------------------------------

// setWatch records the Wall Clock a cgroup Target should have, for Reconcile.
// Callers hold s.mu. A Desired that equals real time removes the watch.
func (s *Service) setWatch(t target.Target, d clock.Desired) {
	if !t.Kind.Watchable() {
		return
	}
	if !d.Frozen && d.Offset == 0 {
		delete(s.watches, t.String())
		return
	}
	if s.watches == nil {
		s.watches = map[string]watch{}
	}
	d.Wake = false // the wait a process is in when it joins is not to be cut short
	s.watches[t.String()] = watch{target: t, desired: d}
}

// adjustWatch applies a per-process change to the recorded Wall Clock of an
// empty cgroup Target, so a later arrival matches what the others would be.
func (s *Service) adjustWatch(t target.Target, now time.Time, f func(clock.State, time.Time) (clock.Desired, bool)) {
	w, ok := s.watches[t.String()]
	if !ok {
		return
	}
	st := clock.State{Mode: clock.Advancing, Offset: w.desired.Offset}
	if w.desired.Frozen {
		st = clock.State{Mode: clock.Frozen, At: w.desired.At}
	}
	if d, changed := f(st, now); changed {
		s.setWatch(t, d)
	}
}

// Watched lists the cgroup Targets the reconciler is keeping shifted.
func (s *Service) Watched() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.watches {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Reconcile makes every process in every watched cgroup Target match that
// Target's Wall Clock, injecting processes that started (or exec'd) since the
// last pass. It returns how many processes it touched.
func (s *Service) Reconcile(ctx context.Context) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	touched := 0
	keys := make([]string, 0, len(s.watches))
	for k := range s.watches {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if ctx.Err() != nil {
			return touched
		}
		w := s.watches[k]
		res, err := s.Resolver.Resolve(w.target)
		if err != nil {
			continue
		}
		for _, p := range res.Processes {
			st, err := s.Backend.Read(p.PID)
			if err != nil || st.Mode != clock.Real {
				continue
			}
			if err := s.Backend.Apply(p.PID, w.desired); err != nil {
				if s.reconcileErrs[p.PID] != err.Error() {
					if s.reconcileErrs == nil {
						s.reconcileErrs = map[int]string{}
					}
					s.reconcileErrs[p.PID] = err.Error()
					s.log().Warn("reconcile: could not shift process", "target", k, "pid", p.PID, "comm", p.Comm, "error", err)
				}
				continue
			}
			delete(s.reconcileErrs, p.PID)
			s.log().Info("reconcile: shifted new process", "target", k, "pid", p.PID, "comm", p.Comm)
			touched++
		}
	}
	return touched
}

// RunReconciler calls Reconcile every interval until ctx ends.
func (s *Service) RunReconciler(ctx context.Context, interval time.Duration) {
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			s.Reconcile(ctx)
		}
	}
}
