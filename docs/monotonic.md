# Monotonic Shift

A Clock Shift moves the Wall Clock. Many programs time things with a monotonic clock instead (`CLOCK_MONOTONIC`, `CLOCK_BOOTTIME`, Go's `time.Since`, Rust's `Instant`, Node's `performance.now`), so a Trial that is "30 days" by `Instant` does not end when the Wall Clock moves 30 days. A **Monotonic Shift** moves those clocks by the same Offset.

```sh
jetlag shift --target tree:4242 --offset 30d --monotonic
jetlag run --offset 30d --monotonic -- ./my-server
curl -X POST http://127.0.0.1:7420/v1/shift -d '{"target":"child","offset":"30d","monotonic":true}'
```

`status` shows `advancing+mono`. `advance`, `freeze` and `unfreeze` keep the option; a later `shift` without `--monotonic` ends it; `reset` ends it with everything else.

## What moves

`CLOCK_MONOTONIC`, `CLOCK_MONOTONIC_RAW`, `CLOCK_MONOTONIC_COARSE` and `CLOCK_BOOTTIME`, read through the vDSO (which is what the Go, Rust and C runtimes do). `CLOCK_TAI` and the process and thread CPU clocks do not move. The kernel itself stays on real time, which matters for [waits](#waits).

A **Freeze** stops the Wall Clock only. The monotonic clocks keep running at the real rate, shifted by the whole seconds the clock was ahead when it froze: freezing them would hang every timeout in the program.

## Waits

A sleep or a timeout is a wait in the kernel, and the kernel does not see the shift. Two things follow, and Jetlag handles both.

### A wait that is already running: `--wake`

A process that is in a 10-minute sleep does not notice that its clock jumped 11 minutes. `--wake` ends the waits a jump forward makes due:

```sh
jetlag shift --target child --offset 11m --wake   # implies --monotonic
jetlag advance --target child --wake 1h           # needs a Monotonic Shift already
```

In the API it is `"wake": true` on `shift` and `advance`. It works for every Target.

- A wait that is longer than the jump is shortened by the jump. `sleep 20`, shifted by 14 s after 2 s, ends 4 s later.
- A wait without a timeout goes on. So does every wait when the clock jumps back or not at all.
- `--wake` cannot be combined with `--freeze`, and `advance --wake` refuses a Target in which any process has no Monotonic Shift. A runtime that looks at its clock again after waking would go back to sleep if only the Wall Clock had moved.

Covered are `nanosleep`, `clock_nanosleep`, `futex` (and with it every mutex, condition variable and channel with a timeout), `poll`, `ppoll`, `select`, `pselect6`, `epoll_wait`, `epoll_pwait` and `epoll_pwait2`.

**Accuracy.** The kernel does not always say how long a relative wait has run. Jetlag then uses the time since the thread last ran, which is a few milliseconds to a tenth of a second too short. So a shortened wait can end that much late, never early. If the time cannot be known at all, the wait counts as just started and ends late by as long as it had waited. That happens when the thread's CPU is not one Jetlag may run on, when the kernel has no `/proc/<pid>/sched`, and after something else (a debugger, `SIGSTOP`) interrupted the wait of a process Jetlag did not start.

### A wait that starts later

Python's `time.sleep`, Rust's `recv_timeout` and `pthread_cond_timedwait` read the clock, add the timeout, and give the kernel that deadline. The program's clock is ahead by the Offset and the kernel's is not, so the wait would last longer by the Offset, or end at once if the Offset is negative.

**Under `jetlag run` these waits last as long as the program asked for**, in every process the command starts, and after any order of `shift`, `advance` and `reset`. Jetlag stays attached and translates the deadline of each such call, on the monotonic clocks and on `CLOCK_REALTIME`. This starts with the first Monotonic Shift, and has a price from then on:

- **The program depends on Jetlag.** The kernel now asks Jetlag about these calls (a seccomp filter), and a filter cannot be taken out. If Jetlag dies or is killed, the kernel kills the program and everything it started. If the command exits and leaves other processes running, `jetlag run` waits for them; Ctrl-C ends them.
- **`reset` keeps the Injection**, with an Offset of zero. The clocks are real again, `status` says `real`, and `injected` stays `true`.
- **Each such wait costs about 11 µs more** and ends about 25 µs later. Waits with a relative timeout and all other system calls cost nothing extra. Jetlag handles one call at a time, which limits a tree to roughly 300,000 of them per second.
- **setuid programs run without their privileges** (`sudo`, `ping` in some distributions), unless Jetlag has `CAP_SYS_ADMIN`: without it, the kernel accepts a filter only with `no_new_privs`. They already did under `jetlag run` without privilege, because they are traced.
- **A debugger cannot attach**: a process has one tracer.

Measured on Linux 7.3 with 32 cores and a load of about 15, one thread unless noted, per `clock_nanosleep(TIMER_ABSTIME)`:

| Wait | No Jetlag | `run`, Wall Clock only | `run --monotonic` |
|---|---|---|---|
| Deadline already past | 0.3 µs | 0.3 µs | 10.9 µs |
| 100 µs, lasts longer by | 50.8 µs | 52.3 µs | 77.4 µs |
| 1 ms, lasts longer by | 53.3 µs | 60.2 µs | 78.6 µs |
| Deadline already past, 16 threads | 0.5 µs | 0.7 µs | 50.2 µs |
| 1 ms, 16 threads, lasts longer by | 53.5 µs | 54.7 µs | 76.4 µs |

A run without a Monotonic Shift installs no filter and pays nothing. There, a deadline on `CLOCK_REALTIME` is not translated: the wait lasts longer by the Offset.

**Processes Jetlag did not start** (`pid:`, `tree:`, `cgroup:`, `k8s:`), and `jetlag run --no-follow`, do not get this, because Jetlag does not stay attached. `shift` with `--monotonic` or `--wake` warns about it on stderr and in `warnings`. `--wake` still ends the waits they are in.

### What is not covered

- `timerfd`, `setitimer` and `alarm`, `timer_create`, socket timeouts (`SO_RCVTIMEO`), `io_uring` timeouts and POSIX message queues run on real time. An absolute `timerfd` or `timer_create` deadline is too late by the Offset.
- A deadline the program computed earlier and still keeps. After a jump back it waits for the time to come round again: a Go timer, or a Python `queue.get(timeout=...)` that wakes up several times.
- A thread that reads the clock, is shifted, reads the clock again for another purpose and only then starts to wait for the first deadline. That deadline is taken to be on the new clock. Without a second read it is recognised.
- In a process Jetlag did not start, a thread that is between reading the clock and waiting at the moment of the shift.
- A wait that `--wake` shortened runs in the page Jetlag put into the process. Until it ends, a stack trace of that thread, and `pthread_cancel` of it, may fail. If `reset` comes meanwhile, those 4 KiB stay in the process.

## Why it is off by default

- A timer set before a forward shift fires at once; a timer set while shifted waits for the whole shift if the shift is taken away. Go's runtime timers (`time.Sleep`, `time.After`, tickers) do this, so a Go process that had a Monotonic Shift and is then reset can sleep for 30 days. **Restart such a process after a Reset.**
- Code comparing `CLOCK_MONOTONIC` with `CLOCK_REALTIME` sees a stable difference only while both are shifted by the same amount.
- Node aborts (`(now) >= (timer_base())`) when its monotonic clock goes back to before the process started. So do not take back a shift from a Node process that started under it.
- Runtimes that cache a start instant (`uptime`, `process.hrtime`) report the shift as elapsed time.

Use it when the behaviour under test (a Trial, a cache TTL, a token lifetime) is measured with a monotonic clock, in programs you can restart. Leave it off for databases and anything with long-lived timers.

The changes are carried in the `slopkit/epochd` fork: [`upstream/epochd-monotonic-shift.md`](upstream/epochd-monotonic-shift.md) and [`upstream/epochd-waits.md`](upstream/epochd-waits.md). Why waits work this way: [ADR](adr/2027-01-02-translate-deadlines-adr.md).
