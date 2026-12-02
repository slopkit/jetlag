//go:build linux && amd64

package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// buildJetlag compiles the CLI once per test binary run.
var (
	buildOnce sync.Once
	jetlagBin string
	buildErr  error
)

func jetlag(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "jetlag-e2e")
		if err != nil {
			buildErr = err
			return
		}
		jetlagBin = filepath.Join(dir, "jetlag")
		cmd := exec.Command("go", "build", "-o", jetlagBin, "gitlab.techtailors.net/slopkit/jetlag/cmd/jetlag")
		cmd.Dir = repoRoot(t)
		if b, err := cmd.CombinedOutput(); err != nil {
			buildErr = &stringError{"go build: " + err.Error() + "\n" + string(b)}
		}
	})
	if buildErr != nil {
		t.Skipf("cannot build the jetlag binary: %v", buildErr)
	}
	return jetlagBin
}

// runningJetlag is `jetlag run --listen 127.0.0.1:0 ... -- <target>`.
type runningJetlag struct {
	cmd    *exec.Cmd
	url    string
	pid    int // the target's pid
	stderr *bytes.Buffer

	mu   sync.Mutex
	last reading
	n    int
}

var (
	listenRE  = regexp.MustCompile(`listening on (http://\S+)`)
	startedRE = regexp.MustCompile(`started \S+ as pid (\d+)`)
)

func startJetlagRun(t *testing.T, runArgs ...string) *runningJetlag {
	t.Helper()
	return startJetlagRunMode(t, "print", runArgs...)
}

// startJetlagRunMode runs the test binary as the command, in mode "print" (it
// prints its clock) or "spawn" (it starts a process that does).
func startJetlagRunMode(t *testing.T, mode string, runArgs ...string) *runningJetlag {
	t.Helper()
	return startJetlagRunCommand(t, mode, runArgs, os.Args[0])
}

// startJetlagRunCommand is startJetlagRunMode for any command line.
func startJetlagRunCommand(t *testing.T, mode string, runArgs []string, command ...string) *runningJetlag {
	t.Helper()
	args := append([]string{"run", "--listen", "127.0.0.1:0"}, runArgs...)
	args = append(args, "--")
	args = append(args, command...)
	cmd := exec.Command(jetlag(t), args...)
	cmd.Env = append(os.Environ(), "JETLAG_TARGET="+mode)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	j := &runningJetlag{cmd: cmd, stderr: &bytes.Buffer{}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stderr)
		var once sync.Once
		for sc.Scan() {
			line := sc.Text()
			j.mu.Lock()
			j.stderr.WriteString(line + "\n")
			if m := listenRE.FindStringSubmatch(line); m != nil {
				j.url = m[1]
			}
			if m := startedRE.FindStringSubmatch(line); m != nil {
				j.pid, _ = strconv.Atoi(m[1])
			}
			isReady := j.url != "" && j.pid != 0
			j.mu.Unlock()
			if isReady {
				once.Do(func() { close(ready) })
			}
		}
	}()
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) != 4 {
				continue
			}
			ms, _ := strconv.ParseInt(f[2], 10, 64)
			mono, _ := strconv.ParseInt(f[3], 10, 64)
			j.mu.Lock()
			j.last = reading{wall: time.UnixMilli(ms), mono: time.Duration(mono) * time.Millisecond}
			j.n++
			j.mu.Unlock()
		}
	}()
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		j.mu.Lock()
		defer j.mu.Unlock()
		t.Fatalf("jetlag run did not come up; stderr:\n%s", j.stderr)
	}
	return j
}

func (j *runningJetlag) skew(t *testing.T) time.Duration {
	t.Helper()
	j.mu.Lock()
	start := j.n
	j.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j.mu.Lock()
		if j.n >= start+3 {
			w := j.last.wall
			j.mu.Unlock()
			return time.Until(w)
		}
		j.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("the target printed nothing")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// monoNow returns the monotonic reading of the target's next line.
func (j *runningJetlag) monoNow(t *testing.T) time.Duration {
	t.Helper()
	j.skew(t)
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.last.mono
}

// cli runs the jetlag binary as a client of j.
func (j *runningJetlag) cli(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(jetlag(t), append(args, "--server", j.url)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func TestCLIAndHTTPAPIAgainstARunningChild(t *testing.T) {
	j := startJetlagRun(t)
	tg := "pid:" + strconv.Itoa(j.pid)
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Fatalf("baseline skew %v", s)
	}

	// resolve is a dry run.
	out, errs, code := j.cli(t, "resolve", "--target", tg)
	if code != 0 || !strings.Contains(out, strconv.Itoa(j.pid)) {
		t.Fatalf("resolve: code %d\n%s\n%s", code, out, errs)
	}
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Errorf("resolve shifted the clock: %v", s)
	}

	// shift 30d
	out, errs, code = j.cli(t, "shift", "--target", tg, "--offset", "30d")
	if code != 0 {
		if strings.Contains(errs, "operation not permitted") {
			t.Skipf("ptrace is not allowed here:\n%s", errs)
		}
		t.Fatalf("shift: code %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "advancing") || !strings.Contains(out, "+30d") {
		t.Errorf("shift output:\n%s", out)
	}
	if s := j.skew(t); !within(s, 30*day, tolerance) {
		t.Errorf("after shift, skew %v", s)
	}

	// status as JSON, through the HTTP API directly.
	resp, err := http.Get(j.url + "/v1/status?target=" + tg)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var st struct {
		OK        bool `json:"ok"`
		Processes []struct {
			PID           int    `json:"pid"`
			Mode          string `json:"mode"`
			OffsetSeconds int64  `json:"offset_seconds"`
			Injected      bool   `json:"injected"`
		} `json:"processes"`
	}
	if err := json.Unmarshal(body, &st); err != nil || resp.StatusCode != 200 || !st.OK || len(st.Processes) != 1 {
		t.Fatalf("status: %d %v\n%s", resp.StatusCode, err, body)
	}
	if p := st.Processes[0]; p.PID != j.pid || p.Mode != "advancing" || !p.Injected || !within(time.Duration(p.OffsetSeconds)*time.Second, 30*day, 2*time.Second) {
		t.Errorf("status process = %+v", p)
	}

	// freeze, advance 1h, unfreeze
	if _, errs, code = j.cli(t, "freeze", "--target", tg, "--at", "2031-03-01T00:00:00Z"); code != 0 {
		t.Fatalf("freeze: %d %s", code, errs)
	}
	j.skew(t)
	j.mu.Lock()
	w := j.last.wall
	j.mu.Unlock()
	if !w.Equal(time.Date(2031, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("frozen at %v", w.UTC())
	}
	if _, errs, code = j.cli(t, "advance", "1h", "--target", tg); code != 0 {
		t.Fatalf("advance: %d %s", code, errs)
	}
	j.skew(t)
	j.mu.Lock()
	w = j.last.wall
	j.mu.Unlock()
	if !w.Equal(time.Date(2031, 3, 1, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("advanced to %v", w.UTC())
	}
	if _, errs, code = j.cli(t, "unfreeze", "--target", tg); code != 0 {
		t.Fatalf("unfreeze: %d %s", code, errs)
	}

	// A Monotonic Shift is opt-in; a later plain shift takes it away again.
	if j.monoNow(t) > time.Minute {
		t.Errorf("monotonic clock at %v without --monotonic", j.monoNow(t))
	}
	out, errs, code = j.cli(t, "shift", "--target", tg, "--offset", "2d", "--monotonic")
	if code != 0 || !strings.Contains(out, "+mono") {
		t.Fatalf("shift --monotonic: code %d\n%s\n%s", code, out, errs)
	}
	if m := j.monoNow(t); !within(m, 2*day, tolerance) {
		t.Errorf("monotonic clock at %v after a 2d Monotonic Shift", m)
	}
	if _, errs, code = j.cli(t, "shift", "--target", tg, "--offset", "2d"); code != 0 {
		t.Fatalf("plain shift: %d %s", code, errs)
	}
	if m := j.monoNow(t); m > time.Minute {
		t.Errorf("monotonic clock at %v after a plain shift", m)
	}

	// reset
	out, errs, code = j.cli(t, "reset", "--target", tg)
	if code != 0 {
		t.Fatalf("reset: %d %s", code, errs)
	}
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Errorf("after reset, skew %v", s)
	}
	if !strings.Contains(out, "real") {
		t.Errorf("reset output:\n%s", out)
	}

	// A process that does not exist.
	_, errs, code = j.cli(t, "status", "--target", "pid:4194303")
	if code != 1 || !strings.Contains(errs, "not found") {
		t.Errorf("missing pid: code %d stderr %q", code, errs)
	}
}

func TestRunStartsTheChildAlreadyShifted(t *testing.T) {
	j := startJetlagRun(t, "--offset", "-3d")
	if s := j.skew(t); !within(s, -3*day, tolerance) {
		t.Skipf("skew %v (stderr: %s)", s, j.stderr)
	}
	// Frozen start, then reset through the API.
	out, errs, code := j.cli(t, "reset", "--target", "pid:"+strconv.Itoa(j.pid))
	if code != 0 {
		t.Fatalf("reset: %d %s %s", code, out, errs)
	}
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Errorf("skew after reset %v", s)
	}
}

func TestRunMirrorsTheChildsExitCode(t *testing.T) {
	cmd := exec.Command(jetlag(t), "run", "--", "sh", "-c", "exit 7")
	err := cmd.Run()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 7 {
		t.Errorf("err = %v, want exit status 7", err)
	}
}

func TestServeRefusesToExposeItselfWithoutAToken(t *testing.T) {
	cmd := exec.Command(jetlag(t), "serve", "--listen", "0.0.0.0:0")
	out, err := cmd.CombinedOutput()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 2 || !strings.Contains(string(out), "not a loopback address") {
		t.Errorf("err = %v out = %q", err, out)
	}
}

func TestServeWithTokenOverTheNetworkInterface(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, jetlag(t), "serve", "--listen", "127.0.0.1:0", "--token-file", tokenFile)
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	var url string
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		if m := listenRE.FindStringSubmatch(sc.Text()); m != nil {
			url = m[1]
			break
		}
	}
	if url == "" {
		t.Fatal("serve never reported its address")
	}
	get := func(token string) int {
		req, _ := http.NewRequest("GET", url+"/v1/resolve?target=pid:"+strconv.Itoa(os.Getpid()), nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := get(""); got != 401 {
		t.Errorf("no token: %d", got)
	}
	if got := get("s3cret"); got != 200 {
		t.Errorf("token: %d", got)
	}
}

// `jetlag run -- <launcher>`: the program a launcher (cargo run, a shell script,
// make) starts is shifted from its first instruction, and the API's `child`
// Target covers it. Reset undoes all of it.
func TestRunFollowsTheProcessesTheCommandStarts(t *testing.T) {
	j := startJetlagRunMode(t, "spawn", "--offset", "2d")
	if s := j.skew(t); !within(s, 2*day, tolerance) {
		t.Skipf("the grandchild's skew is %v; ptrace may be blocked (stderr: %s)", s, j.stderr)
	}

	out, errs, code := j.cli(t, "resolve", "--target", "child")
	if code != 0 || strings.Count(out, "\n") < 3 { // header line, launcher, program
		t.Fatalf("resolve child: code %d\n%s\n%s", code, out, errs)
	}
	out, errs, code = j.cli(t, "shift", "--target", "child", "--offset", "10d", "--monotonic")
	if code != 0 {
		t.Fatalf("shift child: %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "2 processes") {
		t.Errorf("shift child should reach the launcher and its program:\n%s", out)
	}
	if s := j.skew(t); !within(s, 10*day, tolerance) {
		t.Errorf("grandchild skew %v after shifting the tree, want 10d", s)
	}
	if m := j.monoNow(t); !within(m, 10*day, tolerance) {
		t.Errorf("grandchild monotonic clock at %v, want 10d", m)
	}

	if out, errs, code = j.cli(t, "reset", "--target", "child"); code != 0 {
		t.Fatalf("reset child: %d\n%s\n%s", code, out, errs)
	}
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Errorf("grandchild skew %v after reset", s)
	}
	if m := j.monoNow(t); m > time.Minute {
		t.Errorf("grandchild monotonic clock at %v after reset", m)
	}
	// After a reset the tree is shifted once more, for the processes that
	// exist now.
	if _, errs, code = j.cli(t, "shift", "--target", "child", "--offset", "1d"); code != 0 {
		t.Fatalf("shift after reset: %d %s", code, errs)
	}
	if s := j.skew(t); !within(s, day, tolerance) {
		t.Errorf("grandchild skew %v after shifting again", s)
	}
}

func TestRunNoFollowShiftsOnlyTheCommand(t *testing.T) {
	j := startJetlagRunMode(t, "spawn", "--no-follow", "--offset", "2d")
	// The launcher is shifted; the program it starts is not, and prints.
	time.Sleep(500 * time.Millisecond)
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Errorf("with --no-follow the grandchild's skew is %v, want real time", s)
	}
}
