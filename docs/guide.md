# Jetlag guide

Shifts the clock that running processes see, without restarting them. It wraps [epochd](https://github.com/bkaznowski/epochd), which patches the vDSO of a running process, so static Go and Rust binaries and Postgres are covered.

Vocabulary: [CONTEXT.md](../CONTEXT.md). Decisions: [docs/adr/](adr/). HTTP API: [docs/api.md](api.md). What we send upstream: [docs/upstream.md](upstream.md), with PR drafts in [docs/upstream/](upstream/). Developed inside the [stack-hunt](https://gitlab.techtailors.net/slopkit/stack-hunt) pot stack.

Linux x86-64 only (epochd's limit). Jetlag is for Controlled Environments: it can change the time of any process it can reach.

## Install and build

```sh
devenv shell
go build -o bin/jetlag ./cmd/jetlag
```

Or with Nix: `nix build .#jetlag` (Linux x86-64). [`nix/package.nix`](../nix/package.nix) is `callPackage`-able, so the Rig layer below and other repos build Jetlag from a checkout without evaluating the flake. A tag `X.Y.Z` releases a self-extracting binary through the `slopkit/cram` release component ([`cram.toml`](../cram.toml), [`.gitlab-ci.yml`](../.gitlab-ci.yml)); see [Releasing](#releasing). `nix/package.nix` carries the version `jetlag version` prints.

Jetlag builds against [`slopkit/epochd`](https://gitlab.techtailors.net/slopkit/epochd), our fork of epochd `v0.8.1` with four changes (Monotonic Shift, Reset that uninstalls, following children, waits; see its `SLOPKIT.md`), pinned by tag and commit in [`nix/epochd.json`](../nix/epochd.json). `scripts/epochd.sh` checks the pin out into `third_party/epochd`, which `go.mod` replaces epochd with; the dev shell runs it on entry (the first run needs network and git credentials for the internal GitLab). To change epochd, commit in that checkout, push to the fork's `slopkit` branch, tag it and move the pin. `scripts/rebuild-trampoline.sh` rebuilds the trampoline blob after a change to its C source. See the [ADR](adr/2026-12-03-fork-epochd-adr.md).

### The Rig layer

[`rig/`](../rig/flake.nix) is a [Rig](https://rig.slopkit.dev/) workspace with the layer `jetlag`, which puts the CLI in a session. It builds from the revision it is read from, so it pins nothing. Another workspace takes it as a flake input:

```nix
inputs.jetlag.url = "git+https://gitlab.techtailors.net/slopkit/jetlag?ref=main&dir=rig/layers/jetlag";
```

The CI job `rig:check` builds it with Rig's nixpkgs.

## Usage

A **Target** is `pid:<pid>`, `tree:<pid>` (the process and everything descended from it), `k8s:<namespace>/<label-selector>` ([Kubernetes](kubernetes.md), [Push add-on](push.md)) or `cgroup:<path>` (absolute under `/sys/fs/cgroup`, or relative to it). An **Offset** is like `30d`, `-2h`, `1d12h`, `90m`.

```sh
jetlag resolve --target cgroup:/app.slice      # dry run: which processes would be shifted
jetlag shift   --target pid:4242 --offset 30d  # 30 days ahead, still running
jetlag shift   --target pid:4242 --at 2030-01-01T00:00:00Z --freeze
jetlag shift   --target tree:4242 --offset 30d --monotonic   # monotonic clocks too, see docs/monotonic.md
jetlag shift   --target tree:4242 --offset 11m --wake        # and end the sleeps and timeouts that are due by then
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

There is no state to keep: each process holds its own shift, so any `jetlag` can `status`, `advance` or `reset` what another one shifted. A **Monotonic Shift** (`--monotonic`) also moves `CLOCK_MONOTONIC` and `CLOCK_BOOTTIME`. It is opt-in and has sharp edges: read [docs/monotonic.md](monotonic.md).

### Skip a sleep or a timeout

A process that is in `sleep 600`, or waits for a response with a 10-minute timeout, does not notice a shift by itself. `--wake` ends the waits the jump makes due, and shortens longer ones by the jump:

```sh
jetlag run --listen 127.0.0.1:7420 -- ./my-server
jetlag shift --server http://127.0.0.1:7420 --target child --offset 11m --wake
jetlag advance --server http://127.0.0.1:7420 --target child --wake 1h   # again, an hour further
```

`--wake` on `shift` implies `--monotonic`. Start the program with `jetlag run` if you can: only then do the waits it starts after the shift last as long as they should ([details](monotonic.md#waits)).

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

`jetlag run` follows the processes the program starts: a fork copies the shift, and a program that execs (a shell script, `cargo run`, `make`) is shifted again from its first instruction. So `jetlag run --offset 30d -- cargo run` shifts the program cargo starts. `--no-follow` shifts only the command itself. With an API, `child` means the command and everything it started (`tree:<pid>`); `reset` on it ends the following and takes the Injection out of every process, and a later shift covers the processes that exist then. After a Monotonic Shift this is different: Jetlag stays attached to the program until it exits, `reset` leaves the Injection in at an Offset of zero, and the program does not outlive Jetlag ([why](monotonic.md#a-wait-that-starts-later)).

### Serve the API

```sh
jetlag serve --listen 127.0.0.1:7420
jetlag shift --server http://127.0.0.1:7420 --target cgroup:/app.slice --offset 30d   # or JETLAG_URL
curl -s -X POST http://127.0.0.1:7420/v1/advance -H 'Content-Type: application/json' \
  -d '{"target":"cgroup:/app.slice","by":"1h"}'
```

The server also shifts processes that start later inside a cgroup Target. Endpoints, errors and authentication: [docs/api.md](api.md).

## Privileges

Injection uses `ptrace`. Jetlag can shift a process when:

| Situation | Needs |
|---|---|
| Jetlag started it (`jetlag run -- CMD`) | Nothing. Works with `ptrace_scope=1` (the usual default). |
| Any other process of the same user (a service started by systemd or process-compose) | `CAP_SYS_PTRACE` on the `jetlag` binary: `sudo setcap cap_sys_ptrace+ep /path/to/jetlag`, once, or run as root. The path cannot be in the Nix store. |
| Any process, any user | root, or `cap_sys_ptrace,cap_dac_override+ep` (the second opens `/proc/<pid>/mem` of another user's process), and the process must not be setuid or non-dumpable. |

`kernel.yama.ptrace_scope=0` also works but weakens every process on the machine, so we do not recommend it. With `ptrace_scope=3` nothing works. `resolve` never needs a privilege. When an operation is refused, Jetlag says `permission_denied` for that process and prints this hint. Details and measurements: [docs/spikes/epochd.md](spikes/epochd.md).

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

## Releasing

A release is one manual pipeline run; nothing is edited by hand.

1. Run a pipeline on `main` with `CRAM_BUMP_PART` set to `patch`, `minor` or `major`: Build → Pipelines → Run pipeline (branch `main`, variable `CRAM_BUMP_PART`), or `glab ci run -b main --variables CRAM_BUMP_PART:minor`.
2. Play the manual `cram:bump` job in that pipeline.

`cram:bump` (from the [`slopkit/cram` release component](https://gitlab.techtailors.net/slopkit/cram)) runs `cram bump jetlag <part>`, which rewrites `version` in `cram.toml` and in every `version_files` entry together:

- `nix/package.nix`

It commits the result as `jetlag X.Y.Z`, tags that commit `X.Y.Z` and pushes both to `main` with the `CRAM_PUSH_TOKEN` CI variable (a protected, masked project access token named `cram-bump`, role Maintainer, scope `write_repository`, expires 2027-12-01; create a new one before then). If any listed file does not carry the current version, the bump writes nothing and the job lists the offenders.

The tag pipeline then releases `X.Y.Z`: `cram:release` first runs `cram version check jetlag --expect "$CI_COMMIT_TAG"` and fails before building if `cram.toml` or a `version_files` entry disagrees with the tag, then builds and publishes the `jetlag` binary and `catalog:release` creates the GitLab Release.

To add a file that carries the release version, list it in `version_files` in [`cram.toml`](../cram.toml). To check locally: `cram bump jetlag patch` then `git diff`, and `cram version check jetlag`.

## Tests

```sh
devenv shell -- go test ./...
```

`internal/integration` builds the binary, starts real Go and Rust processes and checks the time they print while it shifts, freezes, advances and resets them. It also times the waits of Go, Rust, Python, Node and bash programs. The tests skip themselves where `ptrace` is not allowed, and the programs whose toolchain is missing.

The tests never send telemetry: `internal/cli` points it at a local test server, the integration tests set `DO_NOT_TRACK=1` for the binaries they start, and CI sets it for every job.
