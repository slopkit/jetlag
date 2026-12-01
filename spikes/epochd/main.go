// Command epochd-spike is the J1 spike driver. It starts a target program as
// its own child (so it works without root under ptrace_scope=1), finds it by
// PID, and drives epochd's inject package through every Clock Shift phase:
// Offset, Freeze, advance, Reset and uninstall. It prints one line per phase
// and exits non-zero if any phase does not behave.
//
//	epochd-spike <target-binary>
package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bkaznowski/epochd/pkg/inject"
)

// reading is one parsed line of target output.
type reading struct {
	wall time.Time     // the wall clock the target saw
	mono time.Duration // the monotonic time since the target started
	seen time.Time     // the real time the line arrived
}

type feed struct {
	mu   sync.Mutex
	last reading
	n    int
}

func (f *feed) latest() reading {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

// fresh waits for a line that arrived after the call and returns it.
func (f *feed) fresh() reading {
	f.mu.Lock()
	start := f.n
	f.mu.Unlock()
	for {
		time.Sleep(20 * time.Millisecond)
		f.mu.Lock()
		if f.n >= start+2 { // skip the line that may have been in flight
			r := f.last
			f.mu.Unlock()
			return r
		}
		f.mu.Unlock()
	}
}

var failed bool

func check(name string, ok bool, detail string, args ...any) {
	status := "ok  "
	if !ok {
		status = "FAIL"
		failed = true
	}
	fmt.Printf("  [%s] %-34s %s\n", status, name, fmt.Sprintf(detail, args...))
}

func within(d, want, tol time.Duration) bool {
	diff := d - want
	if diff < 0 {
		diff = -diff
	}
	return diff <= tol
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: epochd-spike <target-binary>")
		os.Exit(2)
	}
	cmd := exec.Command(os.Args[1])
	out, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	fmt.Printf("target %s, pid %d (child of this process)\n", os.Args[1], pid)

	f := &feed{}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			p := strings.Fields(sc.Text())
			if len(p) != 4 {
				continue
			}
			ms, e1 := strconv.ParseInt(p[2], 10, 64)
			mono, e2 := strconv.ParseInt(p[3], 10, 64)
			if e1 != nil || e2 != nil {
				continue
			}
			f.mu.Lock()
			f.last = reading{time.UnixMilli(ms), time.Duration(mono) * time.Millisecond, time.Now()}
			f.n++
			f.mu.Unlock()
		}
	}()

	const tol = 2 * time.Second
	skew := func(r reading) time.Duration { return r.wall.Sub(time.Now()) }

	// Phase 0: baseline.
	r := f.fresh()
	check("baseline is real time", within(skew(r), 0, tol), "skew %v", skew(r).Round(time.Millisecond))

	// Phase 1: Offset +30 days, injected by PID (PTRACE_SEIZE, no root).
	const month = 30 * 24 * time.Hour
	t0 := time.Now()
	h, err := inject.InjectAtTime(pid, time.Now().Add(month))
	check("inject +30d by PID", err == nil, "error=%v, injection took %v", err, time.Since(t0).Round(time.Millisecond))
	if err != nil {
		os.Exit(1)
	}
	r = f.fresh()
	check("wall clock is +30d", within(skew(r), month, tol), "skew %v", skew(r).Round(time.Second))
	m1 := r.mono
	time.Sleep(1200 * time.Millisecond)
	r2 := f.fresh()
	check("wall clock still advances", r2.wall.Sub(r.wall) > time.Second, "advanced %v in 1.2s", r2.wall.Sub(r.wall).Round(10*time.Millisecond))
	check("monotonic is NOT shifted", within(r2.mono-m1, r2.seen.Sub(r.seen), 500*time.Millisecond), "mono advanced %v (real %v)", (r2.mono - m1).Round(10*time.Millisecond), r2.seen.Sub(r.seen).Round(10*time.Millisecond))

	// Phase 2: Freeze at a fixed instant.
	frozenAt := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)
	check("freeze at 2030-06-15T12:00Z", h.Freeze(frozenAt) == nil, "")
	a := f.fresh()
	time.Sleep(1200 * time.Millisecond)
	b := f.fresh()
	check("frozen clock does not move", a.wall.Equal(frozenAt) && b.wall.Equal(frozenAt), "read %s then %s", a.wall.UTC().Format(time.RFC3339Nano), b.wall.UTC().Format(time.RFC3339Nano))

	// Phase 3: advance a frozen clock by +1h (the Handle has no advance; the
	// caller computes the new instant, as faketime.Handle.Advance does).
	check("advance frozen by +1h", h.Freeze(frozenAt.Add(time.Hour)) == nil, "")
	a = f.fresh()
	check("frozen at 13:00Z", a.wall.Equal(frozenAt.Add(time.Hour)), "read %s", a.wall.UTC().Format(time.RFC3339))

	// Phase 4: unfreeze at that instant (advancing again).
	check("unfreeze (SetTime)", h.SetTime(frozenAt.Add(time.Hour)) == nil, "")
	a = f.fresh()
	time.Sleep(1200 * time.Millisecond)
	b = f.fresh()
	check("clock advances again", b.wall.Sub(a.wall) > time.Second, "advanced %v", b.wall.Sub(a.wall).Round(10*time.Millisecond))

	// Phase 5: Reset, as epochd documents it (SetTime(now)). The hooks stay.
	check("reset via SetTime(now)", h.SetTime(time.Now()) == nil, "")
	r = f.fresh()
	check("clock is real again", within(skew(r), 0, tol), "skew %v", skew(r).Round(time.Millisecond))

	// Phase 6: adopt from a fresh handle (what a separate CLI call would do),
	// shift again, then uninstall the hooks.
	h2, err := inject.Adopt(pid)
	check("adopt injected process", err == nil, "error=%v", err)
	if err == nil {
		check("shift -2h via adopted handle", h2.SetTime(time.Now().Add(-2*time.Hour)) == nil, "")
		r = f.fresh()
		check("wall clock is -2h", within(skew(r), -2*time.Hour, tol), "skew %v", skew(r).Round(time.Second))
		check("uninstall hooks", h2.Uninstall() == nil, "")
		r = f.fresh()
		check("clock is real after uninstall", within(skew(r), 0, tol), "skew %v", skew(r).Round(time.Millisecond))
		_, err = inject.Adopt(pid)
		check("adopt after uninstall fails", errors.Is(err, inject.ErrNotInjected), "error=%v", err)
	}

	if failed {
		fmt.Println("RESULT: FAIL")
		os.Exit(1)
	}
	fmt.Println("RESULT: PASS")
}
