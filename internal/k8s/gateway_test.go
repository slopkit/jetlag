package k8s

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/api"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// agent is a node agent that answers every request with its own processes.
type agent struct {
	control.Controller // unused methods panic: the tests call only what they use
	node               string
	pids               []int
	err                error
	seen               []string // targets it was asked about
	woken              int      // requests with wake
}

func (a *agent) result(spec string) (*control.Result, error) {
	a.seen = append(a.seen, spec)
	if a.err != nil {
		return nil, a.err
	}
	r := &control.Result{Target: spec, OK: true, Now: time.Unix(0, 0), Processes: []control.ProcessState{}}
	for _, p := range a.pids {
		r.Processes = append(r.Processes, control.ProcessState{PID: p, Node: a.node, Pod: "shop/api-" + a.node, Mode: "advancing"})
	}
	return r, nil
}

func (a *agent) Shift(_ context.Context, req control.ShiftRequest) (*control.Result, error) {
	if req.Wake {
		a.woken++
	}
	return a.result(req.Target)
}
func (a *agent) Advance(_ context.Context, req control.AdvanceRequest) (*control.Result, error) {
	if req.Wake {
		a.woken++
	}
	return a.result(req.Target)
}
func (a *agent) Status(_ context.Context, req control.TargetRequest) (*control.Result, error) {
	return a.result(req.Target)
}
func (a *agent) Resolve(_ context.Context, req control.TargetRequest) (*control.Resolution, error) {
	r, err := a.result(req.Target)
	if err != nil {
		return nil, err
	}
	res := &control.Resolution{Target: req.Target, Processes: []target.Process{}}
	for _, p := range r.Processes {
		res.Processes = append(res.Processes, target.Process{PID: p.PID, Node: p.Node, Pod: p.Pod})
	}
	return res, nil
}

func serve(t *testing.T, a *agent) string {
	srv := httptest.NewServer((&api.Server{Controller: a, Token: "tok"}).Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func gw(urls ...string) *Gateway {
	return &Gateway{Token: "tok", Agents: func(context.Context) ([]string, error) { return urls, nil }, Timeout: 5 * time.Second}
}

func TestGatewayMergesTheAgents(t *testing.T) {
	a1 := &agent{node: "n1", pids: []int{10, 11}}
	a2 := &agent{node: "n2", pids: []int{10}} // the same pid on another node
	a3 := &agent{node: "n3"}                  // no matching pod on this node
	g := gw(serve(t, a1), serve(t, a2), serve(t, a3))

	res, err := g.Shift(context.Background(), control.ShiftRequest{Target: "k8s:shop/app=api", Offset: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || len(res.Processes) != 3 {
		t.Fatalf("result = %+v", res)
	}
	nodes := map[string]int{}
	for _, p := range res.Processes {
		nodes[p.Node]++
	}
	if nodes["n1"] != 2 || nodes["n2"] != 1 {
		t.Errorf("processes by node = %v", nodes)
	}
	for _, a := range []*agent{a1, a2, a3} {
		if len(a.seen) != 1 || a.seen[0] != "k8s:shop/app=api" {
			t.Errorf("agent %s saw %v", a.node, a.seen)
		}
	}

	rs, err := g.Resolve(context.Background(), control.TargetRequest{Target: "k8s:shop/app=api"})
	if err != nil || len(rs.Processes) != 3 {
		t.Errorf("resolve = %+v, %v", rs, err)
	}
}

func TestGatewayPassesWakeOn(t *testing.T) {
	a := &agent{node: "n1", pids: []int{10}}
	g := gw(serve(t, a))
	if _, err := g.Shift(context.Background(), control.ShiftRequest{Target: "k8s:shop/app=api", Offset: "1h", Wake: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Advance(context.Background(), control.AdvanceRequest{Target: "k8s:shop/app=api", By: "1h", Wake: true}); err != nil {
		t.Fatal(err)
	}
	if a.woken != 2 {
		t.Errorf("the agent saw wake in %d of 2 requests", a.woken)
	}
}

func TestGatewayReportsAnAgentThatCannotBeReached(t *testing.T) {
	up := &agent{node: "n1", pids: []int{10}}
	g := gw(serve(t, up), "http://127.0.0.1:1") // nothing listens on port 1
	res, err := g.Status(context.Background(), control.TargetRequest{Target: "k8s:shop/app=api"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || len(res.Processes) != 1 || !strings.Contains(strings.Join(res.Warnings, "\n"), "127.0.0.1:1") {
		t.Errorf("result = %+v; want the reachable agent's process, OK false and a warning naming the dead agent", res)
	}
}

func TestGatewayEmptyAndFailingAgents(t *testing.T) {
	g := gw(serve(t, &agent{node: "n1"}))
	res, err := g.Status(context.Background(), control.TargetRequest{Target: "k8s:shop/app=api"})
	if err != nil || !res.OK || len(res.Processes) != 0 || !strings.Contains(strings.Join(res.Warnings, ""), "no process of k8s:shop/app=api") {
		t.Errorf("no matching pod anywhere: %+v, %v", res, err)
	}

	bad := &control.Error{Code: control.CodeInvalid, Message: "bad selector"}
	g = gw(serve(t, &agent{err: bad}), serve(t, &agent{err: bad}))
	_, err = g.Shift(context.Background(), control.ShiftRequest{Target: "k8s:shop/x", Offset: "1d"})
	var ce *control.Error
	if !errors.As(err, &ce) || ce.Code != control.CodeInvalid {
		t.Errorf("every agent refused: err = %v, want the agents' invalid_request", err)
	}

	if _, err = gw().Status(context.Background(), control.TargetRequest{Target: "k8s:shop/x"}); !errors.As(err, &ce) || ce.Code != control.CodeNotFound {
		t.Errorf("no agents: err = %v, want not_found", err)
	}
	if _, err = g.Status(context.Background(), control.TargetRequest{Target: "pid:1"}); !errors.As(err, &ce) || ce.Code != control.CodeInvalid {
		t.Errorf("a pid Target at the gateway: err = %v, want invalid_request", err)
	}
}
