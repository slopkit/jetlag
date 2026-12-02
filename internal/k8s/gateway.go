package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/api"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// Gateway is a control.Controller for `k8s:` Targets that spans nodes. Each
// node's agent (jetlag serve in a DaemonSet) only sees its own pods, so the
// gateway sends every request to every agent and merges the answers. It keeps
// no state: the agents hold the shifts and reconcile them.
type Gateway struct {
	// Agents returns the base URLs of the agents, such as http://10.1.0.5:7420.
	Agents func(ctx context.Context) ([]string, error)
	// Token is the bearer token the agents expect.
	Token string
	// Timeout bounds each agent call. The default is 30 seconds.
	Timeout time.Duration
}

var _ control.Controller = (*Gateway)(nil)

func (g *Gateway) check(spec string) error {
	if !strings.HasPrefix(spec, "k8s:") {
		return &control.Error{Code: control.CodeInvalid, Message: "the gateway serves Kubernetes Targets only (k8s:<namespace>/<label-selector>); use the node agent for pid, tree and cgroup Targets"}
	}
	return nil
}

type reply[T any] struct {
	agent string
	out   *T
	err   error
}

// fanOut runs call against every agent in parallel.
func fanOut[T any](ctx context.Context, g *Gateway, call func(context.Context, *api.Client) (*T, error)) ([]reply[T], error) {
	addrs, err := g.Agents(ctx)
	if err != nil {
		return nil, fmt.Errorf("finding the Jetlag agents: %w", err)
	}
	if len(addrs) == 0 {
		return nil, &control.Error{Code: control.CodeNotFound, Message: "no running Jetlag agent found: is the DaemonSet deployed?"}
	}
	timeout := g.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	replies := make([]reply[T], len(addrs))
	var wg sync.WaitGroup
	for i, a := range addrs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			out, err := call(cctx, &api.Client{BaseURL: a, Token: g.Token})
			replies[i] = reply[T]{agent: a, out: out, err: err}
		}()
	}
	wg.Wait()
	return replies, nil
}

// failure returns the error to give the caller when no agent answered, or nil
// if at least one did.
func failure[T any](replies []reply[T]) error {
	var first error
	for _, r := range replies {
		if r.err == nil {
			return nil
		}
		var ce *control.Error
		if first == nil || errors.As(r.err, &ce) {
			first = r.err
		}
	}
	return first
}

func (g *Gateway) result(ctx context.Context, spec string, call func(context.Context, *api.Client) (*control.Result, error)) (*control.Result, error) {
	if err := g.check(spec); err != nil {
		return nil, err
	}
	replies, err := fanOut(ctx, g, call)
	if err != nil {
		return nil, err
	}
	if err := failure(replies); err != nil {
		return nil, err
	}
	var merged *control.Result
	for _, r := range replies {
		if r.err != nil {
			if merged == nil {
				merged = &control.Result{Target: spec, Processes: []control.ProcessState{}}
			}
			merged.OK = false
			merged.Warnings = append(merged.Warnings, fmt.Sprintf("agent %s: %v", r.agent, r.err))
			continue
		}
		if merged == nil {
			merged = &control.Result{Target: r.out.Target, Now: r.out.Now, Processes: []control.ProcessState{}, OK: true}
		}
		merged.OK = merged.OK && r.out.OK
		merged.Processes = append(merged.Processes, r.out.Processes...)
		merged.Skipped = append(merged.Skipped, r.out.Skipped...)
		merged.Warnings = append(merged.Warnings, r.out.Warnings...)
	}
	for _, r := range replies {
		if r.err != nil {
			merged.OK = false
		}
	}
	merged.Warnings = dedupe(merged.Warnings)
	if len(merged.Processes) == 0 {
		merged.Warnings = append(merged.Warnings, fmt.Sprintf("no process of %s was found on any of %d nodes", spec, len(replies)))
	}
	return merged, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Resolve implements control.Controller.
func (g *Gateway) Resolve(ctx context.Context, req control.TargetRequest) (*control.Resolution, error) {
	if err := g.check(req.Target); err != nil {
		return nil, err
	}
	replies, err := fanOut(ctx, g, func(c context.Context, a *api.Client) (*control.Resolution, error) { return a.Resolve(c, req) })
	if err != nil {
		return nil, err
	}
	if err := failure(replies); err != nil {
		return nil, err
	}
	out := &control.Resolution{Target: req.Target, Processes: nil}
	for _, r := range replies {
		if r.err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("agent %s: %v", r.agent, r.err))
			continue
		}
		out.Target = r.out.Target
		out.Processes = append(out.Processes, r.out.Processes...)
		out.Skipped = append(out.Skipped, r.out.Skipped...)
		out.Notes = append(out.Notes, r.out.Notes...)
	}
	out.Notes = dedupe(out.Notes)
	if out.Processes == nil {
		out.Processes = []target.Process{}
	}
	return out, nil
}

// Status implements control.Controller.
func (g *Gateway) Status(ctx context.Context, req control.TargetRequest) (*control.Result, error) {
	return g.result(ctx, req.Target, func(c context.Context, a *api.Client) (*control.Result, error) { return a.Status(c, req) })
}

// Shift implements control.Controller.
func (g *Gateway) Shift(ctx context.Context, req control.ShiftRequest) (*control.Result, error) {
	return g.result(ctx, req.Target, func(c context.Context, a *api.Client) (*control.Result, error) { return a.Shift(c, req) })
}

// Freeze implements control.Controller.
func (g *Gateway) Freeze(ctx context.Context, req control.FreezeRequest) (*control.Result, error) {
	return g.result(ctx, req.Target, func(c context.Context, a *api.Client) (*control.Result, error) { return a.Freeze(c, req) })
}

// Unfreeze implements control.Controller.
func (g *Gateway) Unfreeze(ctx context.Context, req control.TargetRequest) (*control.Result, error) {
	return g.result(ctx, req.Target, func(c context.Context, a *api.Client) (*control.Result, error) { return a.Unfreeze(c, req) })
}

// Advance implements control.Controller.
func (g *Gateway) Advance(ctx context.Context, req control.AdvanceRequest) (*control.Result, error) {
	return g.result(ctx, req.Target, func(c context.Context, a *api.Client) (*control.Result, error) { return a.Advance(c, req) })
}

// Reset implements control.Controller.
func (g *Gateway) Reset(ctx context.Context, req control.TargetRequest) (*control.Result, error) {
	return g.result(ctx, req.Target, func(c context.Context, a *api.Client) (*control.Result, error) { return a.Reset(c, req) })
}
