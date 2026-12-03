# Planned upstream contributions to epochd

Jetlag wraps [epochd](https://github.com/bkaznowski/epochd) (MIT, `v0.8.1`) and wrapped it rather than forked it ([ADR](adr/2026-12-01-wrap-epochd-adr.md)); until upstream takes our changes it builds against our fork, [`slopkit/epochd`](https://gitlab.techtailors.net/slopkit/epochd) ([ADR](adr/2026-12-03-fork-epochd-adr.md)). Everything Jetlag needs and epochd lacks goes here as a change to propose upstream. Items 1, 4 and 5 are written (J4): they are commits on the fork's `slopkit` branch, and each has a pull-request draft in [`upstream/`](upstream/). **Nothing has been submitted: no issue, no pull request, no contact with the project.** A human decides when.

## Ordered by value to Jetlag

| # | Contribution | Why Jetlag wants it | What Jetlag does meanwhile |
|---|---|---|---|
| 1 | **Monotonic Shift opt-in.** *Fork commit 1, draft [epochd-monotonic-shift.md](upstream/epochd-monotonic-shift.md).* An option to shift `CLOCK_MONOTONIC` and `CLOCK_BOOTTIME` too. epochd's `FUTURE.md` already sketches it. | A Monotonic Shift is a Clock Shift option in [`CONTEXT.md`](../CONTEXT.md). Without it, code that computes deadlines from monotonic time is not moved by a Clock Shift. | Done through the patch: `shift --monotonic`, `"monotonic": true`. See [monotonic.md](monotonic.md). |
| 2 | **Public state reader.** *`Handle.State()` is in fork commit 1.* Something like `inject.Handle.State() (mode, offset, frozenAt, generation)`. | `status` and `advance` need the current state. | `internal/clock` reads the state page with `procmem.ReadMem` and `trampoline.DecodeState`, and knows the layout of `trampoline`'s mask bits. A layout change in epochd breaks it silently. |
| 3 | **`inject.Handle.Advance(d)`.** It exists on `faketime.Handle`, not on `inject.Handle`. | The `faketime.Session` keeps state in the Go process and cannot adopt a process injected earlier, so Jetlag uses `inject` directly. | Jetlag computes the new instant from the state it read (`internal/control`, `advanced`). |
| 4 | **Race-free following of children and exec.** *Fork commit 3, draft [epochd-follow-children.md](upstream/epochd-follow-children.md).* Today `faketime.WithTracking()` keeps ptrace attached and sweeps `/proc` every 100 ms, so a new process can read real time for a moment. Exec drops the hooks (the vDSO is re-mapped). | A Target "includes processes that start inside it while the shift is active". | `jetlag run` uses the fork commit's `inject.Follow`: forks and execs are traced, so no process reads real time. `jetlag serve` still runs a reconciler for cgroup Targets (every 500 ms, with a short window), because it did not start those processes. |
| 5 | **README fix: teardown exists.** *Fork commit 2, draft [epochd-reset-uninstalls.md](upstream/epochd-reset-uninstalls.md).* The README says "no teardown in v1", but `Handle.Uninstall` and `inject.Adopt` are in the `v0.8.1` tag and work (spike J1). The patch adds `inject.Reset` and makes `faketimectl reset` uninstall. | The ADR listed "uninstall as part of Reset" as a gap. It is not one. Reset uses `Uninstall`. | `reset` calls `Adopt` then `Uninstall`. `faketimectl reset` itself still only re-injects `time.Now()`. |
| 6 | **arm64.** Trampoline and vDSO patching for aarch64. | Kubernetes nodes and Apple-silicon dev machines. | Jetlag builds only for `linux/amd64`. Other platforms get `ErrUnsupportedPlatform`. |
| 7 | **Kubernetes label Targets.** | J5. | epochd already ships a controller and agent with label selection (`pkg/k8sresolve`). Jetlag adds its own `k8s:` Target and node agent ([docs/kubernetes.md](kubernetes.md)); nothing to send upstream. |
| 8 | **Absolute-deadline waits.** `futex`, `timerfd` and `clock_nanosleep(TIMER_ABSTIME)` run on real time in vDSO mode. | A process that sleeps until a shifted instant will not wake. | Documented in the ADR as a known limit. Needs a seccomp-notify or syscall-level mechanism, so probably out of scope for epochd. |

## Notes for the pull requests

- Keep each contribution small and separately testable: epochd has one maintainer. Open an issue first for 1 and 4, because both change behavior.
- Items 2 and 3 are API additions and can go in together.
- Remove the matching workaround from `internal/clock` or `internal/control` in the same Jetlag change that bumps the epochd version.
- Re-run `scripts/spike-epochd.sh` and `go test ./internal/integration/` on each epochd bump.
