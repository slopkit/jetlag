//go:build linux && amd64

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// newCgroup creates a child cgroup of the test's own cgroup, which works when
// systemd delegated it to the user (a normal desktop or `systemd-run --user`
// session) and skips otherwise.
func newCgroup(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip("no /proc/self/cgroup")
	}
	own := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "0::"))
	if own == "" || strings.Contains(own, "\n") {
		t.Skip("not a cgroup v2 only system")
	}
	dir := filepath.Join("/sys/fs/cgroup", own, fmt.Sprintf("jetlag-test-%d", os.Getpid()))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skipf("cannot create a cgroup (not delegated?): %v", err)
	}
	t.Cleanup(func() {
		// Processes are killed by their own cleanups first (LIFO); rmdir needs it empty.
		for i := 0; i < 50; i++ {
			if os.Remove(dir) == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Logf("could not remove %s", dir)
	})
	return dir
}

func moveInto(t *testing.T, dir string, pid int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644); err != nil {
		t.Skipf("cannot move a process into the cgroup: %v", err)
	}
}

func TestCgroupTargetAndReconciler(t *testing.T) {
	dir := newCgroup(t)
	svc := newService()
	svc.Continuous = true
	tg := "cgroup:" + dir

	first := goTarget(t)
	moveInto(t, dir, first.pid)

	res, err := svc.Resolve(bg, control.TargetRequest{Target: tg})
	if err != nil || len(res.Processes) != 1 || res.Processes[0].PID != first.pid {
		t.Fatalf("resolve = %+v, %v", res, err)
	}

	out, err := svc.Shift(bg, control.ShiftRequest{Target: tg, Offset: "10d"})
	if err != nil || !out.OK {
		skipIfPtraceBlocked(t, errString(out))
		t.Fatalf("shift = %+v, %v", out, err)
	}
	if s := first.skew(); !within(s, 10*day, tolerance) {
		t.Errorf("first process skew = %v", s)
	}
	if len(out.Warnings) != 0 {
		t.Errorf("warnings with a reconciler: %v", out.Warnings)
	}

	// A process that starts in the Target later is shifted by the reconciler.
	second := goTarget(t)
	if s := second.skew(); !within(s, 0, tolerance) {
		t.Fatalf("a process outside the cgroup must not be shifted, skew %v", s)
	}
	moveInto(t, dir, second.pid)
	if n := svc.Reconcile(bg); n != 1 {
		t.Fatalf("reconcile touched %d processes, want 1", n)
	}
	if s := second.skew(); !within(s, 10*day, tolerance) {
		t.Errorf("late process skew = %v", s)
	}

	// Reset takes both back to real time.
	if r, err := svc.Reset(bg, control.TargetRequest{Target: tg}); err != nil || !r.OK || len(r.Processes) != 2 {
		t.Fatalf("reset = %+v, %v", r, err)
	}
	for _, c := range []*child{first, second} {
		if s := c.skew(); !within(s, 0, tolerance) {
			t.Errorf("pid %d skew after reset = %v", c.pid, s)
		}
	}
	if w := svc.Watched(); len(w) != 0 {
		t.Errorf("still watching %v after reset", w)
	}
}

// TestPermissionDeniedForNonDescendants needs ptrace_scope >= 1 and no
// CAP_SYS_PTRACE, which is the default for a normal user. A process reparented
// to init is not a descendant of the test, so Yama refuses it.
func TestPermissionDeniedForNonDescendants(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 >/dev/null 2>&1 & echo $!")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	b, err := cmd.Output()
	if err != nil {
		t.Skipf("cannot start a detached process: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("bad pid %q", b)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	// Wait for sh to exit so the sleep is reparented.
	time.Sleep(100 * time.Millisecond)

	svc := newService()
	res, err := svc.Shift(bg, control.ShiftRequest{Target: "pid:" + strconv.Itoa(pid), Offset: "1d"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		// Running as root, with CAP_SYS_PTRACE, or ptrace_scope=0: allowed.
		if _, rerr := svc.Reset(bg, control.TargetRequest{Target: "pid:" + strconv.Itoa(pid)}); rerr != nil {
			t.Logf("reset: %v", rerr)
		}
		t.Skip("this environment allows attaching to non-descendants")
	}
	p := res.Processes[0]
	if p.Error == nil || p.Error.Code != "permission_denied" {
		t.Fatalf("error = %+v, want permission_denied", p.Error)
	}
	if !strings.Contains(p.Error.Message, "CAP_SYS_PTRACE") {
		t.Errorf("the message should say what is needed: %q", p.Error.Message)
	}
	if p.Mode != "" && p.Mode != clock.Real {
		t.Errorf("mode = %q", p.Mode)
	}
}
