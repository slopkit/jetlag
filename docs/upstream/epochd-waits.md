# Draft upstream PR: waits under a monotonic shift

Changes in `pkg/inject` and `pkg/procmem` of [slopkit/epochd](https://gitlab.techtailors.net/slopkit/epochd), on top of the Monotonic Shift and `Follower` changes, which it needs. Not submitted. Nothing here has been sent to the epochd project.

## Title

`inject: end due waits when the monotonic clock jumps, and translate deadlines of followed processes`

## Description

The hooks move the clocks a process reads, and the kernel keeps measuring waits on its own. So a process in `sleep 600` sleeps on after its clock jumped 11 minutes, and a program that waits for `now + 1s` on a clock that is 30 days ahead waits 30 days. This change handles both.

**`inject.Shift(pid, state, wake)`** injects or updates a process like `Inject` and `SetState`. With `wake` it also goes through the timed waits the process's threads were in when they were stopped. One the jump has made due returns as if its time were up (`ETIMEDOUT` for futexes, 0 with empty fd sets for `select`). A longer one is issued again with the jump taken off, from a few instructions in the free part of the trampoline page, because the timeout argument is in the caller's memory. A wait without a limit goes on, and a clock that does not jump forward ends nothing. Covered: `nanosleep`, `clock_nanosleep`, `futex`, `poll`, `ppoll`, `select`, `pselect6`, `epoll_wait`, `epoll_pwait`, `epoll_pwait2`.

**`Follower`** installs a seccomp filter at the first shift with `Monotonic`. It returns `SECCOMP_RET_TRACE` for `clock_nanosleep(TIMER_ABSTIME)` and for futex operations with an absolute deadline, and allows everything else. The Follower gives the call a copy of the deadline translated to the kernel's clock, and restores the argument when it returns. Without such a shift there is no filter.

**Changes in behaviour.**

- `Follower` traces every thread after the first monotonic shift, not only main threads, and runs its whole event loop on the tracer's thread.
- From then on it holds the tree with `PTRACE_O_EXITKILL`: `Stop` kills those processes, and `Reset` leaves them followed with an offset of zero. `Bound` lists them.
- `procmem.Seize` and `vdso.Locate` work on a process whose main thread has exited.

**Cost.** About 11 µs per wait for a deadline (two stops), nothing for other calls.

**Tests.** Every kind of wait with a raw system call, in a process attached to and in a followed one: ended, shortened twice, left alone by a jump back, by a shift without `wake` and after `SIGSTOP`/`SIGCONT`, and after the main thread has exited. Deadlines after `exec`, and across signals with handlers. 32 threads in short waits while shifts, advances and resets arrive.

**Limits.** `timerfd`, `setitimer`, `timer_create`, `SO_RCVTIMEO` and `io_uring` timeouts stay on real time. In a process that is not followed, waits for a deadline that start after the shift are not translated.

**Review notes.**

- `decodeWait` in `waits.go` is the one list of system calls; `deadlineFilter` in `seccomp.go` must match its absolute ones.
- How long a relative wait has run is estimated from `/proc/<tid>/sched`, compared on the same CPU. It needs `CONFIG_SCHED_DEBUG` and errs on the long side.
- The Follower wakes its blocking `wait4` with a real-time signal (63) to its own thread.
