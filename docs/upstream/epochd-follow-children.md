# Draft upstream PR: `inject.Follower`, following forks and exec as a library

Commit `inject: Follower keeps a command and its descendants on the fake clock` on the [`slopkit` branch of slopkit/epochd](https://gitlab.techtailors.net/slopkit/epochd/-/commits/slopkit), on top of `v0.8.1`, and it needs the Monotonic Shift commit (`inject.State`). Not submitted.

## Title

`inject: Follower keeps a command and its descendants on the fake clock (fork and exec, no sweep)`

## Description

`faketimectl run --track` follows forks and re-injects after exec, but the watch loop is in `package main`, so a program that embeds epochd (a test runner, a launcher, Jetlag) cannot use it. This moves the idea into `pkg/inject` as `Follower`, driven by ptrace events only:

- `Follow(cmd, state)` starts the command with its clock set before it runs any instruction and keeps `PTRACE_O_TRACEFORK|VFORK|EXEC` armed on the whole tree.
- A fork child copies the parent's trampoline; it is registered, and given the parent's current state, before it first runs. A child that reports its first stop before its parent reports the fork is handled (the old loop would re-deliver its `SIGSTOP`).
- After exec the new address space has no hooks; the program is injected again with the state the process had before it runs.
- `Set(pid, state)` changes one process (every process has its own copy of the state), so a caller changes the tree by calling it for each of `Pids()`. Children forked afterwards inherit it; an exec keeps it.
- `Wait` returns the root's exit status (the tracer reaps it, so `exec.Cmd.Wait` would fail with `ECHILD`), or says it did not reap it after `Stop`, so the owner waits as usual.
- `Stop` detaches and leaves the hooks; `Reset` stops, then uninstalls the whole tree (ptrace cannot be attached twice, so uninstalling a traced process has to follow a detach).

Tests: exec'd child (a `vfork`+`exec` of the test binary) is on the clock from its first line and takes `Set` including a Monotonic Shift; a plain `fork` child (Python) follows, takes its own `Set`, and `Reset` takes the hooks out of the whole tree; exit status; `Stop` leaves the root to `cmd.Wait`. The tests pass 15 times in a row and under `-race`.

Follow-ups, deliberately left out to keep this reviewable: moving `faketimectl run --track` onto `Follower` (and allowing `--monotonic` with `--track`), and following threads' `clone` children with `CLONE_PARENT`. It does not follow processes that are started by a process outside the tree (that is what the agent's `/proc` sweep is for).
