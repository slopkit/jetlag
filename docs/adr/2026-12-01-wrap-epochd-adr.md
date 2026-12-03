# ADR: Wrap epochd and contribute upstream rather than build an injector

**Status:** Accepted  
**Date:** 2026-12-01  
**Deciders:** SlopKit maintainers  

## Context

Clock Shifts must cover static Go and Rust binaries and self-hosted Postgres, including `CLOCK_REALTIME`, without restarting processes. Linux time namespaces cannot offset `CLOCK_REALTIME`. libfaketime (LD_PRELOAD) misses static binaries and direct vDSO callers. eBPF cannot see vDSO time reads. Chaos Mesh TimeChaos has no freeze, does not patch `time()`, only follows children that exist at injection, and is driven only through a CRD. **epochd** (MIT, Go, created 2026-06) patches `clock_gettime`, `gettimeofday` and `time` in the vDSO through ptrace. After injection it changes the shift with `process_vm_writev`, without stopping the process. It ships a DaemonSet needing only `CAP_SYS_PTRACE`, an HTTP controller, a CLI and a Go SDK. Its gaps: x86-64 only, no monotonic shift, no uninstall, a race when tracking children, and a single maintainer. Full comparison: [`slopkit-test/docs/research/time-travel.md`](../../../slopkit-test/docs/research/time-travel.md).

## Decision

Jetlag wraps epochd as an upstream dependency and does not fork it. We contribute the missing pieces upstream: arm64, Monotonic Shift opt-in, uninstall as part of Reset, child and exec follow-up, and Kubernetes label Targets. Jetlag itself adds the slopkit packaging: a Push add-on, the Hunt Clock Driver integration, and a stable API (set Offset, Freeze, advance, Reset, query, dry-run Target resolution).

## Alternatives considered

- **Fork epochd into our own product.** (Partly taken in the end: [2026-12-03](2026-12-03-fork-epochd-adr.md) pins a fork for the three changes we need.) More control, but it duplicates a young project. Kept as the fallback if upstream stalls.
- **Build from scratch in Rust.** **Rejected for now.**
- **Chaos Mesh TimeChaos, libfaketime, time namespaces, VM clock.** **Rejected** for the reasons above. libfaketime and the VM clock stay on Hunt's ROADMAP as extra Clock Drivers.

## Consequences

- Jetlag depends on one maintainer's roadmap. We need to watch upstream and be ready to fork.
- The privileges required (hostPID plus `CAP_SYS_PTRACE`) are close to node-root, so Jetlag is only for Controlled Environments.
- Timers armed for an absolute wall-clock deadline (`futex`, `timerfd`) still fire on real time. This is documented as a known limit.
