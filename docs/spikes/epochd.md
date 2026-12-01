# Spike J1: shifting running processes with epochd

Date: 2026-12-01. Question: can [epochd](https://github.com/bkaznowski/epochd) (MIT, Go) shift the Wall Clock of a static Go binary and a Rust binary that are already running, found by PID, locally and without root?

**Answer: yes, as long as Jetlag is an ancestor of the Target.** A non-descendant needs `CAP_SYS_PTRACE` or `ptrace_scope=0`. Every Clock Shift operation we need works, including Reset with a real uninstall, which epochd's README still lists as missing.

## Versions

| Item | Version |
|---|---|
| epochd | `v0.8.1` (tag), commit `85eaf1f` on `main`. SDK module `pkg/faketime/v0.8.1` |
| Go | 1.27.3 (devenv) |
| Rust | 1.99.1 (devenv) |
| Kernel | Linux 7.3.5-zen1, x86-64 |
| Yama `ptrace_scope` | 1 (the default on most distributions) |
| User | uid 1001, no capabilities, no `sudo` used |

## Results

Reproduce with `devenv shell -- ./scripts/spike-epochd.sh`. The driver ([`spikes/epochd/main.go`](../../spikes/epochd/main.go)) starts the target as its own child, then calls epochd's `inject` package by PID. The targets ([`spikes/epochd/targets/`](../../spikes/epochd/targets/)) print `<pid> <kind> <wall unix ms> <monotonic ms>` every 100 ms.

| Target | Build | Result |
|---|---|---|
| `gotime` | Go, `CGO_ENABLED=0`, statically linked | all 19 checks pass |
| `rstime` | Rust, dynamically linked against glibc | all 19 checks pass |
| `rstime` | Rust, `static-pie` (glibc static, built by hand, see below) | shifted, advancing and frozen, via `faketimectl run` |

Checks that pass for both targets (output of the run, trimmed):

```
baseline is real time              skew -1ms
inject +30d by PID                 error=<nil>, injection took 2ms
wall clock is +30d                 skew 720h0m0s
wall clock still advances          advanced 1.4s in 1.2s
monotonic is NOT shifted           mono advanced 1.4s (real 1.4s)
freeze at 2030-06-15T12:00Z        read 2030-06-15T12:00:00Z then 2030-06-15T12:00:00Z
advance frozen by +1h              read 2030-06-15T13:00:00Z
unfreeze (SetTime)                 advanced 1.4s
reset via SetTime(now)             skew -13ms
adopt injected process             error=<nil>
shift -2h via adopted handle       skew -2h0m0s
uninstall hooks                    clock is real after uninstall, skew -18ms
adopt after uninstall fails        inject: the process does not carry the hooks
```

epochd's own tests for `vdso`, `procmem`, `trampoline` and `inject` also pass on this host (`go test ./pkg/vdso/ ./pkg/procmem/ ./pkg/trampoline/ ./pkg/inject/`).

### What works

- **Offset** (+30 days, −2 hours): the target's `CLOCK_REALTIME` reads shift at once. Injection took about 2 ms and the processes never noticed.
- **Freeze** at an absolute instant. Reads return exactly that instant, even across a 1.2 s real-time wait.
- **Advance** of a frozen clock is just `Freeze(at + d)`. epochd's `inject.Handle` has no `Advance`. `faketime.Handle.Advance` computes the new instant the same way and we do too. Advance of a running clock is `SetTime(now + currentOffset + d)`.
- **Unfreeze** is `SetTime(frozenInstant)`: the clock advances again from where it stopped.
- **Reset**: epochd's documented reset is `SetTime(time.Now())`, which leaves the hooks in place. Each `CLOCK_REALTIME` read then costs a real syscall instead of the vDSO fast path. `Handle.Uninstall()` goes further: it restores the original vDSO bytes and unmaps the trampoline page. The README says "no teardown in v1", but `Uninstall` and `Adopt` are in the `v0.8.1` tag. After `Uninstall` the process behaves as if it had never been touched, which matches our definition of Reset. **The ADR lists "uninstall as part of Reset" as an upstream gap, and it is not one.** `docs/upstream.md` has the update.
- **Adopt**: `inject.Adopt(pid)` returns a `Handle` for a process that already carries the hooks, or `ErrNotInjected`. This is what makes a stateless CLI possible: the state lives in the target's memory, so a later `jetlag advance` call finds it again. The state struct (offset, mask, generation) can be read back with `procmem.ReadMem` and `trampoline.DecodeState`, which gives us `status` without keeping any state of our own.
- **Monotonic**: `CLOCK_MONOTONIC` is not touched. The target's monotonic reading advanced at real speed while the Wall Clock was shifted. A Monotonic Shift is not available (see below).

### What does not work, and what it needs

- **`ptrace_scope=1` blocks non-descendants.** From a plain shell, attaching to an unrelated running `gotime`:

  ```
  $ faketimectl inject --pid=194469 --time=2030-01-01T00:00:00Z
  faketimectl: inject: inject: Seize pid 194469: procmem: PTRACE_SEIZE pid 194469: operation not permitted
  ```

  Yama's rule applies to `PTRACE_ATTACH`/`SEIZE` and also to the memory access that the cheap update path uses. Measured against an unrelated same-uid `gotime` with no capabilities:

  ```
  read /proc/<pid>/maps:   ok (1930 bytes)         # so Target resolution and listing still work
  process_vm_readv vdso:   operation not permitted
  process_vm_writev vdso:  operation not permitted
  inject.Adopt:            open /proc/<pid>/mem: permission denied
  ```

  So a non-descendant cannot be injected, written, read back or adopted. Resolving it (dry run) still works. The options, none needing `sudo` from us:

  1. **Run the target as a child of Jetlag** (`jetlag run -- <cmd>`). Works rootless on any Yama setting up to 1. This is what the spike and Jetlag's integration test do.
  2. **Give the Jetlag binary `CAP_SYS_PTRACE`**: `setcap cap_sys_ptrace+ep jetlag` once, as root, or run it as root. Works for any process of the same kind, under `ptrace_scope` 0, 1 or 2.
  3. **Set `kernel.yama.ptrace_scope=0`** (root, host-wide, weakens every process on the machine). Not recommended.
  4. `ptrace_scope=3` cannot be made to work at all.

  The target also must not be non-dumpable (`PR_SET_DUMPABLE=0`), and setuid targets are out of reach without root. Both are expected by the research note.
- **No Monotonic Shift.** epochd passes `CLOCK_MONOTONIC` and `CLOCK_BOOTTIME` through by design (`FUTURE.md` sketches an opt-in). Jetlag reports the option as unsupported.
- **Children are not followed** by `inject.InjectAtTime`. Following forks and exec needs `faketime.WithTracking()` (ptrace stays attached, plus a 100 ms `/proc` sweep, so there is a race window). Jetlag instead re-injects new members of a cgroup Target from a reconciler (see ADR on the Target model).
- **Exec drops the hooks**: exec re-maps the vDSO. A shifted process that execs reads real time until it is injected again. `Handle` writes return `ErrHooksLost` in that case.
- **Absolute-deadline waits** (`futex`, `timerfd`, `clock_nanosleep(TIMER_ABSTIME)`) still run on real time in vDSO mode. This is known and documented in the ADR.
- **x86-64 only.**

### Static glibc Rust

The devenv Rust toolchain has only the `x86_64-unknown-linux-gnu` target and no static glibc, so `-C target-feature=+crt-static` fails to link out of the box. For the one-off check, `nix build nixpkgs#glibc.static` gave a `libc.a`, and `RUSTFLAGS='-C target-feature=+crt-static -L <glibc-static>/lib' cargo build --release` produced a `static-pie` binary that `faketimectl run --time=...` shifted correctly. The spike script uses the dynamic build to stay reproducible without extra Nix packages.

## Commands

```sh
# Build epochd (outside this repo)
git clone https://github.com/bkaznowski/epochd && cd epochd && git checkout v0.8.1
CGO_ENABLED=0 go build -o faketimectl ./cmd/faketimectl

# One-off: run a program on a shifted clock, no privileges, no controller
./faketimectl run --time=2026-12-31T00:00:00Z [--freeze] -- ./target

# The spike in this repo
devenv shell -- ./scripts/spike-epochd.sh
```

epochd's `faketimectl inject` and `reset` are one-shot, so they only suit `CAP_SYS_PTRACE` setups. Its `reset` re-injects with `time.Now()` and never uninstalls.

## Consequences for J2

- Use `pkg/inject` (`InjectAtTime`, `InjectFrozen`, `Adopt`, `Handle.SetTime`, `Freeze`, `Uninstall`) directly. The `pkg/faketime` Session and Handle keep state in the Go process and cannot adopt a process injected earlier.
- No state file or database is needed: ask the process.
- Jetlag must either be an ancestor of its Targets or carry `CAP_SYS_PTRACE`. The CLI has to say so clearly when it hits `EPERM`.
