# ADR: The Jetlag API is loopback-only unless it has a token

**Status:** Accepted  
**Date:** 2026-12-01  
**Deciders:** SlopKit maintainers  

## Context

Whoever can call the API can change the clock of every process the server may inject into. Browsers can send requests to `127.0.0.1` from any web page, and DNS rebinding can turn that into reads of the response.

## Decision

- `jetlag serve` listens on `127.0.0.1:7420` by default.
- Without a token, it answers only requests whose `Host` is `localhost`, `127.0.0.1` or `[::1]`, and `POST` bodies must be `application/json` (no CORS preflight shortcut).
- With a token (`--token-file`, `JETLAG_TOKEN_FILE` or `JETLAG_TOKEN`), every request except `GET /healthz` must send `Authorization: Bearer <token>`. The token is compared in constant time.
- A non-loopback `--listen` is refused unless a token is set or `--allow-unauthenticated` is passed.
- There is no `--token` flag, because process arguments are visible to every user.
- The API is plain HTTP. TLS, if wanted, comes from a proxy. Jetlag is for Controlled Environments.

## Alternatives considered

- **A Unix socket.** Better isolation, but Hunt and the browser tooling talk HTTP and the stack profile already assigns ports.
- **mTLS.** Too heavy for a development tool.

## Consequences

- Any local user can call a token-less server. Use a token (or a unix user per stack) on shared machines.
- The wire format is versioned in the path (`/v1`) and documented in [`docs/api.md`](../api.md).
