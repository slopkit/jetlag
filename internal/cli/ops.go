package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

func (c *clientFlags) requireTarget() error {
	if c.target == "" {
		return usagef("--target is required (pid:<pid>, tree:<pid> or cgroup:<path>)")
	}
	return nil
}

func runShift(ctx context.Context, args []string, env Env) error {
	var cf clientFlags
	fs := newFlags("shift", env)
	cf.bind(fs, env, true)
	offset := fs.String("offset", "", "how far ahead of real time, such as 30d, -2h or 1d12h")
	at := fs.String("at", "", "the time the clock should show now, RFC 3339 (instead of --offset)")
	freeze := fs.Bool("freeze", false, "stop the clock at the shifted instant")
	mono := fs.Bool("monotonic", false, "also shift the monotonic clocks (a Monotonic Shift; see docs/monotonic.md)")
	wake := fs.Bool("wake", false, "also end the waits (sleeps, timeouts) the shift makes due, and shorten longer ones by it; implies --monotonic")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if err := cf.requireTarget(); err != nil {
		return err
	}
	ctl, err := cf.controller(env)
	if err != nil {
		return err
	}
	res, err := ctl.Shift(ctx, control.ShiftRequest{Target: cf.target, Offset: *offset, At: *at, Freeze: *freeze, Monotonic: *mono, Wake: *wake})
	return printResult(env, cf.json, res, err)
}

func runFreeze(ctx context.Context, args []string, env Env) error {
	var cf clientFlags
	fs := newFlags("freeze", env)
	cf.bind(fs, env, true)
	at := fs.String("at", "", "instant to stop at, RFC 3339 (default: what the Target's lowest pid shows now)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if err := cf.requireTarget(); err != nil {
		return err
	}
	ctl, err := cf.controller(env)
	if err != nil {
		return err
	}
	res, err := ctl.Freeze(ctx, control.FreezeRequest{Target: cf.target, At: *at})
	return printResult(env, cf.json, res, err)
}

func runAdvance(ctx context.Context, args []string, env Env) error {
	var cf clientFlags
	fs := newFlags("advance", env)
	cf.bind(fs, env, true)
	wake := fs.Bool("wake", false, "also end the waits (sleeps, timeouts) the advance makes due, and shorten longer ones by it; needs a Monotonic Shift")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("advance takes one amount, such as: jetlag advance --target pid:1 1h")
	}
	if err := cf.requireTarget(); err != nil {
		return err
	}
	ctl, err := cf.controller(env)
	if err != nil {
		return err
	}
	res, err := ctl.Advance(ctx, control.AdvanceRequest{Target: cf.target, By: pos[0], Wake: *wake})
	return printResult(env, cf.json, res, err)
}

// runTargetOp runs an operation that takes only a Target.
func runTargetOp(ctx context.Context, name string, args []string, env Env,
	op func(control.Controller, context.Context, control.TargetRequest) (*control.Result, error)) error {
	var cf clientFlags
	fs := newFlags(name, env)
	cf.bind(fs, env, true)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if err := cf.requireTarget(); err != nil {
		return err
	}
	ctl, err := cf.controller(env)
	if err != nil {
		return err
	}
	res, err := op(ctl, ctx, control.TargetRequest{Target: cf.target})
	return printResult(env, cf.json, res, err)
}

func runResolve(ctx context.Context, args []string, env Env) error {
	var cf clientFlags
	fs := newFlags("resolve", env)
	cf.bind(fs, env, true)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if err := cf.requireTarget(); err != nil {
		return err
	}
	ctl, err := cf.controller(env)
	if err != nil {
		return err
	}
	res, err := ctl.Resolve(ctx, control.TargetRequest{Target: cf.target})
	if err != nil {
		return err
	}
	if cf.json {
		return writeJSON(env.Stdout, res)
	}
	fmt.Fprintf(env.Stdout, "%s: %s\n", res.Target, plural(len(res.Processes), "process", "processes"))
	if len(res.Processes) > 0 {
		tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  PID\tCOMM\tCOMMAND")
		for _, p := range res.Processes {
			fmt.Fprintf(tw, "  %d\t%s\t%s\n", p.PID, p.Comm, p.Cmdline)
		}
		tw.Flush()
	}
	for _, s := range res.Skipped {
		fmt.Fprintf(env.Stdout, "  skipped %d %s: %s\n", s.PID, s.Comm, s.Reason)
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// printResult prints an operation Result and turns it into an error value the
// exit code follows.
func printResult(env Env, asJSON bool, res *control.Result, err error) error {
	if err != nil {
		return err
	}
	if asJSON {
		if err := writeJSON(env.Stdout, res); err != nil {
			return err
		}
	} else {
		formatResult(env.Stdout, res)
	}
	for _, m := range res.Warnings {
		fmt.Fprintf(env.Stderr, "jetlag: warning: %s\n", m)
	}
	if !res.OK {
		if !asJSON {
			fmt.Fprintf(env.Stderr, "jetlag: %d of %d processes failed\n", res.Failed(), len(res.Processes))
			if hasCode(res, "permission_denied") {
				fmt.Fprintln(env.Stderr, "hint: Jetlag can only change processes it started (descendants) unless it runs as root or has CAP_SYS_PTRACE (setcap cap_sys_ptrace+ep; add cap_dac_override for processes of other users). Start the target with `jetlag run -- CMD`, or see docs/spikes/epochd.md.")
			}
		}
		return errFailed
	}
	return nil
}

func hasCode(res *control.Result, code string) bool {
	for _, p := range res.Processes {
		if p.Error != nil && p.Error.Code == code {
			return true
		}
	}
	return false
}

func formatResult(w io.Writer, res *control.Result) {
	fmt.Fprintf(w, "%s: %s\n", res.Target, plural(len(res.Processes), "process", "processes"))
	if len(res.Processes) > 0 {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  PID\tCOMM\tMODE\tOFFSET\tWALL CLOCK")
		for _, p := range res.Processes {
			if p.Error != nil {
				fmt.Fprintf(tw, "  %d\t%s\tERROR\t\t%s: %s\n", p.PID, p.Comm, p.Error.Code, firstLine(p.Error.Message))
				continue
			}
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\t%s\n", p.PID, p.Comm, modeCell(p), offsetCell(p), p.Time.Format(time.RFC3339))
		}
		tw.Flush()
	}
	for _, s := range res.Skipped {
		fmt.Fprintf(w, "  skipped %d %s: %s\n", s.PID, s.Comm, s.Reason)
	}
}

func modeCell(p control.ProcessState) string {
	if p.Monotonic {
		return string(p.Mode) + "+mono"
	}
	return string(p.Mode)
}

func offsetCell(p control.ProcessState) string {
	if p.Mode == clock.Real {
		return "0s"
	}
	return p.Offset
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
