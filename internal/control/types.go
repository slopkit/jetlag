// Package control implements Jetlag's operations (shift, freeze, advance,
// reset, status and dry-run resolve) over a Target. The CLI and the HTTP API
// are thin shells around the Controller interface defined here.
package control

import (
	"context"
	"fmt"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// Controller is the set of operations Jetlag offers. *Service runs them in
// this process; api.Client runs them against a Jetlag server.
//
// Every request carries its Target as text ("pid:123", "cgroup:/app.slice").
// A request-level failure (bad input, unknown Target, unsupported option) is
// returned as an *Error. A failure on individual processes is not an error:
// it is reported in the Result, so one stuck process does not hide the rest.
type Controller interface {
	// Resolve lists the processes a Target selects without touching them.
	Resolve(ctx context.Context, req TargetRequest) (*Resolution, error)
	// Status reads the Wall Clock of every process in the Target.
	Status(ctx context.Context, req TargetRequest) (*Result, error)
	// Shift sets the Offset (or an absolute time) of every process in the
	// Target, optionally frozen.
	Shift(ctx context.Context, req ShiftRequest) (*Result, error)
	// Freeze stops the Wall Clock of every process in the Target.
	Freeze(ctx context.Context, req FreezeRequest) (*Result, error)
	// Unfreeze lets frozen clocks run again from the instant they stopped at.
	Unfreeze(ctx context.Context, req TargetRequest) (*Result, error)
	// Advance moves every Wall Clock forward (or back, if negative) by an
	// amount, keeping each one's mode.
	Advance(ctx context.Context, req AdvanceRequest) (*Result, error)
	// Reset returns the Target to real time and undoes every Injection.
	Reset(ctx context.Context, req TargetRequest) (*Result, error)
}

// TargetRequest names a Target.
type TargetRequest struct {
	Target string `json:"target"`
}

// ShiftRequest sets an Offset, or with At an absolute Wall Clock time.
type ShiftRequest struct {
	Target string `json:"target"`
	// Offset is how far ahead of real time to put the Wall Clock, such as
	// "30d", "-2h" or "1d12h". Exactly one of Offset and At is required.
	Offset string `json:"offset,omitempty"`
	// At is an RFC 3339 time the Wall Clock should show now.
	At string `json:"at,omitempty"`
	// Freeze stops the clock at the shifted instant instead of letting it run.
	Freeze bool `json:"freeze,omitempty"`
	// Monotonic asks for a Monotonic Shift: CLOCK_MONOTONIC, CLOCK_BOOTTIME and
	// their variants move with the Wall Clock. Off by default; see
	// docs/monotonic.md for what it does to timers.
	Monotonic bool `json:"monotonic,omitempty"`
	// Wake also ends the waits in the kernel that a jump forward makes due, and
	// shortens longer ones by the jump. It implies Monotonic, and cannot be
	// combined with Freeze.
	Wake bool `json:"wake,omitempty"`
}

// FreezeRequest freezes a Target.
type FreezeRequest struct {
	Target string `json:"target"`
	// At is an RFC 3339 instant to stop at. Without it, the Target stops at
	// the Wall Clock its lowest-numbered process shows right now.
	At string `json:"at,omitempty"`
}

// AdvanceRequest advances a Target.
type AdvanceRequest struct {
	Target string `json:"target"`
	// By is the amount to advance, such as "1h" or "-30m".
	By string `json:"by"`
	// Wake ends the waits in the kernel the advance makes due, like
	// ShiftRequest.Wake. Every process must have a Monotonic Shift.
	Wake bool `json:"wake,omitempty"`
}

// ProcessState is one process after an operation (or in a status read).
type ProcessState struct {
	PID     int    `json:"pid"`
	Comm    string `json:"comm"`
	Cmdline string `json:"cmdline,omitempty"`
	// Pod is "<namespace>/<name>" for a process of a Kubernetes Target, and
	// Node is the node it runs on (pids repeat across nodes).
	Pod  string `json:"pod,omitempty"`
	Node string `json:"node,omitempty"`
	// Mode is "real", "advancing" or "frozen".
	Mode clock.Mode `json:"mode,omitempty"`
	// Time is the Wall Clock the process sees now.
	Time time.Time `json:"time,omitzero"`
	// Offset is Time minus real time, as "+30d". For a frozen clock it is
	// informational: it shrinks as real time passes.
	Offset        string `json:"offset,omitempty"`
	OffsetSeconds int64  `json:"offset_seconds"`
	// Monotonic reports a Monotonic Shift on the process.
	Monotonic bool `json:"monotonic,omitempty"`
	// Injected reports whether epochd's hooks are in the process.
	Injected   bool          `json:"injected"`
	Generation uint32        `json:"generation,omitempty"`
	Error      *ProcessError `json:"error,omitempty"`
}

// ProcessError says why an operation failed for one process.
type ProcessError struct {
	// Code is "permission_denied", "process_gone", "injection_lost" or "failed".
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Result is the outcome of an operation over a Target.
type Result struct {
	Target string `json:"target"`
	// OK is true when no process reported an error.
	OK bool `json:"ok"`
	// Now is the real time the operation ran at.
	Now       time.Time        `json:"now"`
	Processes []ProcessState   `json:"processes"`
	Skipped   []target.Skipped `json:"skipped,omitempty"`
	Warnings  []string         `json:"warnings,omitempty"`
}

// Failed counts the processes that reported an error.
func (r *Result) Failed() int {
	n := 0
	for _, p := range r.Processes {
		if p.Error != nil {
			n++
		}
	}
	return n
}

// Resolution is the outcome of a dry-run Resolve.
type Resolution struct {
	Target    string           `json:"target"`
	Processes []target.Process `json:"processes"`
	Skipped   []target.Skipped `json:"skipped,omitempty"`
	// Notes explain an empty or partial result (a pod that is not running).
	Notes []string `json:"notes,omitempty"`
}

// Error is a request-level failure.
type Error struct {
	// Code is "invalid_request", "not_found" or "unsupported".
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Error codes.
const (
	CodeInvalid     = "invalid_request"
	CodeNotFound    = "not_found"
	CodeUnsupported = "unsupported"
)

func invalid(format string, args ...any) *Error {
	return &Error{Code: CodeInvalid, Message: fmt.Sprintf(format, args...)}
}
