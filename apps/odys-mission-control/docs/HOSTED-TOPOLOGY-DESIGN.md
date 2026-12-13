# Hosted topology: design note (BLOCKED, D-7)

**Status: BLOCKED pending a separate hosted-topology assessment (decision D-7). Nothing in this note is implemented,
accepted or authorized. Both servers serve a `SEALED_EXPORT` on loopback only (`--allow-non-loopback` is refused in
release mode), and no hosted production-security acceptance exists or is claimed.**

This note records what a hosted deployment would have to establish before any ODYS server is reachable beyond
loopback, so that the assessment starts from the engineering facts rather than from the code.

## What exists today

- Each server answers exactly one `Host`: its listener origin, or `--external-origin` (which `--allow-non-loopback`
  requires) for a synthetic bundle; in release mode the deployment's own `origins.brain` / `origins.evaluator`
  (`RELEASE-PROTOCOL.md`). `X-Forwarded-*` and `Forwarded` are never read. Any other `Host` is a constant 421.
- The two servers never share a credential host: `release.Origins.Check` in release mode, `--peer-origin` with
  `httpx.DistinctCredentialHosts` otherwise (H-2 B-1), `scripts/dev.sh` by resolved address set.
- The Brain-safe server refuses any request carrying a session cookie (any spelling of the `Cookie` header), an
  `Authorization` or a `Proxy-Authorization` header (400 `credential_not_accepted`). `OPTIONS *` reaches the handler
  chain and is refused (405). Non-canonical `Host` spellings (half brackets, trailing dot, non-canonical ports) are
  refused.
- The evaluator session cookie is `HttpOnly`, `SameSite=Strict`, `Path=/`, host-only; `--cookie-secure` (implied by
  `--allow-non-loopback` and by an `https` external origin) selects the `Secure`, `__Host-` prefixed cookie.
- Sessions: every restart revokes earlier sessions unless a root-owned witness vouches for an unchanged, cleanly
  stopped revocation store (`SECURITY-MODEL.md`, "Sessions").
- **A local TLS front exists (N-5, D37), and it is not this assessment.** `cmd/odys-local-tls-proxy` terminates TLS on
  a loopback port with a disposable `.test` authority for an analyst's own browser (`REPLAY-RUNBOOK.md` §3a). It
  settles items 2, 3, 4 and 6 below *for loopback* (one hostname per backend, `Host` preserved, forwarding headers
  stripped and none added, no cookie joining, Brain refusals passed through, upgrades refused) and nothing else: no
  interface beyond loopback, no real certificate authority, no HSTS, no IAP, and the per-client limit degrades to one
  bucket (item 7). Every item of this list remains open for a hosted deployment.

## What a hosted deployment would have to decide and prove (the assessment's scope)

1. **TLS termination and the reverse proxy.** Where TLS ends, who holds the certificate, and that the proxy forwards
   only to the loopback listener of the intended server. The servers do not speak TLS; an `https` `--external-origin`
   is a statement about the proxy, not about the connection the server sees. The assessment must show that no plain
   path to either listener exists from outside the host.
2. **Separate hostnames.** `brain.<domain>` and `eval.<domain>` (or equivalents) with distinct credential hosts; the
   Brain-safe server must never be routable under the evaluator's hostname, and the proxy must send each hostname to
   exactly one backend. The deployment pin names both origins; the servers refuse any other `Host`.
3. **Forwarded headers.** The servers ignore them by design; the proxy must not rely on them either for routing to a
   backend, and must strip incoming `X-Forwarded-*`/`Forwarded` from clients so logs are not polluted.
4. **Cookie joining and credential stripping at the proxy.** The proxy must not join cookie scopes (no shared parent
   domain cookie for both hostnames), must not add `Authorization` (IAP-style identity headers are not read; a
   bare identity header is never trusted, `SECURITY-MODEL.md`), and must pass the Brain-safe server's 400 refusals
   through unchanged so a misrouted credential is visible.
5. **IAP / OIDC.** If an identity-aware proxy fronts the evaluator, the server-side verification of its signed
   assertion (signature, audience, expiry) has to be designed; today the only evaluator authentication is the minted
   session. This is new code, not a configuration.
6. **WebSocket and upgrade paths.** Neither server upgrades connections; the proxy must refuse `Upgrade` to the
   backends rather than tunnel.
7. **Request limits and timeouts.** The servers' limits (`httpx.Limits`) assume one client identity per connection
   source; behind a proxy every request shares the proxy's address, so the per-client rate limit degrades to a global
   one. The assessment must decide where per-user limiting lives.
8. **Operations.** Session witness and `--reset-sessions` procedures under a service manager (`ExecStopPost` writing
   the witness as root), log handling, and the SIGHUP re-verification path for release rotation.

## Non-claims

- No hosted reverse proxy configuration, production TLS material, IAP integration or hosted test exists in this
  repository. The local TLS front is a loopback tool with disposable test certificates created outside the repository.
- Nothing above makes a hosted deployment acceptable; it lists what the separate assessment has to establish.
