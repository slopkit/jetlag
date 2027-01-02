# SlopKit Jetlag

Jetlag shifts the time that running processes see, without restarting them. It is used to test date-dependent behavior (trials, expiry, scheduled jobs) on a deployed environment.

## Language

**Clock Shift**:
A change to the time a set of processes sees: a forward jump by an Offset, a Freeze, or both. It applies to every process in its Target at once and lasts until it is Reset.
_Avoid_: time travel, time warp, fake time, skew

**Target**:
The set of processes a Clock Shift applies to, selected by Kubernetes labels, pod, cgroup, PID or process tree, or `child`: the program a `jetlag run` started and what it started. A Target includes processes that start inside it while the shift is active.
_Avoid_: selector, victim, scope

**Offset**:
How far a Target's wall clock is ahead of real time.
_Avoid_: delta, skew, drift

**Freeze**:
Stopping a Target's wall clock at one instant until it is advanced, unfrozen or Reset.
_Avoid_: pause, stop-time

**Wall Clock**:
The calendar time a process reads (what day and hour it is). It is always moved by a Clock Shift.
_Avoid_: realtime, system time

**Monotonic Shift**:
An opt-in, per-Target extension of a Clock Shift that also moves monotonic clocks. It is off by default because it breaks timeouts and schedulers in many runtimes, and a program that had one should be restarted after a Reset. A Freeze stops only the Wall Clock.
_Avoid_: full shift, boottime shift

**Wake**:
Ending the waits (sleeps, timeouts) a Target is in when a jump forward of its clock makes them due, and shortening longer ones by the jump. It needs a Monotonic Shift.
_Avoid_: kick, interrupt, skip

**Injection**:
Preparing one process so that its clock can be shifted. It happens once per process, and later changes to the shift do not stop the process, except for a moment with a Wake or, when it is followed, a Monotonic Shift.
_Avoid_: attach, hook, patch

**Node Agent**:
Jetlag running on a Kubernetes node with access to all the node's processes. It resolves a Kubernetes Target to the processes of the matching pods on its own node and shifts them. A Gateway in front of the agents makes a Target span nodes.
_Avoid_: sidecar, controller

**Follow**:
Shifting a command and every process it starts, from that process's first instruction, so launchers (`cargo run`, a shell script, `make`) shift the program they start. `jetlag run` follows by default. After a Monotonic Shift, following also keeps new waits to the length the program asked for, and it lasts until the processes exit.
_Avoid_: track, inherit

**Reset**:
Returning a Target to real time and undoing every Injection (including any Monotonic Shift), so the processes behave as if Jetlag had never touched them. A followed process that had a Monotonic Shift stays followed and injected, on real time.
_Avoid_: restore, rollback, clear
