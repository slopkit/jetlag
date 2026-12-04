# ADR: Carry our epochd changes as patches against the pinned version

**Status:** Superseded by [2026-12-03](2026-12-03-fork-epochd-adr.md)  
**Date:** 2026-12-02  
**Deciders:** SlopKit maintainers  

## Context

The [wrap ADR](2026-12-01-wrap-epochd-adr.md) says Jetlag depends on epochd and contributes the missing pieces upstream. Three of them are on the critical path: a Monotonic Shift, a Reset that uninstalls, and following the processes a command starts. We may not contact upstream (no issues, no pull requests) until a human decides to, so the changes must live in our repository and Jetlag must use them now. epochd is a Go module (`github.com/bkaznowski/epochd v0.8.1`) that Jetlag imports as a library; the trampoline is a C blob embedded as `trampoline.bin`, so one change touches C, a generated offsets file and Go.

## Decision

Keep the changes as `git format-patch` files in `patches/epochd/`, applied in order to the pinned module version. `scripts/epochd.sh` copies the module from the Go module cache into `third_party/epochd` (git-ignored), applies the patches and stamps the result with a hash of the version and the patches. `go.mod` has `replace github.com/bkaznowski/epochd => ./third_party/epochd`. The dev shell runs the script on entry; the stack script `scripts/serve-for-stack.sh` runs it too, from a writable copy when the source tree is a read-only Nix store path. Bumping epochd means changing the version in `go.mod` and making the patches apply again (the script says which one fails).

Each patch is written as an upstream pull request: one concern, with tests, and a draft title and description in `docs/upstream/` for a human to submit. The patch that changes the trampoline carries the rebuilt blob; `patches/epochd/rebuild-trampoline.sh` rebuilds it without Docker, and upstream's own `build.sh` should be used for the pull request.

## Alternatives considered

- **Vendor a fork directory in git.** `go test ./...` would work on a fresh clone with no setup, but 1.3 MB of someone else's code (generated protobuf, a binary blob) sits in our history, and the difference from upstream is only visible by diffing. Patches show exactly what we would send.
- **A fork repository and a `replace` to it.** Needs a new repository and credentials, and still has to be rebased by hand.
- **Reimplement in Jetlag.** The trampoline, vDSO patching and ptrace handling are what epochd is for.
- **Wait for upstream.** Hunt's end-to-end Scenario cannot be wrong about timers or launchers in the meantime.

## Consequences

- A fresh checkout does not build until `scripts/epochd.sh` has run (the dev shell does it; the first run needs network to fetch the module).
- Jetlag depends on API that epochd does not have yet: `inject.State`, `Inject`, `Handle.SetState`, `Reset` and `Follower`. If upstream takes different shapes, `internal/clock` is the only place that adapts.
- The Monotonic Shift is a known sharp tool and stays opt-in (see [monotonic.md](../monotonic.md)).
- Following children keeps ptrace attached for the life of the command. It cannot coexist with Jetlag's own injection of the same process, so a Reset of a followed tree ends the following; a later shift injects only the processes that exist then.
