# SlopKit Jetlag

Shifts the clock that running processes see, without restarting them. It wraps [epochd](https://github.com/bkaznowski/epochd), which patches the vDSO of a running process, so static Go and Rust binaries and Postgres are covered.

Vocabulary: [CONTEXT.md](CONTEXT.md). Decisions: [docs/adr/](docs/adr/). HTTP API: [docs/api.md](docs/api.md). What we send upstream: [docs/upstream.md](docs/upstream.md). Developed inside the [stack-hunt](https://gitlab.techtailors.net/slopkit/stack-hunt) pot stack.

Linux x86-64 only (epochd's limit). Jetlag is for Controlled Environments: it can change the time of any process it can reach.

## Install and build

```sh
devenv shell
go build -o bin/jetlag ./cmd/jetlag
```

## Usage

A **Target** is `pid:<pid>` or `cgroup:<path>` (absolute under `/sys/fs/cgroup`, or relative to it). An **Offset** is like `30d`, `-2h`, `1d12h`, `90m`.

```sh
jetlag resolve --target cgroup:/app.slice      # dry run: which processes would be shifted
jetlag shift   --target pid:4242 --offset 30d  # 30 days ahead, still running
jetlag shift   --target pid:4242 --at 2030-01-01T00:00:00Z --freeze
jetlag freeze  --target pid:4242               # stop where it is now (or --at TIME)
jetlag advance --target pid:4242 1h            # move the clock (frozen or running) by 1h
jetlag unfreeze --target pid:4242              # run again from the frozen instant
jetlag status  --target pid:4242               # mode, Offset and Wall Clock of each process
jetlag reset   --target pid:4242               # real time again, Injection removed
```

```
$ jetlag status --target pid:458848
pid:458848: 1 process
  PID     COMM   MODE       OFFSET  WALL CLOCK
  458848  sleep  advancing  +30d    2026-12-31T10:02:19Z
```

Add `--json` for machine output. Exit codes: `0` ok, `1` failed (for some or all processes), `2` wrong usage.

There is no state to keep: each process holds its own shift, so any `jetlag` can `status`, `advance` or `reset` what another one shifted. A **Monotonic Shift** (`--monotonic`) is refused as unsupported: epochd does not move `CLOCK_MONOTONIC`.

### Start a program already shifted

```sh
jetlag run --offset 30d -- ./my-server --port 8080
jetlag run --offset 30d --listen 127.0.0.1:7420 -- ./my-server   # and serve the API for it
```

The program starts with its clock set before it runs any of its own code, and runs as Jetlag's child. This is the way that needs no privilege. `jetlag run` exits with the program's exit code.

With `--listen`, the API serves that program as the Target `child` (or with no Target at all), so callers do not need its pid:

```sh
curl -s -X POST http://127.0.0.1:7420/v1/shift -H 'Content-Type: application/json' -d '{"target":"child","offset":"30d"}'
jetlag status --server http://127.0.0.1:7420 --target child
```

Only the program itself is shifted, not processes it starts, so run the program directly (`jetlag run -- target/debug/api`, not `jetlag run -- cargo run`).

### Serve the API

```sh
jetlag serve --listen 127.0.0.1:7420
jetlag shift --server http://127.0.0.1:7420 --target cgroup:/app.slice --offset 30d   # or JETLAG_URL
curl -s -X POST http://127.0.0.1:7420/v1/advance -H 'Content-Type: application/json' \
  -d '{"target":"cgroup:/app.slice","by":"1h"}'
```

The server also shifts processes that start later inside a cgroup Target. Endpoints, errors and authentication: [docs/api.md](docs/api.md).

## Privileges

Injection uses `ptrace`. Jetlag can shift a process when:

| Situation | Needs |
|---|---|
| Jetlag started it (`jetlag run -- CMD`) | Nothing. Works with `ptrace_scope=1` (the usual default). |
| Any other process of the same user (a service started by systemd or process-compose) | `CAP_SYS_PTRACE` on the `jetlag` binary: `sudo setcap cap_sys_ptrace+ep /path/to/jetlag`, once, or run as root. The path cannot be in the Nix store. |
| Any process, any user | root, or the capability above, and the process must not be setuid or non-dumpable. |

`kernel.yama.ptrace_scope=0` also works but weakens every process on the machine, so we do not recommend it. With `ptrace_scope=3` nothing works. `resolve` never needs a privilege. When an operation is refused, Jetlag says `permission_denied` for that process and prints this hint. Details and measurements: [docs/spikes/epochd.md](docs/spikes/epochd.md).

## In the stack profile

`scripts/serve-for-stack.sh` builds Jetlag into `$DEVENV_STATE/jetlag` (rebuilding only when sources change, so a `setcap` survives) and serves the API. The profile adds:

```nix
processes.jetlag = {
  exec = "PATH=${pkgs.go}/bin:$PATH ${toString inputs.jetlag}/scripts/serve-for-stack.sh --listen 127.0.0.1:${toString config.processes.jetlag.ports.http.value}";
  ports.http.allocate = 7420;
  ready.http.get = {
    port = config.processes.jetlag.ports.http.value;
    path = "/healthz";
  };
};
env.JETLAG_URL = "http://127.0.0.1:${toString config.processes.jetlag.ports.http.value}";
```

Hunt then calls the API, and `jetlag shift --target pid:<pid> ...` works in the stack shell through `JETLAG_URL`. The stack's `hunt-demo` processes are not Jetlag's children, so run `sudo setcap cap_sys_ptrace+ep "$DEVENV_STATE/jetlag/jetlag"` once (the script prints it when needed).

## Tests

```sh
devenv shell -- go test ./...
```

`internal/integration` builds the binary, starts real Go and Rust processes and checks the time they print while it shifts, freezes, advances and resets them. The tests skip themselves where `ptrace` is not allowed, and the Rust one where `cargo` is missing (or with `-short`).
