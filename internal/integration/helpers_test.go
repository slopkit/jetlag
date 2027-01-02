//go:build linux && amd64

// Package integration runs Jetlag against real processes: children of the test
// binary that print their clock, shifted through epochd. Nothing here needs
// root. Tests skip when the environment forbids ptrace.
package integration

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// The test binary doubles as a target program: with JETLAG_TARGET=print it
// prints "<pid> go <wall unix ms> <monotonic ms since start>" every 50 ms.
//
// With JETLAG_TARGET=spawn it starts that program as its own child and waits,
// the way `cargo run` starts the program it built.
func TestMain(m *testing.M) {
	switch os.Getenv("JETLAG_TARGET") {
	case "print":
		printClock()
		return
	case "wait":
		waitWhenTold()
		return
	case "spawn":
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "JETLAG_TARGET=print")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			os.Exit(1)
		}
		return
	}
	// The jetlag binaries these tests start must never send telemetry.
	_ = os.Setenv("DO_NOT_TRACK", "1")
	code := m.Run()
	for _, dir := range buildDirs {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

// buildDirs are the directories the tests built programs in.
var (
	buildDirs   []string
	buildDirsMu sync.Mutex
)

// buildDir makes a directory that is removed when all tests are done.
func buildDir(name string) (string, error) {
	dir, err := os.MkdirTemp("", name)
	if err == nil {
		buildDirsMu.Lock()
		defer buildDirsMu.Unlock()
		buildDirs = append(buildDirs, dir)
	}
	return dir, err
}

func printClock() {
	start := time.Now()
	for {
		fmt.Printf("%d go %d %d\n", os.Getpid(), time.Now().UnixMilli(), time.Since(start).Milliseconds())
		// Not time.Sleep: a runtime timer armed on a shifted monotonic clock
		// would wait for the whole shift if the shift were taken away again.
		ts := syscall.Timespec{Nsec: 50_000_000}
		_ = syscall.Nanosleep(&ts, nil)
	}
}

// reading is one line a target printed.
type reading struct {
	wall time.Time
	mono time.Duration
}

// child is a running target process and the lines it printed.
type child struct {
	t   *testing.T
	cmd *exec.Cmd
	pid int

	mu    sync.Mutex
	last  reading
	count int
}

// goTarget starts the test binary as a target.
func goTarget(t *testing.T) *child {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "JETLAG_TARGET=print")
	return startChild(t, cmd)
}

// rustTarget builds and starts the Rust spike target, or skips.
func rustTarget(t *testing.T) *child {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping the Rust build in -short mode")
	}
	cargo, err := exec.LookPath("cargo")
	if err != nil {
		t.Skip("cargo not found")
	}
	root := repoRoot(t)
	out := t.TempDir()
	build := exec.Command(cargo, "build", "--release", "--quiet")
	build.Dir = filepath.Join(root, "spikes", "epochd", "targets", "rstime")
	build.Env = append(os.Environ(), "CARGO_TARGET_DIR="+out)
	if b, err := build.CombinedOutput(); err != nil {
		t.Skipf("cannot build the Rust target: %v\n%s", err, b)
	}
	return startChild(t, exec.Command(filepath.Join(out, "release", "rstime")))
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func startChild(t *testing.T, cmd *exec.Cmd) *child {
	t.Helper()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &child{t: t, cmd: cmd, pid: cmd.Process.Pid}
	t.Cleanup(c.stop)
	go c.read(out)
	c.waitLines(2)
	return c
}

func (c *child) stop() {
	_ = c.cmd.Process.Kill()
	_ = c.cmd.Wait()
}

func (c *child) read(r interface{ Read([]byte) (int, error) }) {
	sc := bufio.NewScanner(bufio.NewReader(r))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 {
			continue
		}
		ms, e1 := strconv.ParseInt(f[2], 10, 64)
		mono, e2 := strconv.ParseInt(f[3], 10, 64)
		if e1 != nil || e2 != nil {
			continue
		}
		c.mu.Lock()
		c.last = reading{wall: time.UnixMilli(ms), mono: time.Duration(mono) * time.Millisecond}
		c.count++
		c.mu.Unlock()
	}
}

func (c *child) waitLines(n int) {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	c.mu.Lock()
	want := c.count + n
	c.mu.Unlock()
	for {
		c.mu.Lock()
		got := c.count
		c.mu.Unlock()
		if got >= want {
			return
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("pid %d printed no new line within 10s", c.pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fresh returns a reading printed after the call. It skips one line so a line
// already in flight when the shift landed is not used.
func (c *child) fresh() reading {
	c.t.Helper()
	c.waitLines(3)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// skew is how far the child's clock is ahead of real time.
func (c *child) skew() time.Duration {
	r := c.fresh()
	return time.Until(r.wall)
}

// within reports whether got is within tol of want.
func within(got, want, tol time.Duration) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= tol
}

// tolerance covers the 50 ms print interval, scheduling and the lines in flight.
const tolerance = 1500 * time.Millisecond

func newService() *control.Service {
	return &control.Service{Backend: clock.Epochd{}, Resolver: target.Resolver{}}
}

var bg = context.Background()

// skipIfPtraceBlocked skips the test when even a child cannot be injected,
// which happens in sandboxes that forbid ptrace altogether.
func skipIfPtraceBlocked(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "operation not permitted") {
		t.Skipf("ptrace is not allowed here: %v", err)
	}
}

func pidTarget(c *child) string { return "pid:" + strconv.Itoa(c.pid) }
