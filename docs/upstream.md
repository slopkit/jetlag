# Planned upstream contributions to epochd

Jetlag wraps [epochd](https://github.com/bkaznowski/epochd) (MIT, `v0.8.1`) and does not fork or vendor it (see the [ADR](adr/2026-12-01-wrap-epochd-adr.md)). Everything Jetlag needs and epochd lacks goes here as a patch to propose upstream, so the workarounds below can be deleted when it lands. Nothing has been submitted yet. Roadmap item: J4 in the stack plan.

## Ordered by value to Jetlag

| # | Contribution | Why Jetlag wants it | What Jetlag does meanwhile |
|---|---|---|---|
| 1 | **Monotonic Shift opt-in.** An option to shift `CLOCK_MONOTONIC` and `CLOCK_BOOTTIME` too. epochd's `FUTURE.md` already sketches it. | A Monotonic Shift is a Clock Shift option in [`CONTEXT.md`](../CONTEXT.md). Without it, code that computes deadlines from monotonic time is not moved by a Clock Shift. | `shift --monotonic` and `"monotonic": true` are refused as `unsupported` (HTTP `501`). |
| 2 | **Public state reader.** Something like `inject.Handle.State() (mode, offset, frozenAt, generation)`. | `status` and `advance` need the current state. | `internal/clock` reads the state page with `procmem.ReadMem` and `trampoline.DecodeState`, and knows the layout of `trampoline`'s mask bits. A layout change in epochd breaks it silently. |
| 3 | **`inject.Handle.Advance(d)`.** It exists on `faketime.Handle`, not on `inject.Handle`. | The `faketime.Session` keeps state in the Go process and cannot adopt a process injected earlier, so Jetlag uses `inject` directly. | Jetlag computes the new instant from the state it read (`internal/control`, `advanced`). |
| 4 | **Race-free following of children and exec.** Today `faketime.WithTracking()` keeps ptrace attached and sweeps `/proc` every 100 ms, so a new process can read real time for a moment. Exec drops the hooks (the vDSO is re-mapped). | A Target "includes processes that start inside it while the shift is active". | `jetlag serve` runs a reconciler that injects new members of a cgroup Target every 500 ms. A short window remains. `jetlag run` uses `InjectAtTimeFollowChild`, which is race-free for the first process only. |
| 5 | **README fix: teardown exists.** The README says "no teardown in v1", but `Handle.Uninstall` and `inject.Adopt` are in the `v0.8.1` tag and work (spike J1). Add a test, and a CLI command that uninstalls instead of re-injecting. | The ADR listed "uninstall as part of Reset" as a gap. It is not one. Reset uses `Uninstall`. | `reset` calls `Adopt` then `Uninstall`. `faketimectl reset` itself still only re-injects `time.Now()`. |
| 6 | **arm64.** Trampoline and vDSO patching for aarch64. | Kubernetes nodes and Apple-silicon dev machines. | Jetlag builds only for `linux/amd64`. Other platforms get `ErrUnsupportedPlatform`. |
| 7 | **Kubernetes label Targets.** Selecting pods by label in the DaemonSet and controller. | J5. | Not started. `pid:` and `cgroup:` Targets only. |
| 8 | **Absolute-deadline waits.** `futex`, `timerfd` and `clock_nanosleep(TIMER_ABSTIME)` run on real time in vDSO mode. | A process that sleeps until a shifted instant will not wake. | Documented in the ADR as a known limit. Needs a seccomp-notify or syscall-level mechanism, so probably out of scope for epochd. |

## Notes for the pull requests

- Keep each contribution small and separately testable: epochd has one maintainer. Open an issue first for 1 and 4, because both change behavior.
- Items 2 and 3 are API additions and can go in together.
- Remove the matching workaround from `internal/clock` or `internal/control` in the same Jetlag change that bumps the epochd version.
- Re-run `scripts/spike-epochd.sh` and `go test ./internal/integration/` on each epochd bump.
