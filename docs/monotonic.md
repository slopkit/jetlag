# Monotonic Shift

A Clock Shift moves the Wall Clock. Many programs time things with a monotonic clock instead (`CLOCK_MONOTONIC`, `CLOCK_BOOTTIME`, Go's `time.Since`, Rust's `Instant`, Node's `performance.now`), so a Trial that is "30 days" by `Instant` does not end when the Wall Clock moves 30 days. A **Monotonic Shift** moves those clocks by the same Offset.

```sh
jetlag shift --target tree:4242 --offset 30d --monotonic
jetlag run --offset 30d --monotonic -- ./my-server
curl -X POST http://127.0.0.1:7420/v1/shift -d '{"target":"child","offset":"30d","monotonic":true}'
```

`status` shows `advancing+mono`. `advance`, `freeze` and `unfreeze` keep the option; a later `shift` without `--monotonic` ends it; `reset` ends it with everything else.

## What moves

`CLOCK_MONOTONIC`, `CLOCK_MONOTONIC_RAW`, `CLOCK_MONOTONIC_COARSE` and `CLOCK_BOOTTIME`, read through the vDSO (which is what the Go, Rust and C runtimes do). `CLOCK_TAI` and the process and thread CPU clocks do not move. Absolute-deadline waits in the kernel (`futex`, `timerfd`, `clock_nanosleep(TIMER_ABSTIME)`, `epoll_wait` timeouts) run on real time, as they do without a Monotonic Shift.

A **Freeze** stops the Wall Clock only. The monotonic clocks keep running at the real rate, shifted by the whole seconds the clock was ahead when it froze: freezing them would hang every timeout in the program.

## Why it is off by default

- A timer set before a forward shift fires at once; a timer set while shifted waits for the whole shift if the shift is taken away. Go's runtime timers (`time.Sleep`, `time.After`, tickers) do this, so a Go process that had a Monotonic Shift and is then reset can sleep for 30 days. **Restart such a process after a Reset.**
- Code comparing `CLOCK_MONOTONIC` with `CLOCK_REALTIME` sees a stable difference only while both are shifted by the same amount.
- Runtimes that cache a start instant (`uptime`, `process.hrtime`) report the shift as elapsed time.

Use it when the behaviour under test (a Trial, a cache TTL, a token lifetime) is measured with a monotonic clock, in programs you can restart. Leave it off for databases and anything with long-lived timers.

The change is carried in the `slopkit/epochd` fork: [`upstream/epochd-monotonic-shift.md`](upstream/epochd-monotonic-shift.md).
