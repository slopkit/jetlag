# ADR: Stay attached after a Monotonic Shift and translate deadlines

**Status:** Accepted  
**Date:** 2027-01-02  
**Deciders:** SlopKit maintainers  

## Context

A Monotonic Shift changes what a process reads from its clocks, in the vDSO. The kernel's own clocks do not move, and waits run on those. That broke two things:

- A process in a 10-minute sleep slept on for 10 real minutes after a shift of 11 minutes.
- Python, Rust and glibc turn a timeout into a deadline (clock plus timeout) and give the kernel that. After a shift of 30 days, `time.sleep(1)` took 30 days and a second.

The second one makes a Monotonic Shift useless for many programs: they hang at their next timeout.

## Decision

**Waits that are running** are handled at the shift, as an option (`--wake`). Stopping a thread with ptrace interrupts its wait, and its registers decide what happens next. So in the same stop that changes the clock, a wait that is due gets the result "time is up", and a longer one is issued again with the jump taken off. All threads of a process are handled in one stop: a thread that woke before the clock had moved would go back to sleep.

**Waits that start later** are handled by the `Follower`, which keeps the tree attached anyway. At the first Monotonic Shift it installs a seccomp filter that stops a thread (`SECCOMP_RET_TRACE`) only at a call with an absolute deadline: `clock_nanosleep` with `TIMER_ABSTIME`, and the `futex` operations that take one. The Follower writes the deadline, less the Offset, below the thread's stack and points the call at it. When the call returns it puts the register back.

Details that matter:

- The Follower remembers each thread's deadline and when it really ends. The same deadline again, after a signal or a stop, keeps its end, whatever the Offset is by then.
- A thread may have read its clock just before the shift and give its deadline just after. Its system calls are watched until it reads the clock again (the hooks make a system call to read it) or uses the deadline, which then counts on the old Offset.
- The time a relative wait has run is what the kernel reports, or else the time since the thread last ran. That is never too long, so a shortened wait never ends early.

**No filter without a Monotonic Shift.** A run that only moves the Wall Clock is not changed and not slowed.

**If Jetlag dies, the tree dies.** A filtered call without a tracer fails with `ENOSYS`, which programs answer with a busy loop or a crash later on. `PTRACE_O_EXITKILL` makes the end clean. For the same reason `reset` leaves a followed process attached, injected and at an Offset of zero, and `jetlag run` waits for processes the command leaves behind.

**Processes Jetlag did not start get a warning**, not a filter. A one-shot `jetlag shift` cannot stay attached, and a server that did would kill the program when it restarts.

## Alternatives considered

- **Handle the calls inside the process** (`SECCOMP_RET_TRAP` or syscall user dispatch, with a `SIGSYS` handler in the trampoline). No tracer, so about 1 µs per wait and no dependence on Jetlag. But it needs a signal handler in a program that owns its signals: Go and others install their own, a thread that blocks `SIGSYS` is killed, and after `exec` the filter is still there and the handler is not.
- **Seccomp user notification.** The supervisor can answer a call or let it go on, but not change its arguments. To do the wait on behalf of the program would mean to emulate futexes.
- **Time namespaces.** They move `CLOCK_MONOTONIC` for the kernel's waits too. But the offset is fixed once a process is in the namespace, a multi-threaded process cannot enter one, creating one needs privilege, and `CLOCK_REALTIME` is not covered.
- **Jump to a small routine in the process that makes the wait** and puts the registers back itself. Saves the second stop, a third of the cost. A signal handler that runs during the wait, an unwinder or a cancelled thread would find a return address nobody knows. We accept that for the few waits `--wake` shortens, not for every wait.
- **Patch the system call sites.** They are all over the program and its libraries, and in code made at run time.

## Consequences

- Each wait with an absolute deadline costs about 11 µs more in a followed tree after a Monotonic Shift ([measurements](../monotonic.md#a-wait-that-starts-later)). One thread of Jetlag serves the whole tree.
- Without `CAP_SYS_ADMIN` the filter needs `no_new_privs`, so setuid programs in the tree run without their privileges. They already did, being traced without privilege.
- The Follower is now an event loop that owns every thread of a tree instead of a sweep over main threads, and traces all threads from the first Monotonic Shift on.
- Timers that are not waits (`timerfd`, `setitimer`, `timer_create`) and socket timeouts still run on real time. They could be handled the same way at the call that sets them.
