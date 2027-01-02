# ADR: Use our own epochd fork, `slopkit/epochd`

**Status:** Accepted  
**Date:** 2026-12-03  
**Deciders:** SlopKit maintainers  
**Supersedes:** [2026-12-02](2026-12-02-patch-epochd-adr.md)  

## Context

The [patch ADR](2026-12-02-patch-epochd-adr.md) carried our three epochd changes as `format-patch` files applied by `scripts/epochd.sh` to a copy of the module in the Go module cache. That works in the dev shell, but it is awkward everywhere else: a Nix build has to run the script inside the sandbox (no network, no module cache) and keep a stamp, Rig has to build Jetlag from a checkout that cannot compile before a script has run, and changing epochd means editing patch files by hand. We still may not contact upstream until a human decides to. The user decided: create our own fork for now and use it.

## Decision

`slopkit/epochd` (internal GitLab project) is a fork of `github.com/bkaznowski/epochd`. `main` and the upstream tags mirror upstream; the branch `slopkit` is `v0.8.1` plus the three changes as separate commits, and the tag `v0.8.1-slopkit.1` marks its head (later tags add to it; `nix/epochd.json` has the current one). Its `SLOPKIT.md` says what it changes and that it exists until upstream takes the changes. The module path does not change.

Jetlag pins the fork by tag and commit in [`nix/epochd.json`](../../nix/epochd.json) and keeps `replace github.com/bkaznowski/epochd => ./third_party/epochd` in `go.mod`:

- **Dev shell:** `scripts/epochd.sh` clones the pin into `third_party/epochd` as a real git checkout, so a change to the fork is made, committed and pushed from there. It never overwrites uncommitted work or a checkout that is ahead of the pin.
- **Nix:** `nix/package.nix` (callPackage-able, used by `flake.nix` and by Rig) fetches the pin with `builtins.fetchGit` (tag and `rev`, so it is pure) and copies it to `third_party/epochd` in the build's source. `epochdSrc` can be passed instead.
- **Other builds:** `deploy/Dockerfile` runs `scripts/epochd.sh`; `EPOCHD_URL` points at another repository, and the build secret `epochd_token` carries a token (never a token URL: it shows in `ps` and in the image history).

Bumping the fork means tagging the `slopkit` branch and changing `tag` and `rev` in `nix/epochd.json`. When upstream takes the changes, Jetlag goes back to a plain `require` and the fork is archived. `scripts/rebuild-trampoline.sh` (moved out of `patches/`) rebuilds the trampoline blob in a checkout of the fork.

## Alternatives considered

- **A Go `replace` straight to the fork (`replace ... => gitlab.techtailors.net/slopkit/epochd`).** Needs `GOPRIVATE`, `GONOSUMDB` and git credentials in every Go invocation, and a pseudo-version pinned in `go.mod`; the Nix build would need network for the module download. The local replace works the same offline and with credentials only at checkout time.
- **A flake input for the fork.** Locks it nicely, but callPackage consumers (Rig) do not evaluate Jetlag's flake, so the pin would live in two places. One JSON file serves the script and Nix.
- **Keep the patches.** See the context above.

## Consequences

- Fetching the fork needs git credentials for the internal GitLab (dev shell, Nix evaluation, CI). CI jobs rewrite the host URL with the job token, and the fork's job token allowlist names Jetlag and Rig.
- Jetlag still depends on API upstream does not have (`inject.State`, `Inject`, `Handle.SetState`, `Reset`, `Follower`); `internal/clock` is the only place that adapts if upstream takes different shapes.
- The fork must be rebased onto new upstream releases by hand (see its `SLOPKIT.md`).
- The upstream drafts in `docs/upstream/` stay here; nothing has been sent to the epochd project.
