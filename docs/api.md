# Jetlag HTTP API

`jetlag serve --listen 127.0.0.1:7420` serves the same operations as the CLI as JSON over HTTP. The CLI is a client of it too: `jetlag <command> --server http://127.0.0.1:7420` (or `JETLAG_URL`). Terms are defined in [`CONTEXT.md`](../CONTEXT.md).

The server needs the same privilege as the CLI: it can change only processes it descends from, unless it has `CAP_SYS_PTRACE` (see [`spikes/epochd.md`](spikes/epochd.md)).

## Access

- **Loopback, no token (default).** The server answers only when the `Host` header is a loopback name (`127.0.0.1`, `[::1]`, `localhost`). This stops a web page from reaching it through DNS rebinding.
- **Token.** With `--token-file FILE` (or `JETLAG_TOKEN_FILE`, or `JETLAG_TOKEN`), every request except `GET /healthz` needs `Authorization: Bearer <token>`. There is no `--token` flag, because arguments are visible in `ps`.
- **Non-loopback `--listen`** is refused unless a token is set or `--allow-unauthenticated` is given.
- `POST` bodies must be `application/json`, at most 64 KiB, with no unknown fields.

## Endpoints

A **Target** is written `pid:<pid>` or `cgroup:<path>`. A cgroup path is absolute under the cgroup2 mount (`/sys/fs/cgroup/app.slice`) or relative to it (`/app.slice`). It covers the cgroup and its descendants.

An **Offset** (`offset`, `by`) is a duration in days, hours, minutes and seconds, such as `30d`, `-2h`, `1d12h`, `90m`. A **time** (`at`) is RFC 3339.

| Method and path | Body or query | Does |
|---|---|---|
| `GET /healthz` | | `{"status":"ok","version":"..."}`. No auth. |
| `GET /v1/resolve` | `?target=T` | Dry run: lists the processes the Target selects. Changes nothing. |
| `GET /v1/status` | `?target=T` | Reads each process's Wall Clock. |
| `POST /v1/shift` | `{"target":"T","offset":"30d"}` or `{"target":"T","at":"2030-01-01T00:00:00Z"}`, optional `"freeze":true`, `"monotonic":true`, `"wake":true` | Sets the Offset (injecting the process first if needed). With `freeze`, the clock stops at the shifted instant. Exactly one of `offset` and `at`, and not both `freeze` and `wake`. |
| `POST /v1/freeze` | `{"target":"T"}`, optional `"at":"<time>"` | Stops the clock. Without `at` it stops at what the Target's lowest pid shows now. |
| `POST /v1/unfreeze` | `{"target":"T"}` | A frozen clock runs again from the instant it stopped at. Processes that are not frozen are left alone. |
| `POST /v1/advance` | `{"target":"T","by":"1h"}`, optional `"wake":true` | Moves each clock by `by` (negative moves back), keeping its mode. A frozen clock stays frozen. |
| `POST /v1/reset` | `{"target":"T"}` | Back to real time. Removes every Injection, so processes behave as if Jetlag had never touched them. Works on a process that was never injected. A program under `jetlag run` that had a Monotonic Shift keeps its Injection, with an Offset of zero ([why](monotonic.md#a-wait-that-starts-later)). |

`monotonic: true` is a Monotonic Shift: the monotonic clocks move with the Wall Clock (see [`monotonic.md`](monotonic.md) for what that does to timers). Processes report `"monotonic": true` in results. `advance`, `freeze` and `unfreeze` keep it.

`wake: true` also ends the kernel waits (sleeps, timeouts) that a jump forward makes due, and shortens longer ones by the jump ([details](monotonic.md#a-wait-that-is-already-running---wake)). On `shift` it implies `monotonic`. On `advance` every process must have a Monotonic Shift; otherwise the request fails with `invalid_request` and changes nothing. A process that exits because its wait ended is listed in `skipped` and is not an error.

A Target is `pid:<pid>`, `tree:<pid>` (the process and all its descendants now), `cgroup:<path>`, or under `jetlag run --listen`, `child`.

## Responses

### Operation result

`status`, `shift`, `freeze`, `unfreeze`, `advance` and `reset` return a **Result**:

```json
{
  "target": "pid:458848",
  "ok": true,
  "now": "2026-12-01T11:02:19.292604512+01:00",
  "processes": [
    {
      "pid": 458848,
      "comm": "sleep",
      "cmdline": "sleep 20",
      "mode": "advancing",
      "time": "2026-12-31T11:02:19.29260357Z",
      "offset": "+30d1h",
      "offset_seconds": 2595600,
      "injected": true,
      "generation": 1
    }
  ],
  "skipped": [{"pid": 7, "comm": "kworker", "reason": "kernel thread"}],
  "warnings": ["one-shot: processes that start in this Target later are not shifted; run jetlag serve to cover them"]
}
```

| Field | Meaning |
|---|---|
| `ok` | `true` when no process reported an error. |
| `now` | Real time the operation ran at. |
| `mode` | `real`, `advancing` or `frozen`. |
| `time` | The Wall Clock the process sees now. |
| `offset`, `offset_seconds` | `time` minus real time. For a frozen clock this shrinks as real time passes. |
| `injected` | Whether epochd's hooks are in the process. After `reset` it is `false`, except under `jetlag run` after a Monotonic Shift. |
| `generation` | How many times epochd wrote the clock. |
| `error` | Present instead of the clock fields when the operation failed for that process: `{"code","message"}`. Codes: `permission_denied`, `process_gone`, `injection_lost` (the process exec'd), `failed`. |
| `skipped` | Processes the Target matched that Jetlag never touches (kernel threads, zombies, itself), and processes that exited when `wake` ended their wait. |
| `warnings` | Notes such as: a cgroup shift made by a one-shot CLI call does not cover processes that start later; after a Monotonic Shift of processes Jetlag did not start, the waits they start from now on last longer by the Offset. The CLI prints them on stderr. |

One stuck process never hides the others, so a failure on some processes is a Result and not an HTTP error. The status code summarizes it:

| Status | When |
|---|---|
| `200` | Every process succeeded, or the Target selects nothing. |
| `207` | Some processes failed and some succeeded. |
| `403` | Every process failed with `permission_denied`. |
| `500` | Every process failed, for other reasons. |

A `403` or `500` with a `processes` body is a Result. A body with an `error` object is a request-level error (below).

### Resolution

`GET /v1/resolve` returns `{"target","processes":[{"pid","comm","cmdline"}],"skipped":[...]}` with `200`. An empty cgroup is not an error.

### Request-level errors

```json
{"error": {"code": "invalid_request", "message": "exactly one of offset and at is required"}}
```

| Status | `code` | When |
|---|---|---|
| `400` | `invalid_request` | Bad Target, offset or time, bad JSON, both or neither of `offset` and `at`, `wake` with `freeze`, `wake` on an `advance` without a Monotonic Shift, refusing to shift Jetlag itself. |
| `401` | `unauthorized` | Missing or wrong bearer token. |
| `403` | `forbidden` | No token configured and the `Host` header is not loopback. |
| `404` | `not_found` | The process or cgroup does not exist, or the endpoint does not. |
| `415` | `invalid_request` | A `POST` without `Content-Type: application/json`. |
| `501` | `unsupported` | Reserved for options a backend cannot do (none today). |
| `500` | `internal` | Anything unexpected. |

## Cgroup Targets and new processes

A process that starts in a cgroup Target after a shift gets the shift too, but only while a server is running. `jetlag serve` runs a reconciler (every `--reconcile-interval`, default 500 ms) that injects new members of every cgroup Target that is shifted. The record of those Targets lives in the server's memory: restarting the server forgets them, although the processes stay shifted. A one-shot CLI call (`jetlag shift --target cgroup:...` with no `--server`) shifts only the processes there now and prints a warning.

Under `jetlag run --listen`, the Target `child` (or an empty or missing `target`) is `tree:<pid>` of the command `jetlag run` started: the command and the processes it started.

A PID Target is only that process. Its children are not followed. Use a cgroup Target, or start the program with `jetlag run`.

## Examples

```sh
jetlag serve --listen 127.0.0.1:7420 &

curl -s 'http://127.0.0.1:7420/v1/resolve?target=cgroup:/app.slice'

curl -s -X POST http://127.0.0.1:7420/v1/shift \
  -H 'Content-Type: application/json' \
  -d '{"target":"cgroup:/app.slice","offset":"30d"}'

curl -s -X POST http://127.0.0.1:7420/v1/advance \
  -H 'Content-Type: application/json' \
  -d '{"target":"cgroup:/app.slice","by":"1h"}'

curl -s -X POST http://127.0.0.1:7420/v1/reset \
  -H 'Content-Type: application/json' \
  -d '{"target":"cgroup:/app.slice"}'
```

## CLI exit codes

`0` success, `1` the operation failed or failed for some processes (details on stderr), `2` the command was used wrongly. `jetlag run` exits with the command's own code (`128+n` if a signal killed it).
