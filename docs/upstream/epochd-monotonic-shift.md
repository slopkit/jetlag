# Draft upstream PR: opt-in Monotonic Shift

Commit `inject, trampoline: opt-in Monotonic Shift` on the [`slopkit` branch of slopkit/epochd](https://gitlab.techtailors.net/slopkit/epochd/-/commits/slopkit), on top of `v0.8.1`. Not submitted. Nothing here has been sent to the epochd project.

## Title

`inject, trampoline: opt-in monotonic clock shift (CLOCK_MONOTONIC, _RAW, _COARSE, CLOCK_BOOTTIME)`

## Description

epochd moves only the wall clock, so code that computes a deadline from a monotonic clock (Go's `time.Since`, Rust's `Instant`, Node's `performance.now`) does not see a time-shifted test environment move forward. `FUTURE.md` sketches an option for this; this implements it, off by default.

**Trampoline.** `enabledMask` bit 2 (`MaskMonotonic`) selects the shift. With it set, `clock_gettime` also adds the state's offset to `CLOCK_MONOTONIC`, `CLOCK_MONOTONIC_RAW`, `CLOCK_MONOTONIC_COARSE` and `CLOCK_BOOTTIME`; other clock ids (including `CLOCK_TAI`) pass through. The wall clock behaves as before, and nothing changes for callers that do not set the bit. In frozen mode the monotonic clocks keep running rather than freezing (every timeout in the process would hang), shifted by whole seconds kept in the last four bytes of the state, which were padding. So the state stays 32 bytes, and the preload library, which reads the same struct, is unaffected.

**Go API.** `inject.State{Frozen, Offset, At, Monotonic}` with `Inject`, `InjectFollowChild`, `Handle.SetState` and `Handle.State` (a reader for the state, which `faketimectl status`-style tools and the agent need anyway). `SetTime` and `Freeze` keep their meaning and turn the shift off. `faketimectl inject|run --monotonic`.

**Tests.** Hook-level tests call the compiled hooks directly (advancing, negative offset with borrow, frozen, bit off, hooks disabled, other clock ids, EFAULT). Process-level tests inject into a real child and read the monotonic clock through Go's runtime: shift on, off, advance, frozen, uninstall. `go test ./pkg/... ./cmd/faketimectl` passes on x86-64 Linux 7.3 without root.

**Caveats to document** (README and `FUTURE.md` are updated in the patch): a timer armed before a forward shift fires at once, and one armed while shifted waits for the whole shift if the hooks are later uninstalled, which Go's runtime timers do. So the option suits tests that restart the process afterwards.

**Review notes.**
- `trampoline.bin`, `trampoline.elf`, `offsets_generated.go` and `trampoline.src.sha256` were rebuilt with gcc 16 and binutils 2.46, not the Dockerfile's Ubuntu 22.04 toolchain. Please regenerate with `build.sh` before merging.
- Frozen mode with a Monotonic Shift is limited to ±68 years from real time (`ErrMonotonicRange`).
