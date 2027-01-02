package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// stub is a Controller that records its last call and returns canned answers.
type stub struct {
	called string
	got    any
	result *control.Result
	err    error
}

func (s *stub) rec(name string, req any) (*control.Result, error) {
	s.called, s.got = name, req
	return s.result, s.err
}

func (s *stub) Resolve(_ context.Context, r control.TargetRequest) (*control.Resolution, error) {
	s.called, s.got = "resolve", r
	if s.err != nil {
		return nil, s.err
	}
	return &control.Resolution{Target: r.Target}, nil
}
func (s *stub) Status(_ context.Context, r control.TargetRequest) (*control.Result, error) {
	return s.rec("status", r)
}
func (s *stub) Shift(_ context.Context, r control.ShiftRequest) (*control.Result, error) {
	return s.rec("shift", r)
}
func (s *stub) Freeze(_ context.Context, r control.FreezeRequest) (*control.Result, error) {
	return s.rec("freeze", r)
}
func (s *stub) Unfreeze(_ context.Context, r control.TargetRequest) (*control.Result, error) {
	return s.rec("unfreeze", r)
}
func (s *stub) Advance(_ context.Context, r control.AdvanceRequest) (*control.Result, error) {
	return s.rec("advance", r)
}
func (s *stub) Reset(_ context.Context, r control.TargetRequest) (*control.Result, error) {
	return s.rec("reset", r)
}

func okResult() *control.Result {
	return &control.Result{Target: "pid:1", OK: true, Now: time.Unix(1, 0).UTC(), Processes: []control.ProcessState{{PID: 1, Comm: "x", Mode: "advancing", OffsetSeconds: 60}}}
}

func serve(t *testing.T, s *stub, token string) (*httptest.Server, *Client) {
	t.Helper()
	srv := httptest.NewServer((&Server{Controller: s, Token: token, Version: "test"}).Handler())
	t.Cleanup(srv.Close)
	return srv, &Client{BaseURL: srv.URL, Token: token}
}

func TestRoundTripEveryOperation(t *testing.T) {
	s := &stub{result: okResult()}
	_, c := serve(t, s, "")
	ctx := context.Background()

	if _, err := c.Shift(ctx, control.ShiftRequest{Target: "pid:1", Offset: "30d", Freeze: true, Wake: true}); err != nil {
		t.Fatal(err)
	}
	if got := s.got.(control.ShiftRequest); s.called != "shift" || got.Offset != "30d" || !got.Freeze || !got.Wake || got.Target != "pid:1" {
		t.Errorf("shift: %s %+v", s.called, s.got)
	}
	if _, err := c.Freeze(ctx, control.FreezeRequest{Target: "pid:1", At: "2030-01-01T00:00:00Z"}); err != nil || s.called != "freeze" {
		t.Errorf("freeze: %s %v", s.called, err)
	}
	if _, err := c.Unfreeze(ctx, control.TargetRequest{Target: "pid:1"}); err != nil || s.called != "unfreeze" {
		t.Errorf("unfreeze: %s %v", s.called, err)
	}
	if _, err := c.Advance(ctx, control.AdvanceRequest{Target: "pid:1", By: "1h", Wake: true}); err != nil || s.got.(control.AdvanceRequest) != (control.AdvanceRequest{Target: "pid:1", By: "1h", Wake: true}) {
		t.Errorf("advance: %s %v", s.called, err)
	}
	if _, err := c.Reset(ctx, control.TargetRequest{Target: "pid:1"}); err != nil || s.called != "reset" {
		t.Errorf("reset: %s %v", s.called, err)
	}
	res, err := c.Status(ctx, control.TargetRequest{Target: "cgroup:/a b&c"})
	if err != nil || s.called != "status" || s.got.(control.TargetRequest).Target != "cgroup:/a b&c" {
		t.Errorf("status: %s %+v %v", s.called, s.got, err)
	}
	if !res.OK || res.Processes[0].OffsetSeconds != 60 {
		t.Errorf("status result = %+v", res)
	}
	rv, err := c.Resolve(ctx, control.TargetRequest{Target: "pid:1"})
	if err != nil || rv.Target != "pid:1" || rv.Processes != nil && len(rv.Processes) != 0 {
		t.Errorf("resolve = %+v, %v", rv, err)
	}
}

func TestRequestErrorsBecomeTypedErrors(t *testing.T) {
	tests := []struct {
		code   string
		status int
	}{
		{control.CodeInvalid, 400},
		{control.CodeNotFound, 404},
		{control.CodeUnsupported, 501},
	}
	for _, tt := range tests {
		s := &stub{err: &control.Error{Code: tt.code, Message: "nope"}}
		srv, c := serve(t, s, "")
		resp, err := http.Post(srv.URL+"/v1/reset", "application/json", strings.NewReader(`{"target":"pid:1"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tt.status {
			t.Errorf("%s: status = %d, want %d", tt.code, resp.StatusCode, tt.status)
		}
		_, err = c.Reset(context.Background(), control.TargetRequest{Target: "pid:1"})
		var ce *control.Error
		if !errors.As(err, &ce) || ce.Code != tt.code || ce.Message != "nope" {
			t.Errorf("%s: client error = %v", tt.code, err)
		}
	}
}

func TestResultStatus(t *testing.T) {
	failed := func(code string) control.ProcessState {
		return control.ProcessState{Error: &control.ProcessError{Code: code}}
	}
	okp := control.ProcessState{}
	tests := []struct {
		name string
		ps   []control.ProcessState
		want int
	}{
		{"all ok", []control.ProcessState{okp, okp}, 200},
		{"empty", nil, 200},
		{"partial", []control.ProcessState{okp, failed("failed")}, 207},
		{"all denied", []control.ProcessState{failed("permission_denied"), failed("permission_denied")}, 403},
		{"all failed, mixed", []control.ProcessState{failed("permission_denied"), failed("failed")}, 500},
	}
	for _, tt := range tests {
		if got := ResultStatus(&control.Result{Processes: tt.ps}); got != tt.want {
			t.Errorf("%s: status = %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestPartialFailureIsNotAnErrorForTheClient(t *testing.T) {
	r := okResult()
	r.OK = false
	r.Processes = append(r.Processes, control.ProcessState{PID: 2, Error: &control.ProcessError{Code: "permission_denied", Message: "denied"}})
	s := &stub{result: r}
	_, c := serve(t, s, "")
	res, err := c.Shift(context.Background(), control.ShiftRequest{Target: "cgroup:/a", Offset: "1d"})
	if err != nil {
		t.Fatalf("a partial result must reach the caller, got %v", err)
	}
	if res.OK || res.Failed() != 1 || res.Processes[1].Error.Code != "permission_denied" {
		t.Errorf("result = %+v", res)
	}
}

func TestAuth(t *testing.T) {
	s := &stub{result: okResult()}
	srv, _ := serve(t, s, "s3cret")

	do := func(auth string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/v1/status?target=pid:1", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := do(""); got != 401 {
		t.Errorf("no token: %d", got)
	}
	if got := do("Bearer wrong"); got != 401 {
		t.Errorf("wrong token: %d", got)
	}
	if got := do("Bearer s3cret"); got != 200 {
		t.Errorf("right token: %d", got)
	}
	// /healthz needs no token.
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Errorf("healthz: %v %v", resp, err)
	}
	resp.Body.Close()
	if s.called != "status" {
		t.Errorf("called = %q", s.called)
	}
}

func TestWithoutTokenOnlyLoopbackHostsAreAccepted(t *testing.T) {
	s := &stub{result: okResult()}
	h := (&Server{Controller: s}).Handler()
	for host, want := range map[string]int{
		"127.0.0.1:7420":  200,
		"localhost:7420":  200,
		"[::1]:7420":      200,
		"localhost":       200,
		"evil.example":    403,
		"evil.example:80": 403,
		"10.0.0.5:7420":   403,
	} {
		req := httptest.NewRequest("GET", "/v1/status?target=pid:1", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Host %q: %d, want %d", host, rec.Code, want)
		}
	}
}

func TestPostMustBeJSON(t *testing.T) {
	s := &stub{result: okResult()}
	srv, _ := serve(t, s, "")
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		resp, err := http.Post(srv.URL+"/v1/reset", ct, strings.NewReader(`{"target":"pid:1"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 415 {
			t.Errorf("Content-Type %q: %d, want 415", ct, resp.StatusCode)
		}
	}
	if s.called != "" {
		t.Errorf("a refused request reached the controller: %s", s.called)
	}
	resp, _ := http.Post(srv.URL+"/v1/reset", "application/json; charset=utf-8", strings.NewReader(`{"target":"pid:1"}`))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("json with charset: %d", resp.StatusCode)
	}
}

func TestBadBodies(t *testing.T) {
	s := &stub{result: okResult()}
	srv, _ := serve(t, s, "")
	for name, body := range map[string]string{
		"not json":      `target=pid:1`,
		"unknown field": `{"target":"pid:1","offest":"1d"}`,
		"wrong type":    `{"target":5}`,
		"trailing":      `{"target":"pid:1"} {"x":1}`,
		"empty":         ``,
	} {
		resp, err := http.Post(srv.URL+"/v1/shift", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var env struct {
			Error *control.Error `json:"error"`
		}
		if resp.StatusCode != 400 || json.Unmarshal(b, &env) != nil || env.Error == nil || env.Error.Code != control.CodeInvalid {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
	if s.called != "" {
		t.Errorf("a bad request reached the controller: %s", s.called)
	}
}

func TestUnknownEndpointIsJSON404(t *testing.T) {
	srv, _ := serve(t, &stub{}, "")
	resp, err := http.Get(srv.URL + "/v1/nope")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 404 || !strings.Contains(string(b), `"error"`) {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}
