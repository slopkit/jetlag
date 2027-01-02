//go:build linux && amd64

package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/api"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// The programs below do the same in their own way: for every line they read, they
// print "go", wait for the number of seconds the line names, and print "done".

func waitWhenTold() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		s, _ := strconv.Atoi(sc.Text())
		fmt.Println("go")
		time.Sleep(time.Duration(s) * time.Second)
		fmt.Println("done")
	}
}

const (
	pythonSleep = `
import sys, time
for line in sys.stdin:
    print("go", flush=True); time.sleep(int(line)); print("done", flush=True)
`
	pythonEvent = `
import sys, threading
for line in sys.stdin:
    print("go", flush=True); threading.Event().wait(int(line)); print("done", flush=True)
`
	nodeTimeout = `
const lines = require("readline").createInterface({ input: process.stdin });
lines.on("line", (s) => { console.log("go"); setTimeout(() => console.log("done"), s * 1000); });
`
	shellSleep = `while read -r s; do echo go; sleep "$s"; echo done; done`

	rustWaits = `
use std::{io::BufRead, sync::mpsc, thread, time::Duration};
fn main() {
    let channel = std::env::args().nth(1).as_deref() == Some("channel");
    let (_tx, rx) = mpsc::channel::<()>();
    for line in std::io::stdin().lock().lines() {
        let d = Duration::from_secs(line.unwrap().parse().unwrap());
        println!("go");
        if channel { let _ = rx.recv_timeout(d); } else { thread::sleep(d); }
        println!("done");
    }
}
`
)

var rustWaiter = sync.OnceValues(func() (string, error) {
	cargo, err := exec.LookPath("cargo")
	if err != nil {
		return "", err
	}
	dir, err := buildDir("jetlag-rust")
	if err != nil {
		return "", err
	}
	for name, text := range map[string]string{
		"Cargo.toml":  "[package]\nname = \"waits\"\nversion = \"0.0.0\"\nedition = \"2021\"\n",
		"src/main.rs": rustWaits,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			return "", err
		}
	}
	build := exec.Command(cargo, "build", "--release", "--quiet", "--offline")
	build.Dir = dir
	build.Env = append(os.Environ(), "CARGO_TARGET_DIR="+filepath.Join(dir, "target"))
	if b, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w\n%s", err, b)
	}
	return filepath.Join(dir, "target", "release", "waits"), nil
})

// waitPrograms are the programs by name. Each returns its command line, or skips.
var waitPrograms = []struct {
	name    string
	command func(t *testing.T) []string
}{
	{"go", func(*testing.T) []string { return []string{os.Args[0]} }},
	{"rust-sleep", func(t *testing.T) []string { return []string{rust(t)} }},
	{"rust-channel", func(t *testing.T) []string { return []string{rust(t), "channel"} }},
	{"python-sleep", func(t *testing.T) []string { return []string{tool(t, "python3"), "-c", pythonSleep} }},
	{"python-event", func(t *testing.T) []string { return []string{tool(t, "python3"), "-c", pythonEvent} }},
	{"node", func(t *testing.T) []string { return []string{tool(t, "node"), "-e", nodeTimeout} }},
	{"bash", func(t *testing.T) []string { return []string{tool(t, "bash"), "-c", shellSleep} }},
}

func rust(t *testing.T) string {
	t.Helper()
	bin, err := rustWaiter()
	if err != nil {
		t.Skipf("cannot build the Rust program: %v", err)
	}
	return bin
}

func tool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s is not available", name)
	}
	return path
}

// program is a running waitProgram.
type program struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    io.Writer
	lines chan string
	spec  string // its Target
	url   string // of the API that controls it

	mu     sync.Mutex
	stderr bytes.Buffer
}

func (p *program) begin() {
	p.t.Helper()
	p.cmd.Env = append(os.Environ(), "JETLAG_TARGET=wait")
	// Of its own group, so that the cleanup reaches what it started as well.
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := p.cmd.StdinPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	errs, err := p.cmd.StderrPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.in, p.lines = in, make(chan string, 100)
	p.t.Cleanup(func() {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		_ = p.cmd.Wait()
	})
	go func() {
		defer close(p.lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			p.lines <- sc.Text()
		}
	}()
	listening, started := make(chan string, 1), make(chan bool, 1)
	go func() {
		for sc := bufio.NewScanner(errs); sc.Scan(); {
			p.mu.Lock()
			p.stderr.WriteString(sc.Text() + "\n")
			p.mu.Unlock()
			if m := listenRE.FindStringSubmatch(sc.Text()); m != nil {
				listening <- m[1]
			}
			if startedRE.MatchString(sc.Text()) {
				started <- true
			}
		}
	}()
	if p.url != "" {
		return
	}
	timeout := time.After(15 * time.Second)
	for range 2 {
		select {
		case p.url = <-listening:
		case <-started:
		case <-timeout:
			p.t.Fatalf("jetlag run did not come up: %s", p.errors())
		}
	}
	p.spec = "child"
}

func (p *program) errors() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.String()
}

// alone starts command without Jetlag. The API that shifts it runs in this process,
// its parent, which may trace it without privilege.
func alone(t *testing.T, command ...string) *program {
	t.Helper()
	srv := httptest.NewServer((&api.Server{Controller: newService()}).Handler())
	t.Cleanup(srv.Close)
	p := &program{t: t, cmd: exec.Command(command[0], command[1:]...), url: srv.URL}
	p.begin()
	p.spec = "tree:" + strconv.Itoa(p.cmd.Process.Pid)
	time.Sleep(200 * time.Millisecond)
	return p
}

// underRun starts command with `jetlag run`.
func underRun(t *testing.T, command ...string) *program {
	t.Helper()
	args := append([]string{"run", "--listen", "127.0.0.1:0", "--offset", "0s", "--"}, command...)
	p := &program{t: t, cmd: exec.Command(jetlag(t), args...)}
	p.begin()
	return p
}

// jetlag runs the CLI on the program: `shift --offset 1h` becomes
// `shift --target <program> --offset 1h`. It skips where ptrace is not allowed.
func (p *program) jetlag(args ...string) (stdout, stderr string, code int) {
	p.t.Helper()
	full := append([]string{args[0], "--server", p.url, "--target", p.spec}, args[1:]...)
	cmd := exec.Command(jetlag(p.t), full...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if strings.Contains(out.String()+errs.String(), "operation not permitted") {
		p.t.Skipf("ptrace is not allowed here: %s%s", &out, &errs)
	}
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		p.t.Fatal(err)
	}
	return out.String(), errs.String(), code
}

func (p *program) must(args ...string) {
	p.t.Helper()
	if out, errs, code := p.jetlag(args...); code != 0 {
		p.t.Fatalf("jetlag %v: exit %d\n%s%s", args, code, out, errs)
	}
}

// line waits for the line want.
func (p *program) line(want string, within time.Duration) {
	p.t.Helper()
	select {
	case got, ok := <-p.lines:
		if !ok || got != want {
			p.t.Fatalf("the program printed %q (still running: %v), want %q; stderr: %s", got, ok, want, p.errors())
		}
	case <-time.After(within):
		p.t.Fatalf("no %q within %v; stderr: %s", want, within, p.errors())
	}
}

// wait has the program wait for d. It returns once the program is about to.
func (p *program) wait(d time.Duration) (since time.Time) {
	p.t.Helper()
	fmt.Fprintln(p.in, int(d.Seconds()))
	p.line("go", 20*time.Second)
	return time.Now()
}

// lasts checks that the wait that began at since ends after d, and not much later.
func (p *program) lasts(since time.Time, d, slack time.Duration) {
	p.t.Helper()
	p.line("done", d+slack+10*time.Second)
	if took := time.Since(since); took < d-50*time.Millisecond || took > d+slack {
		p.t.Errorf("the wait took %v, want %v and at most %v more", took, d, slack)
	}
}

// onEveryProgram runs test on every program, started by Jetlag and without it.
func onEveryProgram(t *testing.T, test func(t *testing.T, p *program)) {
	for _, w := range waitPrograms {
		t.Run(w.name, func(t *testing.T) {
			command := w.command(t)
			t.Run("run", func(t *testing.T) { t.Parallel(); test(t, underRun(t, command...)) })
			t.Run("attached", func(t *testing.T) { t.Parallel(); test(t, alone(t, command...)) })
		})
	}
}

func TestWakeEndsAWaitThatIsDue(t *testing.T) {
	onEveryProgram(t, func(t *testing.T, p *program) {
		since := p.wait(10 * time.Minute)
		time.Sleep(500 * time.Millisecond)
		p.must("shift", "--offset", "11m", "--wake")
		p.lasts(since, 0, 10*time.Second)
	})
}

// A wait longer than the jump loses the jump, in two steps here.
func TestWakeShortensAWaitThatIsNotDue(t *testing.T) {
	onEveryProgram(t, func(t *testing.T, p *program) {
		since := p.wait(30 * time.Second)
		time.Sleep(500 * time.Millisecond)
		p.must("shift", "--offset", "10s", "--wake")
		time.Sleep(500 * time.Millisecond)
		p.must("advance", "--wake", "15s")
		p.lasts(since, 5*time.Second, 3*time.Second)
	})
}

// The shift reaches the processes the command starts later, and every one of their
// waits lasts as long as asked, whatever happened to the clock before.
func TestWaitsUnderRunLastAsLongAsAsked(t *testing.T) {
	for _, w := range waitPrograms {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			// The program is a child that is forked and exec'd after the shift.
			command := append([]string{"sh", "-c", `read -r _; "$0" "$@"; exit 0`}, w.command(t)...)
			p := underRun(t, command...)
			p.must("shift", "--offset", "30d", "--monotonic")
			fmt.Fprintln(p.in, "start")
			changes := [][]string{
				nil,
				{"advance", "5d"},
				{"shift", "--offset", "1h", "--monotonic"},
				{"reset"},
				{"shift", "--offset", "60d", "--monotonic"},
				{"reset"},
			}
			if w.name == "node" {
				// Node aborts when its clock goes back to before it started.
				changes = append(changes[:2], changes[4])
			}
			for _, change := range changes {
				if change != nil {
					p.must(change...)
				}
				p.lasts(p.wait(time.Second), time.Second, 3*time.Second)
			}
		})
	}
}

// pythonThreads sleeps on many threads and compares each sleep with real time,
// which it reads with a system call of its own.
const pythonThreads = `
import ctypes, random, sys, threading, time
libc = ctypes.CDLL(None)
class timespec(ctypes.Structure): _fields_ = [("s", ctypes.c_long), ("n", ctypes.c_long)]
def real():
    ts = timespec(); libc.syscall(228, 1, ctypes.byref(ts)); return ts.s + ts.n / 1e9
stop, count = threading.Event(), [0] * 24
def work(i):
    mine = threading.Event()
    while not stop.is_set():
        d = random.random() / 20
        began = real()
        time.sleep(d) if i % 2 else mine.wait(d)
        took = real() - began
        count[i] += 1
        if took < d - 0.001 or took > d + 5: print(f"bad: {d:.4f} s took {took:.4f} s", flush=True)
threads = [threading.Thread(target=work, args=(i,)) for i in range(len(count))]
for t in threads: t.start()
print("go", flush=True)
sys.stdin.readline()
stop.set()
for t in threads: t.join()
print("done" if min(count) > 3 else f"too few waits: {count}", flush=True)
`

func TestManyThreadsWaitWhileTheClockMoves(t *testing.T) {
	p := underRun(t, tool(t, "python3"), "-c", pythonThreads)
	p.line("go", 20*time.Second)
	for range 5 {
		for _, change := range [][]string{
			{"shift", "--offset", "30d", "--monotonic"}, {"advance", "1h"}, {"advance", "--", "-2h"},
			{"shift", "--offset", "1m", "--monotonic"}, {"reset"},
		} {
			p.must(change...)
		}
	}
	fmt.Fprintln(p.in)
	p.line("done", 30*time.Second)
}

func statusLine(t *testing.T, pid, name string) string {
	t.Helper()
	b, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Without a Monotonic Shift the program runs as it always did: no filter, and its
// waits cost nothing extra.
func TestOnlyAMonotonicShiftInstallsTheFilter(t *testing.T) {
	j := startJetlagRunCommand(t, "", []string{"--offset", "30d"}, "sleep", "60")
	pid := strconv.Itoa(j.pid)
	own := statusLine(t, "self", "Seccomp_filters")
	if got := statusLine(t, pid, "Seccomp_filters"); got != own {
		t.Errorf("%s filters after a plain shift, want %s", got, own)
	}
	if _, errs, code := j.cli(t, "shift", "--target", "child", "--offset", "30d", "--monotonic"); code != 0 {
		if strings.Contains(errs, "operation not permitted") {
			t.Skip("ptrace is not allowed here")
		}
		t.Fatalf("shift: %d %s", code, errs)
	}
	if got := statusLine(t, pid, "Seccomp"); got != "2" {
		t.Errorf("Seccomp: %s after a Monotonic Shift, want 2", got)
	}
}

// Without its tracer a filtered program would get errors from its waits, so the
// kernel ends it with Jetlag.
func TestTheTreeDiesWithJetlagAfterAMonotonicShift(t *testing.T) {
	p := underRun(t, "sh", "-c", "sleep 300; exit 0")
	p.must("shift", "--offset", "1h", "--monotonic")
	out, _, _ := p.jetlag("status", "--json")
	var res control.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Processes) != 2 {
		t.Fatalf("status: %v\n%s", err, out)
	}
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		alive := 0
		for _, ps := range res.Processes {
			if syscall.Kill(ps.PID, 0) == nil {
				alive++
			}
		}
		if alive == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d processes outlived Jetlag", alive)
		}
	}
}

// For the same reason `jetlag run` stays until the processes the command left
// behind have exited, and then returns the command's exit code.
func TestRunWaitsForWhatTheCommandLeftBehind(t *testing.T) {
	cmd := exec.Command(jetlag(t), "run", "--offset", "1d", "--monotonic", "--", "sh", "-c", "(sleep 2; echo late) & exit 5")
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if strings.Contains(errs.String(), "operation not permitted") {
		t.Skip("ptrace is not allowed here")
	}
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 5 || out.String() != "late\n" || !strings.Contains(errs.String(), "it left running") {
		t.Errorf("err %v, stdout %q, stderr %q; want exit 5 after \"late\", and a word about waiting", err, &out, &errs)
	}
}

func TestWarningForProcessesJetlagDidNotStart(t *testing.T) {
	p := alone(t, "sleep", "7200")
	_, errs, _ := p.jetlag("shift", "--offset", "1h", "--wake")
	if !strings.Contains(errs, "absolute deadline") || !strings.Contains(errs, "jetlag run") {
		t.Errorf("stderr %q, want a warning that mentions jetlag run", errs)
	}
	out, _, _ := p.jetlag("shift", "--offset", "1h", "--monotonic", "--json")
	var res control.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || !strings.Contains(strings.Join(res.Warnings, ""), "jetlag run") {
		t.Errorf("warnings in the API's answer: %q (%v)", res.Warnings, err)
	}
	p = underRun(t, "sleep", "7200")
	if _, errs, _ := p.jetlag("shift", "--offset", "1h", "--wake"); strings.Contains(errs, "warning") {
		t.Errorf("under jetlag run there is nothing to warn about: %q", errs)
	}
}

func TestAdvanceWithWakeRefusesAWallClockShift(t *testing.T) {
	p := alone(t, "sleep", "600")
	p.must("shift", "--offset", "1h")
	_, errs, code := p.jetlag("advance", "--wake", "1h")
	if code != 1 || !strings.Contains(errs, "needs a Monotonic Shift") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
	if out, _, _ := p.jetlag("status"); !strings.Contains(out, "+1h ") {
		t.Errorf("the refused advance changed the clock:\n%s", out)
	}
}
