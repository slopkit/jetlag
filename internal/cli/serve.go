package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/api"
	"gitlab.techtailors.net/slopkit/jetlag/internal/clock"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// serverFlags are the flags shared by serve and run.
type serverFlags struct {
	listen    string
	tokenFile string
	insecure  bool
	interval  time.Duration
}

func (s *serverFlags) bind(fs *flag.FlagSet, env Env, defaultListen string) {
	fs.StringVar(&s.listen, "listen", defaultListen, "address for the HTTP API, such as 127.0.0.1:7420 (port 0 picks a free port)")
	fs.StringVar(&s.tokenFile, "token-file", env.Getenv("JETLAG_TOKEN_FILE"), "file holding the bearer token clients must present (env JETLAG_TOKEN_FILE, or JETLAG_TOKEN)")
	fs.BoolVar(&s.insecure, "allow-unauthenticated", false, "allow a non-loopback --listen address without a token")
	fs.DurationVar(&s.interval, "reconcile-interval", 500*time.Millisecond, "how often to look for processes that joined a cgroup Target")
}

// listener opens the API listener, refusing configurations
// that would expose the clock of every process to the network without a token.
func (s *serverFlags) listener(env Env) (net.Listener, string, error) {
	token, err := readToken(s.tokenFile, env)
	if err != nil {
		return nil, "", err
	}
	host, _, err := net.SplitHostPort(s.listen)
	if err != nil {
		return nil, "", usagef("--listen %q: %v", s.listen, err)
	}
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !loopback && token == "" && !s.insecure {
		return nil, "", usagef("--listen %s is not a loopback address: set --token-file (or JETLAG_TOKEN), or pass --allow-unauthenticated", s.listen)
	}
	ln, err := net.Listen("tcp", s.listen)
	if err != nil {
		return nil, "", err
	}
	return ln, token, nil
}

// serveAPI serves svc on ln until ctx ends.
// ctl answers the requests; svc, when set, is the Service whose reconciler
// runs alongside (the gateway has none).
func serveAPI(ctx context.Context, ln net.Listener, token string, ctl control.Controller, svc *control.Service, interval time.Duration, env Env) error {
	srv := &http.Server{
		Handler:           (&api.Server{Controller: ctl, Token: token, Version: Version}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if svc != nil {
		go svc.RunReconciler(ctx, interval)
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	fmt.Fprintf(env.Stderr, "jetlag: listening on http://%s\n", ln.Addr())
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

func newLocalService(env Env) *control.Service {
	svc := control.NewService()
	svc.Continuous = true
	svc.Logger = slog.New(slog.NewTextHandler(env.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return svc
}

func runServe(ctx context.Context, args []string, env Env) error {
	var sf serverFlags
	var kf kubeFlags
	fs := newFlags("serve", env)
	sf.bind(fs, env, "127.0.0.1:7420")
	kf.bind(fs, env)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if sf.interval <= 0 {
		return usagef("--reconcile-interval must be positive")
	}
	ln, token, err := sf.listener(env)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if kf.gateway {
		gw, err := kf.newGateway(env, token)
		if err != nil {
			return err
		}
		return serveAPI(ctx, ln, token, gw, nil, sf.interval, env)
	}
	svc := newLocalService(env)
	if err := kf.attach(svc, env); err != nil {
		return err
	}
	return serveAPI(ctx, ln, token, svc, svc, sf.interval, env)
}

// forwardedSignals are relayed to the command run starts. SIGINT is not: a
// terminal sends it to the whole foreground process group, so the command
// already gets it, and a second one would look like a force-quit.
var forwardedSignals = []os.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2}

// runRun starts a command as Jetlag's child, optionally on a shifted clock and
// with the API attached. A child needs no extra privilege to be shifted, so this
// is the rootless way to use Jetlag.
func runRun(ctx context.Context, args []string, env Env) (int, error) {
	var sf serverFlags
	var offset, at string
	var freeze, monotonic, noFollow bool
	var kf kubeFlags
	fs := newFlags("run", env)
	sf.bind(fs, env, "")
	kf.bind(fs, env)
	fs.StringVar(&offset, "offset", "", "start the command this far ahead of real time, such as 30d")
	fs.StringVar(&at, "at", "", "start the command with this time on its clock, RFC 3339 (instead of --offset)")
	fs.BoolVar(&freeze, "freeze", false, "start the clock frozen")
	fs.BoolVar(&monotonic, "monotonic", false, "also shift the monotonic clocks (a Monotonic Shift; see docs/monotonic.md)")
	fs.BoolVar(&noFollow, "no-follow", false, "shift only the command itself, not the processes it starts")
	// Flags end at the first argument that is not one, so the command's own
	// flags (jetlag run -- sh -c ...) are left alone.
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, err
		}
		return 0, usageError{err.Error()}
	}
	pos := fs.Args()
	if len(pos) == 0 {
		return 0, usagef("run needs a command: jetlag run [flags] -- CMD [ARGS...]")
	}
	if offset != "" && at != "" {
		return 0, usagef("use either --offset or --at, not both")
	}
	if freeze && offset == "" && at == "" {
		return 0, usagef("--freeze needs --offset or --at")
	}
	if monotonic && offset == "" && at == "" && sf.listen == "" {
		return 0, usagef("--monotonic needs --offset or --at")
	}
	now := time.Now()
	var want *clock.Desired
	switch {
	case offset != "":
		d, err := clock.ParseOffset(offset)
		if err != nil {
			return 0, usagef("%v", err)
		}
		want = &clock.Desired{Offset: d, Monotonic: monotonic}
		if freeze {
			want = &clock.Desired{Frozen: true, At: now.Add(d), Monotonic: monotonic}
		}
	case at != "":
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return 0, usagef("--at: want an RFC 3339 time such as 2030-01-01T00:00:00Z")
		}
		want = &clock.Desired{Offset: t.Sub(now), Monotonic: monotonic}
		if freeze {
			want = &clock.Desired{Frozen: true, At: t, Monotonic: monotonic}
		}
	}

	var (
		ln    net.Listener
		token string
		err   error
	)
	if sf.listen != "" {
		if ln, token, err = sf.listener(env); err != nil {
			return 0, err
		}
		defer ln.Close()
	}

	cmd := exec.Command(pos[0], pos[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, env.Stdout, env.Stderr
	sigs := make(chan os.Signal, 16)
	signal.Notify(sigs, append([]os.Signal{os.Interrupt}, forwardedSignals...)...)
	defer signal.Stop(sigs)
	// A command with nothing to shift and no API needs no tracing. With an API
	// the shift comes later, so the command is injected (at real time) now, to
	// follow what it starts.
	follow := !noFollow && (want != nil || ln != nil)
	if follow && want == nil {
		want = &clock.Desired{}
	}
	if noFollow && monotonic && want != nil {
		fmt.Fprintln(env.Stderr, "jetlag: warning: with --no-follow Jetlag does not stay attached, so a wait with an absolute deadline (Python's time.sleep, Rust's recv_timeout) lasts longer by the Offset; leave --no-follow out to keep waits to their length")
	}
	var tree clock.Tree
	if want != nil {
		tree, err = clock.Epochd{}.Start(cmd, *want, follow)
	} else {
		err = cmd.Start()
	}
	if err != nil {
		return 0, fmt.Errorf("starting %s: %w", pos[0], err)
	}
	fmt.Fprintf(env.Stderr, "jetlag: started %s as pid %d\n", pos[0], cmd.Process.Pid)

	serveCtx, stopServe := context.WithCancel(ctx)
	defer stopServe()
	served := make(chan error, 1)
	if ln != nil {
		svc := newLocalService(env)
		if err := kf.attach(svc, env); err != nil {
			_ = cmd.Process.Kill()
			return 0, err
		}
		svc.Child = cmd.Process.Pid
		go func() { served <- serveAPI(serveCtx, ln, token, svc, svc, sf.interval, env) }()
	}

	// Reap the child only once it is dead, never while the API may be using
	// ptrace on it: see waitForExit. A followed command is reaped by its
	// tracer, which reports the exit code; if following stopped first (a Reset
	// of the tree), the command is waited for as usual.
	done := make(chan int, 1)
	go func() {
		if tree != nil {
			<-tree.Done()
			if code, ok := tree.Exit(); ok {
				_ = cmd.Wait() // only releases the pipes; the tracer reaped the process
				done <- code
				return
			}
		}
		waitForExit(cmd.Process.Pid)
		done <- exitCode(cmd.Wait())
	}()
	for {
		select {
		case sig := <-sigs:
			if sig != os.Interrupt {
				_ = cmd.Process.Signal(sig)
			}
		case err := <-served:
			// The API stopped on its own: do not leave the command running
			// with nobody able to reset its clock.
			_ = cmd.Process.Kill()
			<-done
			return 0, fmt.Errorf("API server stopped: %w", err)
		case code := <-done:
			if tree != nil {
				waitForBound(tree, sigs, env)
				_ = tree.Stop()
			}
			stopServe()
			if ln != nil {
				<-served
			}
			return code, nil
		}
	}
}

// waitForBound waits for the processes the command left running that have had a
// Monotonic Shift: they cannot run on without Jetlag. Signals go to them, and
// SIGINT ends the wait, and with it them.
func waitForBound(tree clock.Tree, sigs <-chan os.Signal, env Env) {
	tk := time.NewTicker(50 * time.Millisecond)
	defer tk.Stop()
	for told := false; ; {
		pids := tree.Bound()
		if len(pids) == 0 {
			return
		}
		select {
		case sig := <-sigs:
			if sig == os.Interrupt {
				return
			}
			for _, pid := range pids {
				_ = syscall.Kill(pid, sig.(syscall.Signal))
			}
		case <-tk.C:
			if !told {
				told = true
				fmt.Fprintf(env.Stderr, "jetlag: the command has exited; waiting for the %s it left running, which cannot do without Jetlag after a Monotonic Shift (Ctrl-C ends them)\n", plural(len(pids), "process", "processes"))
			}
		}
	}
}

// exitCode maps cmd.Wait's error to a shell-style exit code.
func exitCode(err error) int {
	if err == nil {
		return exitOK
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return exitFail
}
