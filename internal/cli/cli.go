// Package cli implements the jetlag command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"gitlab.techtailors.net/slopkit/jetlag/internal/api"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// Version is set at build time (-ldflags "-X .../internal/cli.Version=...").
var Version = "dev"

// Env is everything the CLI takes from its surroundings, so tests can replace it.
type Env struct {
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	// NewController returns the Controller for a command. A nil NewController
	// uses an api.Client when a server URL is given and a local Service
	// otherwise.
	NewController func(server, token string) control.Controller
}

// DefaultEnv is the process environment.
func DefaultEnv() Env {
	return Env{Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv}
}

// Exit codes.
const (
	exitOK    = 0
	exitFail  = 1 // the operation failed, or failed for some processes
	exitUsage = 2
)

const usage = `jetlag shifts the clock that running processes see, without restarting them.

Usage:
  jetlag shift   --target T (--offset D | --at TIME) [--freeze | --wake]   set the Offset
  jetlag freeze  --target T [--at TIME]                           stop the clock
  jetlag unfreeze --target T                                      let a frozen clock run
  jetlag advance --target T [--wake] D                            move the clock by D
  jetlag reset   --target T                                       back to real time
  jetlag status  --target T                                       show each process's clock
  jetlag resolve --target T                                       dry run: list the processes
  jetlag serve   [--listen ADDR]                                  HTTP API
  jetlag run     [--offset D] [--listen ADDR] -- CMD [ARGS...]    start CMD on a shifted clock
  jetlag analytics [on|off]                                       show or change anonymous telemetry
  jetlag version

A Target T is pid:<pid>, tree:<pid> (a process and its descendants) or cgroup:<path>. An Offset D is like 30d, -2h, 1d12h.
--wake also ends the sleeps and timeouts the change makes due.
Operations run in this process, or against a server with --server URL
(or JETLAG_URL). Run "jetlag <command> -h" for flags.

Jetlag can only change processes it descends from unless it runs as root or has
CAP_SYS_PTRACE. See docs/spikes/epochd.md.
`

// Run executes the jetlag command line and returns the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	if len(args) == 0 {
		fmt.Fprint(env.Stderr, usage)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "shift":
		err = runShift(ctx, rest, env)
	case "freeze":
		err = runFreeze(ctx, rest, env)
	case "unfreeze":
		err = runTargetOp(ctx, "unfreeze", rest, env, control.Controller.Unfreeze)
	case "advance":
		err = runAdvance(ctx, rest, env)
	case "reset":
		err = runTargetOp(ctx, "reset", rest, env, control.Controller.Reset)
	case "status":
		err = runTargetOp(ctx, "status", rest, env, control.Controller.Status)
	case "resolve":
		err = runResolve(ctx, rest, env)
	case "serve":
		err = runServe(ctx, rest, env)
	case "run":
		var code int
		code, err = runRun(ctx, rest, env)
		if err == nil {
			return code
		}
	case "analytics":
		return runAnalytics(rest, env)
	case "version", "--version", "-v":
		fmt.Fprintln(env.Stdout, "jetlag", Version)
		return exitOK
	case "help", "--help", "-h":
		fmt.Fprint(env.Stdout, usage)
		return exitOK
	default:
		fmt.Fprintf(env.Stderr, "jetlag: unknown command %q\n\n%s", cmd, usage)
		return exitUsage
	}
	return report(err, env)
}

// usageError marks a mistake in how the command was invoked.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

// failedError means the operation ran but not everything succeeded; its
// details were already printed.
var errFailed = errors.New("failed")

func report(err error, env Env) int {
	var ue usageError
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.Is(err, errFailed):
		return exitFail
	case errors.As(err, &ue):
		fmt.Fprintf(env.Stderr, "jetlag: %s\n", ue.msg)
		return exitUsage
	default:
		fmt.Fprintf(env.Stderr, "jetlag: %v\n", err)
		return exitFail
	}
}

// newFlags returns a FlagSet whose usage goes to stderr.
func newFlags(name string, env Env) *flag.FlagSet {
	fs := flag.NewFlagSet("jetlag "+name, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	return fs
}

// parseInterspersed parses flags and positional arguments in any order, so
// "jetlag advance 1h --target pid:1" and "jetlag advance --target pid:1 1h"
// both work. Everything after "--" is positional.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError{err.Error()}
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// clientFlags are the flags every client-side command shares.
type clientFlags struct {
	target    string
	server    string
	tokenFile string
	json      bool
}

func (c *clientFlags) bind(fs *flag.FlagSet, env Env, needTarget bool) {
	if needTarget {
		fs.StringVar(&c.target, "target", "", "Target: pid:<pid>, tree:<pid> or cgroup:<path> (required)")
	}
	fs.StringVar(&c.server, "server", env.Getenv("JETLAG_URL"), "Jetlag server URL; without it the operation runs in this process (env JETLAG_URL)")
	fs.StringVar(&c.tokenFile, "token-file", env.Getenv("JETLAG_TOKEN_FILE"), "file holding the server's bearer token (env JETLAG_TOKEN_FILE, or JETLAG_TOKEN)")
	fs.BoolVar(&c.json, "json", false, "print the JSON response")
}

func (c *clientFlags) controller(env Env) (control.Controller, error) {
	token, err := readToken(c.tokenFile, env)
	if err != nil {
		return nil, err
	}
	if env.NewController != nil {
		return env.NewController(c.server, token), nil
	}
	if c.server != "" {
		return &api.Client{BaseURL: c.server, Token: token}, nil
	}
	return control.NewService(), nil
}

// readToken reads the bearer token from a file, or from JETLAG_TOKEN. There is
// deliberately no --token flag: arguments are visible to every user in ps.
func readToken(file string, env Env) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("token file: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(env.Getenv("JETLAG_TOKEN")), nil
}
