# Architecture Decision Records

Accepted ADRs for SlopKit Jetlag. Vocabulary: [`../../CONTEXT.md`](../../CONTEXT.md).

| ADR | Title |
|---|---|
| [2026-12-01](./2026-12-01-wrap-epochd-adr.md) | Wrap epochd and contribute upstream |
| [2026-12-01](./2026-12-01-ask-the-process-adr.md) | Keep no state: ask the process, and reconcile cgroup Targets |
| [2026-12-01](./2026-12-01-ptrace-privilege-adr.md) | Jetlag works on its own descendants, or with CAP_SYS_PTRACE |
| [2026-12-01](./2026-12-01-api-access-adr.md) | The Jetlag API is loopback-only unless it has a token |
| [2026-12-02](./2026-12-02-patch-epochd-adr.md) | Carry our epochd changes as patches against the pinned version (superseded) |
| [2026-12-03](./2026-12-03-fork-epochd-adr.md) | Use our own epochd fork, `slopkit/epochd` |
| [2027-01-02](./2027-01-02-translate-deadlines-adr.md) | Stay attached after a Monotonic Shift and translate deadlines |
