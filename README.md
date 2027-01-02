# Jetlag

[![AI:X, written by AI](https://img.shields.io/badge/AI-EXECUTE-grey?style=flat&logoSize=auto&labelColor=13171f)](https://wito.dev/blog/my-ai-philosophy)

Jetlag shifts the clock that running Linux processes see, without restarting them.

[![Jetlag: time travel for deployments](https://jetlag.slopkit.dev/og-image.png)](https://jetlag.slopkit.dev/)

![jetlag run starts date 30 days ahead, then a shell frozen at 2030-01-01](assets/demo.gif)

Jetlag wraps [epochd](https://github.com/bkaznowski/epochd), which patches the vDSO of a running process, so static Go and Rust binaries and Postgres are covered. It can change the time of any process it can reach: use it in test and staging environments.

## Install and build

Requires Linux on x86-64 and `curl`. The release binary is self-extracting and needs no Nix.

```console
$ curl -fsSL https://jetlag.slopkit.dev/install.sh | sh
$ jetlag --version
jetlag 0.2.0
```

The script installs to `~/.local/bin`. `jetlag update` moves to the newest stable release.

To build from a checkout, run `nix build .#jetlag`, or `go build -o bin/jetlag ./cmd/jetlag` inside `devenv shell`.

## Use

Start a program with its clock 30 days ahead:

```console
$ date -u
Fri Dec 11 07:42:37 AM UTC 2026
$ jetlag run --offset 30d -- date -u
jetlag: started date as pid 617917
Sun Jan 10 07:42:37 AM UTC 2027
```

`jetlag run` needs no privilege. To shift a process that is already running, pass a Target:

```console
$ jetlag shift  --target pid:4242 --offset 30d
$ jetlag status --target pid:4242
$ jetlag reset  --target pid:4242
```

Shifting a process that Jetlag did not start needs `CAP_SYS_PTRACE` on the `jetlag` binary, or root.

## Documentation

- [Get started](https://jetlag.slopkit.dev/start/): install, `jetlag run`, and resetting a running program over the API.
- [docs/guide.md](docs/guide.md): Targets, freezing and advancing, privileges, the stack profile and releasing.
- [docs/api.md](docs/api.md): the HTTP API.
- [docs/monotonic.md](docs/monotonic.md): shifting monotonic clocks, and what happens to sleeps and timeouts.
- [docs/kubernetes.md](docs/kubernetes.md): Targets in a Kubernetes cluster.

## Telemetry

`jetlag` sends one anonymous event per command to SlopKit Analytics (https://analytics.slopkit.dev), and prints a notice on first use.

- Collected: an anonymous installation ID, the command name (such as `shift`, never its arguments), exit code, duration, Jetlag version, OS and architecture, and whether it ran in CI.
- Never collected: arguments, paths, file contents, environment variables, tokens or secrets, user identity.

Turn it off with `jetlag analytics off` (`jetlag analytics` shows the setting), or set `DO_NOT_TRACK=1` or `SLOPKIT_ANALYTICS=off`. The setting lives in `~/.config/jetlag/analytics.toml`.

## Status

Pre-alpha. Linux x86-64 only, the limit of epochd.

## License

[EUPL-1.2](LICENSE)
