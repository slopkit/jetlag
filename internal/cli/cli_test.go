package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// recorder is a Controller that records the request it got.
type recorder struct {
	op     string
	req    any
	result *control.Result
	err    error
}

func (r *recorder) res(op string, req any) (*control.Result, error) {
	r.op, r.req = op, req
	return r.result, r.err
}
func (r *recorder) Resolve(_ context.Context, q control.TargetRequest) (*control.Resolution, error) {
	r.op, r.req = "resolve", q
	if r.err != nil {
		return nil, r.err
	}
	return &control.Resolution{Target: q.Target, Processes: []target.Process{{PID: 7, Comm: "app", Cmdline: "app --x"}}, Skipped: []target.Skipped{{PID: 8, Comm: "z", Reason: "zombie"}}}, nil
}
func (r *recorder) Status(_ context.Context, q control.TargetRequest) (*control.Result, error) {
	return r.res("status", q)
}
func (r *recorder) Shift(_ context.Context, q control.ShiftRequest) (*control.Result, error) {
	return r.res("shift", q)
}
func (r *recorder) Freeze(_ context.Context, q control.FreezeRequest) (*control.Result, error) {
	return r.res("freeze", q)
}
func (r *recorder) Unfreeze(_ context.Context, q control.TargetRequest) (*control.Result, error) {
	return r.res("unfreeze", q)
}
func (r *recorder) Advance(_ context.Context, q control.AdvanceRequest) (*control.Result, error) {
	return r.res("advance", q)
}
func (r *recorder) Reset(_ context.Context, q control.TargetRequest) (*control.Result, error) {
	return r.res("reset", q)
}

func goodResult() *control.Result {
	return &control.Result{
		Target: "pid:7", OK: true,
		Processes: []control.ProcessState{{PID: 7, Comm: "app", Mode: clock.Advancing, Offset: "+30d", OffsetSeconds: 2592000, Time: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Injected: true}},
	}
}

type run struct {
	code           int
	stdout, stderr string
	rec            *recorder
	server, token  string
}

func invoke(t *testing.T, rec *recorder, env map[string]string, args ...string) run {
	t.Helper()
	var out, errb bytes.Buffer
	r := run{rec: rec}
	e := Env{
		Stdout: &out, Stderr: &errb,
		Getenv: func(k string) string { return env[k] },
		NewController: func(server, token string) control.Controller {
			r.server, r.token = server, token
			return rec
		},
	}
	r.code = Run(context.Background(), args, e)
	r.stdout, r.stderr = out.String(), errb.String()
	return r
}

func TestShiftBuildsRequest(t *testing.T) {
	rec := &recorder{result: goodResult()}
	r := invoke(t, rec, nil, "shift", "--target", "pid:7", "--offset", "30d", "--freeze")
	if r.code != 0 {
		t.Fatalf("code %d, stderr %q", r.code, r.stderr)
	}
	got := rec.req.(control.ShiftRequest)
	if got != (control.ShiftRequest{Target: "pid:7", Offset: "30d", Freeze: true}) {
		t.Errorf("request = %+v", got)
	}
	for _, want := range []string{"pid:7: 1 process", "PID", "advancing", "+30d", "2027-01-01T00:00:00Z"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, r.stdout)
		}
	}
}

func TestShiftAtAndMonotonicAreForwarded(t *testing.T) {
	rec := &recorder{result: goodResult()}
	invoke(t, rec, nil, "shift", "--target", "cgroup:/a", "--at", "2030-01-01T00:00:00Z", "--monotonic")
	got := rec.req.(control.ShiftRequest)
	if got.At != "2030-01-01T00:00:00Z" || !got.Monotonic || got.Target != "cgroup:/a" {
		t.Errorf("request = %+v", got)
	}
}

func TestWakeIsForwarded(t *testing.T) {
	rec := &recorder{result: goodResult()}
	invoke(t, rec, nil, "shift", "--target", "pid:7", "--offset", "1h", "--wake")
	if got := rec.req.(control.ShiftRequest); got != (control.ShiftRequest{Target: "pid:7", Offset: "1h", Wake: true}) {
		t.Errorf("shift request = %+v", got)
	}
	invoke(t, rec, nil, "advance", "--wake", "1h", "--target", "pid:7")
	if got := rec.req.(control.AdvanceRequest); got != (control.AdvanceRequest{Target: "pid:7", By: "1h", Wake: true}) {
		t.Errorf("advance request = %+v", got)
	}
}

func TestWarningsGoToStderr(t *testing.T) {
	res := goodResult()
	res.Warnings = []string{"mind the gap"}
	for _, args := range [][]string{
		{"shift", "--target", "pid:7", "--offset", "1h"},
		{"shift", "--target", "pid:7", "--offset", "1h", "--json"},
	} {
		r := invoke(t, &recorder{result: res}, nil, args...)
		if !strings.Contains(r.stderr, "warning: mind the gap") || (strings.Contains(r.stdout, "mind the gap") != (len(args) == 6)) {
			t.Errorf("%v: stdout %q, stderr %q", args, r.stdout, r.stderr)
		}
	}
}

func TestAdvanceAcceptsAmountBeforeOrAfterFlags(t *testing.T) {
	for _, args := range [][]string{
		{"advance", "--target", "pid:7", "1h"},
		{"advance", "1h", "--target", "pid:7"},
		{"advance", "--target=pid:7", "--", "1h"},
	} {
		rec := &recorder{result: goodResult()}
		r := invoke(t, rec, nil, args...)
		if r.code != 0 || rec.req.(control.AdvanceRequest) != (control.AdvanceRequest{Target: "pid:7", By: "1h"}) {
			t.Errorf("%v: code %d req %+v stderr %s", args, r.code, rec.req, r.stderr)
		}
	}
	// A negative amount is not mistaken for a flag when after "--".
	rec := &recorder{result: goodResult()}
	invoke(t, rec, nil, "advance", "--target", "pid:7", "--", "-30m")
	if got := rec.req.(control.AdvanceRequest).By; got != "-30m" {
		t.Errorf("by = %q", got)
	}
}

func TestSimpleOperations(t *testing.T) {
	for _, op := range []string{"freeze", "unfreeze", "reset", "status"} {
		rec := &recorder{result: goodResult()}
		r := invoke(t, rec, nil, op, "--target", "pid:7")
		if r.code != 0 || rec.op != op {
			t.Errorf("%s: code %d op %q stderr %s", op, r.code, rec.op, r.stderr)
		}
	}
	rec := &recorder{result: goodResult()}
	invoke(t, rec, nil, "freeze", "--target", "pid:7", "--at", "2030-01-01T00:00:00Z")
	if got := rec.req.(control.FreezeRequest); got.At != "2030-01-01T00:00:00Z" {
		t.Errorf("freeze request = %+v", got)
	}
}

func TestResolvePrintsProcessesAndSkips(t *testing.T) {
	rec := &recorder{}
	r := invoke(t, rec, nil, "resolve", "--target", "cgroup:/a")
	if r.code != 0 {
		t.Fatalf("code %d %s", r.code, r.stderr)
	}
	for _, want := range []string{"cgroup:/a: 1 process", "7", "app --x", "skipped 8 z: zombie"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, r.stdout)
		}
	}
}

func TestJSONOutput(t *testing.T) {
	rec := &recorder{result: goodResult()}
	r := invoke(t, rec, nil, "status", "--target", "pid:7", "--json")
	var got control.Result
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || !got.OK || got.Processes[0].PID != 7 {
		t.Errorf("stdout is not the JSON result: %v\n%s", err, r.stdout)
	}
}

func TestUsageErrors(t *testing.T) {
	tests := [][]string{
		nil,
		{"frobnicate"},
		{"shift", "--offset", "1d"},             // no target
		{"shift", "--target", "pid:1", "extra"}, // stray argument
		{"advance", "--target", "pid:1"},        // no amount
		{"advance", "--target", "pid:1", "1h", "2h"}, // two amounts
		{"reset"},                             // no target
		{"shift", "--bogus"},                  // unknown flag
		{"serve", "--listen", "0.0.0.0:7420"}, // exposed without a token
		{"serve", "--listen", "nonsense"},     // not host:port
		{"run"},                               // no command
		{"run", "--wake", "--", "true"},       // nothing waits yet
		{"run", "--freeze", "--", "true"},     // freeze without a time
		{"run", "--offset", "1d", "--at", "2030-01-01T00:00:00Z", "--", "true"},
	}
	for _, args := range tests {
		rec := &recorder{result: goodResult()}
		r := invoke(t, rec, nil, args...)
		if r.code != 2 {
			t.Errorf("%v: code %d, want 2 (stderr %q)", args, r.code, r.stderr)
		}
		if rec.op != "" {
			t.Errorf("%v: a usage error reached the controller (%s)", args, rec.op)
		}
	}
}

func TestRequestErrorExitsNonZeroWithMessage(t *testing.T) {
	rec := &recorder{err: &control.Error{Code: control.CodeUnsupported, Message: "nothing to shift here"}}
	r := invoke(t, rec, nil, "shift", "--target", "pid:7", "--offset", "1d", "--monotonic")
	if r.code != 1 || !strings.Contains(r.stderr, "nothing to shift here") {
		t.Errorf("code %d stderr %q", r.code, r.stderr)
	}
}

func TestPartialFailureExitsNonZeroAndHintsAtPermissions(t *testing.T) {
	res := goodResult()
	res.OK = false
	res.Processes = append(res.Processes, control.ProcessState{PID: 9, Comm: "other", Error: &control.ProcessError{Code: "permission_denied", Message: "permission denied: ptrace"}})
	rec := &recorder{result: res}
	r := invoke(t, rec, nil, "shift", "--target", "cgroup:/a", "--offset", "1d")
	if r.code != 1 {
		t.Errorf("code = %d", r.code)
	}
	if !strings.Contains(r.stdout, "ERROR") || !strings.Contains(r.stdout, "permission_denied") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
	if !strings.Contains(r.stderr, "1 of 2 processes failed") || !strings.Contains(r.stderr, "CAP_SYS_PTRACE") {
		t.Errorf("stderr:\n%s", r.stderr)
	}
}

func TestServerAndTokenSources(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("filetoken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		env        map[string]string
		args       []string
		wantServer string
		wantToken  string
	}{
		{"local", nil, nil, "", ""},
		{"env url", map[string]string{"JETLAG_URL": "http://h:1"}, nil, "http://h:1", ""},
		{"flag beats env", map[string]string{"JETLAG_URL": "http://h:1"}, []string{"--server", "http://x:2"}, "http://x:2", ""},
		{"env token", map[string]string{"JETLAG_TOKEN": " envtoken "}, nil, "", "envtoken"},
		{"token file", nil, []string{"--token-file", tokenFile}, "", "filetoken"},
		{"token file beats env token", map[string]string{"JETLAG_TOKEN": "envtoken"}, []string{"--token-file", tokenFile}, "", "filetoken"},
	}
	for _, c := range cases {
		rec := &recorder{result: goodResult()}
		r := invoke(t, rec, c.env, append([]string{"status", "--target", "pid:7"}, c.args...)...)
		if r.code != 0 || r.server != c.wantServer || r.token != c.wantToken {
			t.Errorf("%s: code %d server %q token %q (stderr %s)", c.name, r.code, r.server, r.token, r.stderr)
		}
	}
	rec := &recorder{result: goodResult()}
	if r := invoke(t, rec, nil, "status", "--target", "pid:7", "--token-file", filepath.Join(dir, "missing")); r.code == 0 {
		t.Error("a missing token file must fail")
	}
}

func TestVersionAndHelp(t *testing.T) {
	r := invoke(t, &recorder{}, nil, "version")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "jetlag ") {
		t.Errorf("version: %d %q", r.code, r.stdout)
	}
	r = invoke(t, &recorder{}, nil, "help")
	if r.code != 0 || !strings.Contains(r.stdout, "jetlag shift") {
		t.Errorf("help: %d", r.code)
	}
	r = invoke(t, &recorder{}, nil, "shift", "-h")
	if r.code != 0 || !strings.Contains(r.stderr, "-offset") {
		t.Errorf("shift -h: %d %q", r.code, r.stderr)
	}
}
