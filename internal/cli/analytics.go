package cli

import (
	"context"
	"fmt"

	"gitlab.techtailors.net/slopkit/jetlag/internal/telemetry"
)

// analyticsWriteKey is SlopKit Analytics' public write key for CLI telemetry.
// It only lets a client send events; SLOPKIT_ANALYTICS_WRITE_KEY overrides it.
const analyticsWriteKey = "sk_6740c26539eaf391f80516df050c67942dfa337077a076b1"

// knownPaths are the commands telemetry records by name. Anything else
// records as "", so arguments never reach the collector.
var knownPaths = []string{
	"shift", "freeze", "unfreeze", "advance", "reset", "status", "resolve", "serve", "run",
}

func newTelemetry(env Env) *telemetry.CLI {
	t := telemetry.New("jetlag", Version, analyticsWriteKey, env.Getenv)
	t.Stdout, t.Stderr = env.Stdout, env.Stderr
	return t
}

// Main is Run, recorded as one anonymous cli.command.completed event unless
// telemetry is off (see internal/telemetry). It returns Run's exit code.
func Main(ctx context.Context, args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	run := func() int { return Run(ctx, args, env) }
	// "-v" is Jetlag's own version alias, which the shared skip list lacks.
	if len(args) > 0 && args[0] == "-v" {
		return run()
	}
	return newTelemetry(env).Run(args, telemetry.CommandPath(args, knownPaths), run)
}

// runAnalytics is `jetlag analytics [on|off]`.
func runAnalytics(args []string, env Env) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(env.Stderr, "usage: jetlag analytics [on|off]")
		return exitOK
	}
	if len(args) > 1 {
		fmt.Fprintln(env.Stderr, "usage: jetlag analytics [on|off]")
		return exitUsage
	}
	action := ""
	if len(args) == 1 {
		action = args[0]
	}
	return newTelemetry(env).Command(action)
}
