# ADR: Keep no state: ask the process, and reconcile cgroup Targets

**Status:** Accepted  
**Date:** 2026-12-01  
**Deciders:** SlopKit maintainers  

## Context

A Clock Shift must outlive any one `jetlag` invocation: `jetlag shift` today, `jetlag advance 1h` in a later shell, `jetlag reset` from a CI job. A Target must also include processes that start inside it while the shift is active, and epochd's own child tracking has a race and stops at exec (see [`docs/spikes/epochd.md`](../spikes/epochd.md)). The spike found that epochd keeps the whole clock (offset or frozen instant, mode, generation) in a page inside the injected process, and that `inject.Adopt(pid)` finds it again.

## Decision

- **Jetlag has no database and no state file.** The process holds its Clock Shift. `status`, `advance` and `unfreeze` read it back with `Adopt`, so any Jetlag, local or served, can continue where another stopped.
- **A Target is `pid:<pid>` or `cgroup:<path>`.** A PID Target is one process and its children are not followed. A cgroup Target is every process in the cgroup and its descendants. Kernel threads, zombies and Jetlag itself are skipped and listed.
- **`jetlag serve` keeps cgroup Targets covered.** It remembers, in memory, the Wall Clock of each cgroup Target it shifted, and every 500 ms (`--reconcile-interval`) it injects members that are still on real time. This is the only state Jetlag keeps, and losing it (a restart) only stops new processes from being covered. A one-shot CLI call shifts the processes that exist now and warns that later ones are not covered.
- **Reset uninstalls.** It removes the hooks from every process, so a Reset process is indistinguishable from an untouched one, and forgets the watch.
- **Monotonic Shift is refused.** `--monotonic` and `"monotonic": true` fail with `unsupported` until epochd can do it (item 1 in [`docs/upstream.md`](../upstream.md)).
- Every operation returns one entry per process, so a failure on one process is visible and does not hide the others.

## Alternatives considered

- **A state file or database of shifts.** It can drift from the truth (processes exit, are shifted by someone else, restart). **Rejected.**
- **epochd's `WithTracking()` to follow children.** Keeps ptrace attached and races on new processes. Used only for `jetlag run`, where the first process is injected before it runs. For everything else **rejected** for now.
- **Selecting processes by process tree (PID and descendants).** Surprising for daemons that double-fork, and the cgroup is the unit that container runtimes and systemd already give us. Left to a later Target kind.

## Consequences

- Without a running `jetlag serve`, a cgroup Target does not cover processes that start later. The CLI says so in a warning.
- A process that execs loses its Injection and reads real time until the next reconcile pass (up to the interval) when a server watches its cgroup, or for good otherwise.
- Operations on a Target are serialized in one Jetlag process. Two Jetlags changing the same process at once is not protected against.
