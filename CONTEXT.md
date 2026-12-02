# SlopKit Jetlag

Jetlag shifts the time that running processes see, without restarting them. It is used to test date-dependent behavior (trials, expiry, scheduled jobs) on a deployed environment.

## Language

**Clock Shift**:
A change to the time a set of processes sees: a forward jump by an Offset, a Freeze, or both. It applies to every process in its Target at once and lasts until it is Reset.
_Avoid_: time travel, time warp, fake time, skew

**Target**:
The set of processes a Clock Shift applies to, selected by Kubernetes labels, pod, cgroup or PID, or `child`: the program a `jetlag run` started. A Target includes processes that start inside it while the shift is active.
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
An opt-in, per-Target extension of a Clock Shift that also moves monotonic clocks. It is off by default because it breaks timeouts and schedulers in many runtimes.
_Avoid_: full shift, boottime shift

**Injection**:
Preparing one process so that its clock can be shifted. It happens once per process, and later changes to the shift do not stop the process.
_Avoid_: attach, hook, patch

**Reset**:
Returning a Target to real time and undoing every Injection, so the processes behave as if Jetlag had never touched them.
_Avoid_: restore, rollback, clear
