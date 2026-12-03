# Draft upstream PR: `faketimectl reset` uninstalls the hooks

Commit `inject, faketimectl: Reset uninstalls the hooks` on the [`slopkit` branch of slopkit/epochd](https://gitlab.techtailors.net/slopkit/epochd/-/commits/slopkit), on top of `v0.8.1`. Not submitted.

## Title

`inject, faketimectl: Reset really ends a shift (uninstall) and the README says so`

## Description

`Handle.Uninstall`, `inject.Adopt` and the agent's `Release` RPC exist in `v0.8.1`, but the one-shot path does not use them: `faketimectl reset --pid` re-injects `time.Now()`, which leaves the trampoline page and the vDSO patch in the process for good (every `CLOCK_REALTIME` read then costs a system call), and the README still lists "No teardown in v1" under known limitations.

- `inject.Reset(pid)` adopts the process and uninstalls it. It returns whether anything was installed, and a process that was never injected, or has gone, is not an error, so it is safe to call twice.
- `faketimectl reset` uses it. `--keep-hooks` keeps the old behaviour for anyone who relied on it.
- The README's "No teardown" limitation is replaced with a description of `Reset`/`Uninstall`.

Tests: `inject.Reset` on a busy multi-threaded child (never injected, injected then reset with the vDSO bytes checked to be pristine, reset twice, missing pid) and `faketimectl reset` end to end.

Not in this PR: the agent's `Reset` RPC still sets real time and keeps the handle (its `Release` RPC uninstalls), which looks deliberate, so the controller/agent API is untouched.
