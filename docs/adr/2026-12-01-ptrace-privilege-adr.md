# ADR: Jetlag works on its own descendants, or with CAP_SYS_PTRACE

**Status:** Accepted  
**Date:** 2026-12-01  
**Deciders:** SlopKit maintainers  

## Context

Injection uses `ptrace` and `process_vm_writev`. Under Yama `ptrace_scope=1`, the default on most distributions, a process may only do that to its own descendants. Measured on this host with no capabilities: `/proc/<pid>/maps` can still be read, but injecting, writing, reading back or adopting an unrelated process fails with `EPERM` (spike J1). The ADR on wrapping epochd already accepts that Jetlag is for Controlled Environments.

## Decision

- Jetlag never asks for or uses `sudo`, and never changes `ptrace_scope`.
- It works on a process when it is an ancestor of it, or when the `jetlag` binary has `CAP_SYS_PTRACE` (`setcap cap_sys_ptrace+ep`) or runs as root.
- **`jetlag run [--offset D] [--listen ADDR] -- CMD` is the rootless path.** It starts CMD as a child already shifted (before the program executes any of its own code), serves the API for it if asked, relays signals and exits with the command's code. While it serves the API it reaps the child only after it has exited, because a `wait` from Jetlag can swallow the ptrace stop epochd is waiting for.
- Operations that fail with `EPERM` report `permission_denied` for that process, and the CLI prints a hint naming `jetlag run` and `setcap`.
- Resolve (the dry run) needs no privilege.

## Alternatives considered

- **Require root.** Simpler to document, but makes local development and CI harder, and gives a wider blast radius.
- **`ptrace_scope=0`.** Host-wide and weakens every process. **Rejected.**
- **`PR_SET_PTRACER` in the Targets.** Would need every Target to cooperate.

## Consequences

- Processes started by process-compose, systemd or Kubernetes are not Jetlag's descendants. Shifting them needs the capability on the binary (or on the DaemonSet), or wrapping their start command in `jetlag run`.
- A `setcap`'d binary cannot live in a Nix store path. The stack process copies it to a writable path first (see the README).
- Non-dumpable and setuid processes cannot be shifted without root, and `ptrace_scope=3` makes injection impossible.
