# ODYS security model

## Separation of the Brain and evaluator planes

| Layer | Mechanism | Proof |
|---|---|---|
| Classification | `CLASSIFICATION.json` is default-deny. At most two sources, the archive members `brain/brainview.json` (required) and, for a dual-cadence archive, `brain/brainview-5s.json`, are BRAIN-class: each BRAIN rule must name one distinct exact member of the arena member table's BRAIN class (`classify.BrainMembers`). The raw 5 s record `observation/brain-metrics-5s.json` is EVAL. Everything else is EVAL, CONTAINER or EXCLUDED, and an unmatched path is refused. See "Dual-cadence delta" below. | `internal/classify` tests (`TestBrainRuleInvariant`, `TestBrainMembersAreArenaBrainClass`) |
| Partitions | `brain/` and `evaluator/` are separate trees with separate seals. `brain/` holds no archive digest, case, slot, seed or world identifier. `BUNDLE.json`, which binds the seals and the bundle kind, must name each key exactly once with its exact spelling, `partitions` included, so a duplicate or case-variant key cannot relabel it. | bundle tests (`TestDescriptorKeysAreUnambiguous`); `TestRefusals`; `TestAmbiguousDescriptorRefused`; canary crawl |
| Processes | `odys-brain-server` imports neither evaluator code nor session code nor process execution, and holds no key. | `TestBrainServerImportBoundary` (`go list -deps`) |
| Filesystem | `os.Root` confines every read. A `SEALED_EXPORT` bundle always forces the OS trust-model checks before any content is read; no flag disables them, and `--require-os-isolation` extends the Brain check to synthetic bundles. See "OS trust model" below. `scripts/isolate-bundle.sh` applies the ownership and modes. | `internal/server` custody tests (fabricated account databases, real chown); `TestIsolationSelfTest`, `TestSealedExportForcesIsolation`; `scripts/isolation-test.sh` (real uid separation, 36 checks, synthetic fixtures and one disposable account) |
| Serialization | Brain DTOs are closed structs with no `any`, map or raw JSON. Every response conforms to `api/openapi.yaml` with closed objects. | `TestBrainDTOsAreClosed`; conformance tests |
| Side channels | Brain time is window-relative, and every episode in a bundle has the same window (a dual-cadence FACTORY_V2_EPISODE bundle holds one episode at two cadences: both projections share the duration, and the manifest's `episode_5s` names the BRAIN_5S one). The index is sorted by id only. Unknown and unexported episodes get the same 404. Panel availability depends on role, never on episode. | brainplane `Open`; e2e |
| Cache | Separate processes share no cache. Query keys are scoped by server kind and bundle. Evaluator responses are `no-store, private`. | code review |
| Source authority | A source without synthetic signatures becomes `SEALED_EXPORT` only under an Ed25519-signed operator approval verified against an operator trust anchor held outside the evidence, output and repository. The approval binds the case, root authorization, records, stage seals, archives, destination, classification and oracle revision. TEST keys never authorize. The evaluator server re-verifies the copied approval. A verified approval is an attestation, not proof that evidence is genuine. | `internal/approval`, `internal/export` approval and `decideKind` tests, `cmd/odys-approve` tests |
| Export | `odys-export` reads only an isolated copy scoped by `ODYS-EVIDENCE-ROOT.json` (which authorizes nothing by itself), refuses symlinks, unclassified paths and overlapping outputs, decides the bundle kind from provenance only, and scans the Brain partition for each episode's truth tokens before sealing (`docs/EXPORT.md`). | `internal/export` tests |
| Canary | Truth tokens are planted only in the evaluator partition. They must never appear in Brain API responses, DOM, storage or code assets, in any spelling. | `TestCanaryLeakCrawl` (Go); `leakage.spec.ts` (Chromium) |

## OS trust model (G3, `internal/server/custody.go`)

Enforcement uses a **numeric policy** (`--isolation-policy
owner=0,brain-uid=N,eval-uid=N,brainread-gid=N,eval-gid=N`). Without the
flag the policy is resolved once from the accounts `isolate-bundle.sh`
creates (`odys-brain` in `odys-brainread`; `odys-eval` with primary group
`odys-eval`, in `odys-brainread`; owner root) through the system account
database (`os/user`, NSS-backed in cgo builds). Names are never compared
during enforcement.

**Kernel credentials, not files.** Each server reads its own credentials
from `/proc/self/status`: real, effective, saved and filesystem uids must
all equal the policy uid (never 0), the four gids must agree, the effective
gid plus supplementary groups must contain the required groups and nothing
the policy does not allow, and the effective, permitted and ambient
capability sets must be empty (a non-root process with
`CAP_DAC_READ_SEARCH` could otherwise read anything). Group membership is
then checked in the system account database (the Brain account is never in
the evaluator group; the evaluator account holds both groups); the
`/etc/passwd`/`/etc/group` holder scan is an additional local check, not
the proof of access. The proof of denial is the kernel: `open`, `readdir`
and `stat` on `evaluator/` and every `--assert-unreadable` path must fail
with EACCES.

| Condition | Brain server | Evaluator server |
|---|---|---|
| Kernel credentials | all four uids = brain-uid; groups ⊆ {own primary, brainread-gid}, never eval-gid; no capabilities | all four uids = eval-uid; groups = {eval-gid, brainread-gid}; no capabilities |
| Account database | Brain account not in eval-gid; eval-gid held only by eval-uid; brainread-gid only by the two server uids | same |
| Bundle directory and every parent | owned by root or the trusted owner; not group- or other-writable unless root-owned and sticky | same |
| `BUNDLE.json` | regular, trusted owner, not group- or other-writable | same |
| `brain/**` | trusted owner, group `odys-brainread`, no group write, no access for others, no special bits, no symlinks | same |
| `evaluator/**` | `open`, `readdir` and `stat` must fail with EACCES (a missing file is not accepted) | trusted owner, group `odys-eval`, no group write, no access for others, no special bits, no symlinks |
| Session key | each `--assert-unreadable` path must fail with EACCES | regular, owned by the process uid, mode 0400/0600, parent not writable by others |

Any failed condition refuses startup. Tests never create or change host
accounts outside the disposable container: the Go tests use fabricated
account databases, and `isolation-test.sh` creates one temporary account
(`odys-t-intruder`) and one temporary group (`odys-t-stray`) that it removes
on exit. `isolation-test.sh` runs 36 real-uid checks, including ambient
`CAP_DAC_READ_SEARCH`, stray supplementary groups and numeric-policy
mismatches.

**Cleanup (G4 closure).** Every command the test runs under a test uid, and
every server, is started by `setsid`, which execs `setpriv`, which execs the
program, so each is the leader of its own process group; the group ids are
recorded (servers are checked to be group leaders). On EXIT, INT, TERM and
HUP, cleanup sends TERM, then KILL, to every recorded group, never to its
own; also signals any process whose argv references the run's unique
`mktemp` work directory; reaps its direct children; and fails the run if
any process remains in a recorded group or references the directory. The
disposable names (`odys-t-intruder`, `odys-t-stray`) must not exist
beforehand: a collision is refused, and cleanup removes only the account
and group this run created. `scripts/isolation-cleanup-test.sh` (a gate step)
proves it: it starts the test with a hook that leaves one live Brain server
running as `odys-brain` in its own group, ends it by INT, TERM or HUP sent
to the script's PID alone (its children get nothing), or by a normal exit,
and asserts each time that the server's group is empty, no process
references the work directory, the directory is gone and the disposable
accounts do not exist; finally, with a pre-existing `odys-t-stray` group, it
asserts the test refuses and leaves that group in place. This was prompted by a disposable Brain server found
still running after an earlier isolation run during G4.5. The previous
cleanup trapped EXIT only and killed the recorded background PIDs, which can
be the launching subshell rather than the server.

## Authentication

- **Brain server.** No authentication on loopback. It holds only Brain-safe data.
- **Evaluator server.** Every `/api/v1` route except `/meta` and `/auth` requires an evaluator session:
  - The session is an HMAC-SHA256-signed token, at most 8 h, minted offline with `odys-eval-server mint-session` from a
    key file of mode 0400/0600 kept outside the repository. Each token names its key (`kid`).
  - **Rotation:** start with the new `--key-file` and the old one as `--previous-key-file` (verify only) until the old
    sessions expire; dropping the previous key ends them all. **Revocation:** sign-out revokes the token server-side
    until it expires (a copied cookie stops working); `--sessions-not-before <RFC3339>` revokes every earlier session.
  - **Every start revokes every earlier session (the restart cutoff; D-5).** Session cutoffs compare at
    millisecond precision (`iat_ms` in every token, consistent with `iat`): a session issued at or before a cutoff
    is refused, even within the same second (`TestMillisecondCutoff`). A restart therefore signs everyone out; the
    store never extends a session's validity, so no deleted, emptied, swapped, truncated, edited or rolled-back
    store and no clock rollback can revive a signed-out or pre-restart session.
    - **Without `--revocation-file`** the cutoff is this process's start.
    - **With `--revocation-file`** (0600, owner-only, outside the bundle; `odys.revocation-store.v1`) the store
      carries the revocations and cutoffs of a run durably: an append-only, fsynced log whose first record is a
      genesis (random `store_id`) and whose every record is bound to the store and to its predecessor by an HMAC
      under a key derived from the session key (`HKDF`, salt `store_id`), so a deleted or reordered line, a record
      written under an unknown key, a store of another id or a legacy (unbound) store is refused. A missing, empty
      or unbound store refuses startup unless `--reset-sessions`, which creates a fresh store with a cutoff at now.
      Every cutoff (start, `--sessions-not-before`, crash, dirty run) is written and fsynced before the server
      listens; a cutoff that cannot be written refuses startup, and a sign-out that cannot be written is answered
      503 and taints the run (no clean-shutdown record).
    - **Continuity only under a witness.** Sessions survive a restart only with `--session-witness <file>`: a
      root-owned (never the evaluator account), group/other-unwritable `odys.session-witness.v1` record written by
      `odys-eval-server witness --revocation-file <store> --out <file>` as root after a clean stop, holding the
      store's id and the digest of its complete content. On start the store must end in a clean shutdown and match
      the witness byte for byte, and the store's change time must not be later than the witness's (no unprivileged
      account can set a change time back), so a store truncated back to the witnessed bytes after a later run is not
      continued either; the witness's directory must be root-owned and unwritable by others. Otherwise the restart
      cutoff applies and the reason is logged (`CutoffReason`). **What the witness does and does not defend.** The
      store's MAC key derives from the session key the evaluator process holds, so the chain and the witness defend
      against every actor who cannot write the store (other accounts, a rolled-back backup, a swapped file); they do
      not defend against the evaluator account itself, which can author a well-formed store before root witnesses it.
      That account already holds the session key and can mint any session, so the store never has to defend against
      a stronger adversary than the key does. A rollback of both the store and a matching witness needs root.
    - **Rotation window.** A previous key (`--previous-key-file`) vouches only for sessions issued before the
      rotation instant (recorded durably in the store, or this process's start without one) and only for one
      session lifetime (`MaxTTL`, 8 h) after it; a token the old key signs after the rotation is refused. A rotation
      record that cannot be written refuses startup. Without a revocation store a restart cuts every session off, so
      a rotation that keeps the old key's sessions alive needs a store and a witness. Expired revocations are pruned by
      the earlier of the wall clock and the process's own elapsed time, so a forward clock step followed by a
      correction does not revive a signed-out session; the on-disk record is unaffected either way. This is the
      disclosed item **N-3** (review label): clock-forward pruning bounded by the process's elapsed time within a run,
      and across runs continuity only under the optional root-owned witness; no further change is planned unless a
      reproducible issue is shown.
    - **Proof:** `TestDeletedEmptiedOrSwappedStoreCutsOff`, `TestRolledBackStoreCutsOff`,
      `TestDeletedRecordBreaksTheChain`, `TestLegacyStoreRefused`, `TestNotBeforeIsPersisted`,
      `TestSecondRestartAfterCrashKeepsCutoff`, `TestWitnessCustody`, `TestPreviousKeyWindow`,
      `TestCompactionKeepsTheBoundChain`, `TestCutoffPersistenceFailureIsAnError`, `TestClockRollbackDoesNotRevive`
      (`internal/authz`); `TestSignOutSurvivesRestartWithStore` and the lifecycle tests on the real binary.
    - **Durable sign-out:** a sign-out answers 204 only after its revocation is fsynced. If it cannot be persisted
      the answer is **503 `revocation_not_persisted`**, every earlier session is revoked in the running process, and
      that run never writes `clean_shutdown_ms`, so the next start revokes them too
      (`TestUnpersistedSignOutFailsAndStaysRevoked`: a real server process with a file-size limit forcing EFBIG,
      then a restart on the recovered store). `SIGXFSZ` is ignored so the limit is an error, not a crash.
    - **Clean shutdown only after a complete drain:** on SIGTERM/SIGINT the server drains in-flight requests (10 s).
      Only a drain that completes writes `clean_shutdown_ms`. A drain that times out, and any end of serving that
      was not asked for, closes the store uncleanly: no clean record, so the next start revokes every earlier
      session. `Revoke` and the store's close share one lock. A sign-out that reaches `Revoke` after the close is
      refused (503, the session revoked in memory), never reported durable (`TestDrainTimeoutIsUnclean`,
      `TestUnexpectedServeExitIsUnclean`, `TestCleanDrainRestart`, `TestSignOutAfterCloseIsRefused`,
      `TestRevokeRacingClose`, `TestRevokeAfterCloseFailsClosed`).
    - **Single writer:** one process owns a store at a time (exclusive `flock` on `<store>.lock`); a second server is
      refused (`TestDurableSignOutAcrossProcesses`, which also covers SIGTERM and SIGKILL restarts).
    - **Bounded:** the revocation set is bounded; when full, or when a write fails, every earlier session is revoked
      instead (fail closed).
  - **Origin policy:** origins are compared exactly as `scheme://host:effective-port` (80/443 defaults, lower-case
    host, IPv6 in brackets; trailing dots, non-canonical ports and paths refused). Loopback deployments expect this
    connection's own origin (`https` only on a TLS connection, plus `Host`). A reverse-proxy deployment
    must configure `--external-origin scheme://host[:port]` (required with `--allow-non-loopback`; HTTPS implies the
    Secure `__Host-` cookie) and `Origin` must equal it exactly. `X-Forwarded-*` headers are never consulted, for
    origin checks or rate limiting.
  - **Auth POSTs:** `Origin` must be present and match the origin policy, `Sec-Fetch-Site` (when sent) must be `same-origin`,
    the body must be `application/json` and at most 4 KiB. Failed sign-ins share a token bucket (burst 10, one per
    5 s); when it is empty every attempt gets 429 before any token is examined.
  - **Before sign-in** `/api/v1/meta` returns only the API version, server kind, the synthetic label and
    `authenticated: false`: no bundle identity or kind.
  - Expired, revoked, foreign-key, tampered and wrong-role tokens are refused (tested).
  - The `operator` role grants nothing in v1, and every `/api/v1/operator/*` route answers 501.
- **Future hosted deployment.** IAP or OIDC with server-side signature and audience verification. A bare identity
  header is never trusted.

## HTTP hardening

- **Methods.** GET and HEAD only, except the exact auth POSTs. Operator POSTs reach their 501. A GET or HEAD with a
  body is a 400.
- **Paths.** Traversal paths (`..`, encoded dots, NUL, over-long) get a constant 404.
- **Parameters.** Every query parameter is bounded and a bad value is a 400. Values are never silently clamped.
- **Status classes.** 400 `bad_request`/`bad_param`, 401 `unauthorized`, 403 `forbidden`/`forbidden_origin`,
  404 `not_found`, 405 `method_not_allowed`, 415 `unsupported_media_type`, 429 `rate_limited`, 501 (operator
  contract), 503 `resource_limit`/`timeout`. Every error body is constant and names no bundle, case or episode
  (`TestStatusMatrix`).
- **Bounds** (flags, defaults in brackets): per-client rate on `/api` (`--rate-limit` 100/s, `--rate-burst` 400; the
  client is the connection's remote address only: cookies are client-chosen and forwarded headers untrusted; the
  limiter tracks at most 4096 clients and refuses new ones while full), concurrent `/api` requests
  (`--max-in-flight` 64), per-request deadline (`--request-timeout` 15 s), every request body ≤ 4 KiB, every answer
  ≤ 32 MiB, checked before any header is written (a larger envelope becomes `UNAVAILABLE` with reason
  `RESOURCE_LIMIT`; a larger static asset is a 503 `resource_limit`; timed-out handlers are buffered, so no partial
  success is ever sent), and the process memory ceiling (`--memory-limit`, 2 GiB; see `EXPORT.md`).
- **CSP.** `default-src 'self'`; no inline script; fonts self-hosted and never inlined.
- **Headers.** `X-Frame-Options: DENY`, `nosniff`, `no-referrer`; `/api` answers are `no-store` (evaluator answers
  also `private`).
- **Binding.** A non-loopback bind is refused without `--allow-non-loopback`. ODYS is never exposed through a public
  preview URL.

## Local development state (`scripts/dev.sh`, H-3)

`dev.sh` keeps executables, generated bundles, the evaluator session key, logs and pid files together, so that
directory is a trust boundary.

**The state directory.**
- It lives in a private, user-owned directory: `${XDG_STATE_HOME:-$HOME/.local/state}/odys-dev`, or `$ODYS_STATE`.
  It is never a predictable shared path; the earlier default was `${TMPDIR:-/tmp}/odys-dev`.
- Every command validates it first (`validate_state`), before any binary runs, any key is read, any process is
  signalled or any file is written:
  - the path is absolute and outside the repository;
  - every ancestor on the physical path is owned by root or the caller and not writable by group or others, unless it
    is root-owned and sticky;
  - the directory is created 0700 when missing, and otherwise must be the caller's own real directory with no group or
    other access;
  - every entry below it is a regular file or directory, not a symlink, owned by the caller and not writable by group
    or others;
  - the session key, pid files and logs are not readable by group or others either.
- What was just built or generated is validated again before it runs.
- Nothing is ever repaired or adopted: a violation is a refusal.
- The script runs under `umask 077` and needs no root.

**Stopping servers.** `down` signals a pid only when it names a live process owned by the caller whose executable is
this state's `odys-*-server`. A pid file for a process that no longer exists is removed; one naming any other live
process is refused and left in place.

**Proof.** `scripts/dev-state-test.sh`, a gate step, runs `dev.sh` as a disposable non-root account next to a
disposable intruder that shares a sticky world-writable directory.
- **Against the previous `dev.sh`** it reproduces three exploits: a planted binary runs as the victim on `token`, a
  planted pid file makes `down` kill an unrelated victim process, and a planted log symlink makes `up` overwrite a
  victim file.
- **Against the current `dev.sh`** it shows that these states and further hostile states are refused, with nothing
  run, signalled or changed: a symlinked state, a 0755 state (not repaired), a writable ancestor, symlinks, foreign or
  special entries, a readable key, and an unrelated pid.
- **The legitimate non-root path** works: `up`, `token`, evaluator sign-in, `down`, and a second `up` and `down`.

## Credential isolation between the servers (H-2)

Browsers scope a host-only cookie by host, not by port. Two servers on one host therefore share the evaluator's
session cookie: before H-2 the Brain-safe server received it on every request.

- **Distinct host identities.** The Brain-safe server listens on `127.0.0.1:8740` and the evaluator on its own
  loopback address, `127.0.0.2:8741` (the defaults of the binaries, `scripts/dev.sh` and the e2e suite; `[::1]` on
  macOS). The evaluator's cookie host cannot reach the Brain listener at all: the connection is refused. `dev.sh`
  refuses to start the two on one host.
- **Host allowlist.** Each server answers exactly one origin: its listener address, or `--external-origin` behind a
  proxy (now accepted, and required with `--allow-non-loopback`, by both servers).
  - `httpx.HostGuard` is the outermost handler of either server serving a synthetic bundle; in release mode the
    release gate wraps it on both servers (RELEASE-PROTOCOL.md). Any other `Host` gets a constant
    `421 misdirected_host` with the security headers, before any static file, API route, authentication, error page
    or redirect.
  - `localhost` and other aliases are never added implicitly. They would rejoin the two cookie scopes or admit a DNS
    rebinding name.
  - `X-Forwarded-Host` and `Forwarded` are never read. There is no allow-all policy.
- **Brain-side refusal.** The Brain-safe server refuses (400 `credential_not_accepted`) any request whose raw
  `Cookie` header(s) mention `odys_session` or `__Host-odys_session` in any case (a case variant, a second header or
  a malformed pair included), and any request carrying `Authorization` or `Proxy-Authorization`. It never reads or
  logs a value; the cookie names are pinned to `authz` by a test.
- **Both servers know both origins.** `--peer-origin` (the other server's origin; defaults: the evaluator at
  `http://127.0.0.2:8741` for the Brain, the Brain at `http://127.0.0.1:8740` for the evaluator) must not share this
  server's credential host, ports ignored (`httpx.DistinctCredentialHosts`); in release mode the deployment's
  origins are used and an explicit `--peer-origin` must equal the deployment's. `scripts/dev.sh` compares the two
  hosts by resolved address set, not by spelling, and stops both servers when either fails to come up.
- **Request surface.** `OPTIONS *` is not answered by `net/http`'s built-in handler: it reaches the chain and is
  refused (405). A `Host` with half brackets, brackets around a name or an IPv4 literal is refused.
- **Vite dev proxy.** It targets the Brain-safe server only, rewrites `Host` to it, strips `Cookie`, `Authorization`
  and `Proxy-Authorization` in an incoming middleware (before any proxy path, `Expect: 100-continue` included) and
  again in the `proxyReq` hook, and reflects no foreign origin (`cors: false`). The evaluator UI is exercised through
  `dev.sh`, never through Vite.
- **Local TLS front (N-5; D37).** The signed deployment pins `https` origins while the servers listen over plain HTTP
  on loopback, so a browser reaches a `SEALED_EXPORT` only through `odys-local-tls-proxy` (`internal/localtls`): a
  loopback-only TLS 1.3 terminator with a one-shot disposable authority constrained to `.test` (its key is never
  written), one certificate and one backend per hostname, each leaf verified at load to chain cryptographically to the
  exact `ca.pem` of its directory (an issuer name alone proves nothing), the browser's `Host` passed through unchanged
  (each backend still answers its own pinned `https` origin only), a `Host` that is not the connection's own name at
  the pinned port refused by the front (the port-free and `:443` spellings and any foreign port included; constant 421
  with `"via":"odys-local-tls-proxy"`; the port-free form is accepted only when the front listens on 443), upgrades
  refused, every forwarding header dropped and none added, no HSTS, responses unchanged (the Brain's 400 and the
  gate's 503 pass through). Both servers are started with `--external-origin` equal to their own pinned origin and
  `--peer-origin` equal to the other's; in release mode `evalserve.Prepared.Handler` applies the verified deployment's
  `https` evaluator origin to the auth-POST `Origin` policy and switches the keyring to the `Secure` `__Host-` cookie
  itself, whatever the flags carried, so omitting a flag can never admit a plain-http `Origin` or mint a non-Secure
  cookie (CC-4). **Same site, two origins:** `brain.odys.test` and `eval.odys.test` share a site, so `SameSite=Strict`
  alone does not keep the evaluator's cookie off a Brain-origin request to the evaluator host; the isolation rests on
  the host-only cookie (never sent to the Brain host), the Brain application's `connect-src 'self'` (a Brain-origin
  page cannot even attempt a request to the evaluator host), the unreadability of cross-origin responses (no CORS
  reflection), the exact `Origin` and `Sec-Fetch-Site` `same-origin` requirement on auth POSTs, and the Brain's own
  credential refusal. The front does not close the loopback trust boundary: a local process can still send a forged
  `Host` to a plain backend, as before. Rate limiting keys on the connection's remote address, so every browser behind
  the front shares one bucket (the cost of trusting no forwarded header). At serve time the front checks its
  certificate directory's custody (a real 0700 directory owned by the account, no symlink) and reads every file without
  following a link (F-5); its backend transport adds no `Accept-Encoding` and decodes no body (F-6); a CA:TRUE
  certificate standing as a leaf is refused (F-7). In release mode the `Secure` enforcement lands on the keyring the
  evaluator opened under custody and on no other (F-10).
- **Session continuity witness (CC-CP8-1).** The witness a root operator writes after a clean stop lives in a separate
  root-owned directory (`/var/lib/odys/witness`, `root:odys-eval` 2750, files 0640) that the evaluator reads and never
  writes, never beneath the evaluator-owned store directory: `checkWitness` refuses a witness that is not root-owned,
  is writable by group or others, or sits in a directory that is not a root-owned directory unwritable by group and
  others, and applies the restart cutoff. The complete path runs under the real `odys-eval` identity in
  `scripts/isolation-test.sh` (the `witness:` rows).
- **Brain-safe evidence adapter and sandbox policy (D40).** `internal/evidencebridge`
  reads the released Brain API only (its own transport: no environment proxy, no redirect, no compression, bounded;
  no credential sent; `.test` https or loopback origins only; every plane under the operator-pinned sealed source
  digest; `REPLAY` → `SCIENTIFIC_REPLAY`, `SYNTHETIC` → `SIMULATION` only when allowed, everything else refused by
  name). `internal/sandboxgate` is a pure fail-closed policy whose permit is `POLICY_PERMIT_ONLY_NOT_EXECUTED`. Both
  are standard library only and linked by no binary (`TestEvidenceBridgeIsolated`, `TestSandboxGateIsolated`); neither
  is an exporter, verifier, signing authority, producer or executor, and no live-sandbox state exists.
- **Hosted deployments: BLOCKED (D-7).** Both servers serve a `SEALED_EXPORT` on loopback only, and the local TLS front
  is a loopback topology for an analyst's own workstation, not a hosted one. What a hosted topology would have to
  establish is recorded in `HOSTED-TOPOLOGY-DESIGN.md`; nothing there is implemented or accepted.
- **Proof:**
  - **Go:** `TestHostPolicy`, `TestHostGuardRefusesBeforeAnything`, `TestListenerOriginOverRealConnections`,
    `TestRefuseCookiesRawHeader`, `TestRefuseHeaders`, `TestOptionsAsteriskIsRefused`, `TestCredentialHosts` and
    `TestCanonicalHostBrackets` (`internal/httpx`); `TestHostAllowlist`,
    `TestEvaluatorSessionCookieRefused`, `TestCredentialHeadersRefused` and `TestPeerOriginWiring` (Brain);
    `TestHostAllowlist`, the 421 row of `TestStatusMatrix` and `TestPeerOriginWiring` (evaluator);
    `TestNonLoopbackNeedsExternalOrigin`.
  - **Chromium:** `credential-isolation.spec.ts` signs in to the evaluator, then visits Brain views, APIs and assets.
    It inspects the headers Chromium actually sent (no cookie at all), shows that both cross-host combinations are
    refused at connection level, checks that evaluator sign-in and sign-out still work, and sends forged Host headers
    to both servers (421, no content).
  - **Vite:** `vite-proxy-isolation.spec.ts` uses the real `vite.config.ts`. A test-only proxy without the stripping
    hook is the negative control, showing the test detects a forwarding leak.
  - **Local TLS front:** `internal/localtls` (Host preserved, forwarding headers stripped and none added, SNI/Host
    agreement, unknown name refused at the handshake, TLS 1.3 only, no h2, upgrades refused, loopback-only listener
    and backends, authority key never retained, directory rules), `cmd/odys-local-tls-proxy` (every refusal and an
    end-to-end `serve`), `TestEvalReleaseBehindLocalTLS` and `TestBrainReleaseBehindLocalTLS` (release-mode servers
    behind the front, built with the zero Origin policy and a non-Secure keyring exactly as the binary builds them:
    Secure cookie, sign-in only for the pinned `https` Origin with `Sec-Fetch-Site` `same-origin`, a same-site
    Brain-origin sign-out refused, sign-out, Host without the pinned port refused, cross-host refusals, gate 503
    through the front), `TestHostAgrees`, the forged-leaf rows of `TestLoadCertificatesRefusals`, and
    `local-tls-proxy.spec.ts` in real Chromium whose trust store
    holds the disposable authority (an untrusted profile fails with `ERR_CERT_AUTHORITY_INVALID`; never
    `ignoreHTTPSErrors`): TLS 1.3 from the test authority, the `__Host-odys_session` cookie `Secure`/`HttpOnly`/
    `SameSite=Strict`, no cookie to the Brain host, plain http to the TLS port refused, forged Host and credentials
    refused.

## Final-bundle authority (H-1, open)

H-1 remains an open security blocker. Engineering completion of R-3 is not independent security acceptance.
- **What exists now:**
  - a verification library for releases, keysets and the evaluator binding (R-1);
  - a verifier for the root-owned deployment configuration (R-2);
  - enforcement in `odys-brain-server` (R-3).
- **What R-3 enforces:** a `SEALED_EXPORT` is served by the Brain server only with `--deployment` and `--web-dir`,
  and only under the release the deployment pins. That release is verified with `release.Production()` and the
  kernel's view of the process identity, and bound to the exact `BUNDLE.json` bytes, the brain seal and the served
  web snapshot. Serving continues only while that authority stays valid:
  - continuous expiry in an effective time that advances with the monotonic clock and never moves backwards
    (in-process; a restart falls back to the deployment's `clock_floor`);
  - re-verification on SIGHUP and every provisional 60 s (revocation is discovered at the next re-verification, never
    instantly);
  - a terminal stop on any detected change to a sealed brain file: content, size, file identity or availability (a
    refused decode-memory reservation is not a change);
  - loopback only.

  The details, invariants and limits are in [RELEASE-PROTOCOL.md](RELEASE-PROTOCOL.md#brain-server-enforcement-r-3).
- **What R-4 enforces:** `odys-eval-server` serves a `SEALED_EXPORT` only with `--deployment` and `--web-dir`, under
  the same gate and the same verification as the Brain server, for the evaluator role, and additionally only when the
  deployment's evaluator binding matches the bundle's own records (case, episodes, provenance and approval digests,
  approval identity, pinned anchor, classification, oracle identity), the approval re-verifies as an export-time
  attestation against the deployment-pinned anchor with the purpose the deployment's environment requires, and the
  export-time anchor is the pinned one. In release mode a CLI-selected anchor is refused. Details:
  [RELEASE-PROTOCOL.md](RELEASE-PROTOCOL.md#evaluator-server-enforcement-r-4).
- **Tooling (R-5):** `cmd/odys-release` authors every document of the protocol offline and verifies under
  `Production()` only; the TEST-authority demonstration lives in tagged tests (`internal/releasedemo`). No production
  key, release or installation exists.
- **Not yet done or claimed:**
  - independent security acceptance of R-1 to R-5 (the R1-R5 review package (private): PENDING);
  - the authentic replay (B-1 PENDING; the B-1 operator checklist (private));
  - hosted serving (any interface beyond loopback): BLOCKED pending a separate assessment
    (`HOSTED-TOPOLOGY-DESIGN.md`); the local TLS front (N-5, D37) is the loopback-only TLS path for a local replay;
  - pinned oracle binary digests (D-8 BLOCKED; the interface is recorded in `RELEASE-PROTOCOL.md`, nothing implemented).

## Root-run gate tooling and oracle integrity (review T-1..T-5, O-2, O-4; R-6)

The gate runs as root. Its working directories, cleanup and oracle handling are therefore part of the trust model.

- **Private working directories** (`scripts/lib/privdir.sh`, used by `verify.sh`, `build-oracle.sh`,
  `isolation-test.sh`, `isolation-cleanup-test.sh`, `dev-state-test.sh`). Without an override every script works in a
  fresh `mktemp` directory (0700). An override (`ODYS_VERIFY_OUT`, `ODYS_ORACLE_DIR`) is accepted only when it is
  absolute, resolves outside the repository, is not a symlink, and is absent (created 0700) or an empty 0700 directory
  of the effective uid, with no ancestor writable by group or others unless root-owned and sticky. Nothing is adopted
  or repaired. `safe_rm` removes only a directory the run created, still a non-symlink directory of the uid. Steps
  receive their output directory through the environment, never interpolated into a command string. The isolation
  test keeps its process-group bookkeeping in a root-only subdirectory and loosens a copy of the fixture under an
  unlistable random-named directory, never its own work directory; `isolate-bundle.sh` refuses to adopt an existing
  account whose groups, shell, home or primary group differ from the expected ones. Residuals: the cleanup signals
  recorded process groups and processes naming the work directory, which is exact only absent pid reuse during the
  run; `isolate-bundle.sh` applies modes by path after a symlink pre-check, so it must run on a bundle in a
  root-owned location (as the gate does). The gate's oracle build drops an inherited `ODYS_ORACLE_REV` and checks the
  built record against the pins.
- **e2e state.** The Playwright setup works in a fresh `mkdtemp` directory (or a validated `ODYS_E2E_STATE`: absolute,
  outside the repository, absent or an empty directory of the uid), never removes a tree it did not create, opens its
  logs exclusively and keeps the servers it started as process handles (the teardown kills those, never a pid read
  from a file, and runs on a failed setup too). The fixtures are deterministic, so a bundle id alone cannot tell this
  run's server from a stale or hostile one: readiness also requires that nothing answered on the ports before the
  setup started our servers and that our child is still alive (a server on an occupied port exits), besides the
  served bundle id. The output directory (`ODYS_E2E_OUT`) is a fresh private directory too.
- **Oracle.** The exporter copies the pinned oracle binaries into a private 0700 directory, following no symlink,
  digests the bytes it writes and runs that copy (`oracle.PrivateCopy`): what was hashed is what executes (O-4). A
  `SEALED_EXPORT` (the decided kind, whatever flags were given) accepts only an oracle built from the pinned arena
  revision and tree (`oracle.PinnedRevision`, `oracle.PinnedArenaTree`, the Day 10 baseline, or the dual-cadence pin
  `oracle.DualCadencePinnedRevision`/`DualCadencePinnedArenaTree`, the exact-stage candidate afacd2d6, which a
  dual-cadence archive requires; `ODYS_ORACLE_REV` overrides are honoured for `SYNTHETIC_TEST` exports only);
  the oracle runs only on a scratch copy whose destination was empty (O-2). These are source pins. **Expected binary
  digests are not pinned here**: that is an operator decision (D-8, BLOCKED); the gate records the measured digests in
  `ORACLE-PARITY.json` as evidence only.
- **Real-uid TEST-authority exercise (R-6).** `isolation-test.sh` has root generate, with the tagged test binary, a
  sealed-shaped TEST FIXTURE, a web build, a key and TEST trust directories for each scenario under a root-owned
  directory below `/var/lib` (TEST keys in memory only). What it proves, exactly: (a) the PRODUCTION server binaries,
  run as `odys-brain` and `odys-eval` with `--deployment`, pass isolation and custody under the real accounts and then
  refuse the TEST authority (`test_authority`); (b) the tagged test binaries (the only executables holding the TEST
  policy; they exist in the run's work directory for the duration of the gate and cannot serve durably), run as the
  same accounts, call `Prepare` in-process with the real identity, isolation, custody and clock and only the policy
  seam replaced, serve the fixture and refuse a validly signed release installed under the pinned name, a rollback
  pin, a revoked key and a tampered brain chunk (refused at open). It is not the production `main`, listener, gate or
  reload path under real uids; those are covered by the in-process release tests. Recorded in `ISOLATION.json`.
- **Proof:** `TestPrivDirLibrary` (`internal`), `TestPrivateCopyHashesWhatRuns`, `TestScratchCopyNeedsEmptyDestination`,
  `TestSourcePins` (`internal/oracle`), `TestOracleSourcePins` (`internal/export`), the `real uid` rows of
  `isolation-test.sh`.

## Dual-cadence delta (SI3 decision 3)

What changed for a dual-cadence Factory episode, and nothing else:

- **A second BRAIN-class source.** The invariant "exactly one BRAIN rule" is replaced by: BRAIN rules name distinct
  members of `classify.BrainMembers` (`brain/brainview.json`, required, and `brain/brainview-5s.json`), which is
  cross-checked against the arena member table (`internal/arenafmt`). Default-deny is unchanged. The 5 s view reaches
  the Brain partition only when (1) the ODYS reader verified it as a canonical BRAIN_5S view under the release-candidate
  shape while it streamed, (2) its raw record is archived with it (both or neither), (3) the sealed dataset record names
  it `ARCHIVED` with exactly its digest (WITHHELD and every other status keep it out, with the recorded reason shown on
  the evaluator origin only), and (4) the pre-seal truth-token scan of every Brain byte finds nothing.
- **The raw 5 s record never reaches the Brain partition.** It is EVALUATOR-class in the arena table and EVAL in the
  classification; the reader verifies it by digest only and never retains it. Negative control: a canary that lives
  only in that member is absent from the Brain partition and from every Brain route, and present in the archive
  (`TestDualCadenceExport`, `TestDualCadenceBrainServer`).
- **Oracle.** The 614ed667 binaries refuse the two new members as unknown, so a dual-cadence SEALED export needs the
  afacd2d6 pin. No arena binary checks the 5 s member's content: episode-inspect prints only the 15 s view, and arena's
  reader checks the 5 s member by manifest digest and pairing only. The oracle row says so; the content check is ODYS's.
- **Factory approval bounds.** A factory approval binds every file read; a 5 s episode reads about 12 700 files (one
  feature and one score record per stream, subject and window), so factory approvals may list up to 32 768 sources in
  a file of up to 8 MiB. The Day 9 bounds are unchanged, and nothing about what is bound changed.
- **Scoped scanner exemptions (review MINOR-3).** The second-precision and truth-named-key exemptions are scoped by
  member kind and JSON path (`factoryeval.SecondPaths`, `KeyPaths`), not by bare key name in any member. Two scoped
  additions, both after genuine hits and both counted: a governance verdict's
  `connector_request.correlation.experiment_id` only with the bundle's own arena episode id, and the *view-quoted*
  rule: a Brain decision or trace record may quote, in free text, a whole-second instant that the exported view itself
  holds at its own time paths (information the Brain was given). The view-quoted occurrences are counted in the
  export's scan row; the connector key is counted per bundle by the genuine re-scan (`TestGenuineDualPartitionScan`,
  raw hits by kind). Residual: a value the view holds cannot be told apart from the same value of a truth instant, as for P21.
- **5 s lattice.** A bundle that exports the BRAIN_5S view uses the 5 s sample lattice (from 15 s before the window
  start) for the grid and numeric spellings; an instant off the lattice stays a long token, so a wrong lattice can only
  refuse.
- **Versioned 5 s sequence evaluation.** `odys.decision-sequence-eval.5s.v1` is accepted as its own exact schema
  (never by prefix, never relabelled v1). Its `view_binding` must name a sealed view of the episode with that view's
  cadence, profile and step (the 5 s view only when the dataset record names it ARCHIVED), and this dataset record.
  A v1 record carrying 5 s fields refuses (`TestSequenceEval5s`). It stays evaluator-only.
- **Evidence label.** `odys-export --evidence-label` puts operator free text (pattern-bounded: no path, no colon,
  160 characters at most) into the Brain partition's bundle index and the evaluator manifest. It is truth-token scanned
  with every Brain byte. It is not bound by the signed approval (residual for the non-author review). The evidence
  class `--evidence-class RESHAPED_QUALIFICATION_STORE` (closed set of one, refused otherwise at export and at open)
  makes both origins label the episode `REPLAY OF RESHAPED EPISODES (NOT AN INSTALLED RELEASE)` instead of a fresh live
  experiment; bundles without it are labelled as before.
- **Security review fixes (non-author review of 2e1702c9).**
  - BLOCKER-1: the 5 s view and its projection reach the Brain partition only when the dataset record names it ARCHIVED
    **and** the evidence pack's `brainview_5s` block is EXPORTED with a PASS precheck and the verified member's digest.
    A REFUSED or NOT_NAMED_BY_RECORD block (or none) withholds it; the chain's status and reason are recorded on the
    evaluator side only and the block is removed from the Brain-side bundle index. Any other status or key refuses
    (`E_PACK_5S_BLOCK_REFUSED`).
  - MAJOR-1: lane D's own post-seal verdict (`leakage_post_seal.ok`) is read: `ok:false` refuses the export
    (`E_POST_SEAL_LEAK`), a missing or malformed verdict refuses (`E_POST_SEAL_UNVERIFIED`). No exemption.
  - MINOR-1: a view-quoted second beside a sub-second or offset fragment is a hit. MINOR-2: a 5 s-only lattice spelling
    is exempt in the view only at `metrics[].samples[].at` (the 15 s lattice keeps its rule). MINOR-4: no scoped path
    under a JSON key containing ".", "[" or "]". MINOR-5: connector-key exemptions are counted in the export check.
  - MINOR-3: the evidence label refuses "/", "\\", "~", "..", ":" and words starting with ".". The label and the class
    are not in the signed export approval: acceptable for TEST authority only; released authority needs them bound into
    `FactoryApproval` (not implemented).
- **Security re-review fixes (non-author re-review of e44b6844).**
  - R-1: a source without lane D's sequence evaluation (the file or the whole `eval-seq/` directory left out) has no
    post-seal verdict. The check line reads `NOT_VERIFIED`, never PASS. The 5 s view may reach the Brain partition only
    with a sequence evaluation whose `leakage_post_seal.ok` is true: otherwise an ARCHIVED 5 s view, its projection and
    its index block are withheld (`brainview_5s_withheld` POST_SEAL_NOT_VERIFIED, evaluator side), a record citing the
    withheld view refuses, and a 5 s-only pack refuses (`E_POST_SEAL_UNVERIFIED`). A SEALED_EXPORT whose source carries
    ODYS records (Brain records, governance verdicts or other lane D files) but no sequence evaluation refuses
    (`E_POST_SEAL_UNVERIFIED`); a source with no ODYS records at all exports as before. The evaluator server refuses a
    bundle that projects a 5 s episode without an ok:true post-seal verdict.
  - I-1: the unscopable-key sentinel is the printable `[unscopable-key]` (it was a NUL byte, which truncated grep
    output of hit and refusal messages).
  - R-2 (re-check of R-1): lane D's post-seal check scans only the view its evaluation is bound to. The 5 s view is
    exported only with an `odys.decision-sequence-eval.5s.v1` evaluation bound to it (cadence 5s, profile BRAIN_5S,
    step 5, bound and scanned digest equal to the verified archive member) with `leakage_post_seal.ok` exactly true.
    A v1 evaluation or one bound to the 15 s view withholds it (POST_SEAL_NOT_VERIFIED); a binding to any other digest
    refuses. The evaluator server's open check applies the same rule. The 15 s path is unchanged.
  - P5 (LEAK-VERDICT-V2, `docs/odys-integration/LEAK-VERDICT-V2-PREREGISTRATION.md` §6): lane D may write a separately
    versioned post-seal verdict `odys:eval-seq/POST-SEAL-LEAKAGE.v2.json` beside the sequence evaluation. Its only rule
    change is the matching of truth instants inside the Brain's input view; the output rule is v1's. The recorded
    `leakage_post_seal` is never rewritten.
    - **Absent:** everything above applies exactly as it does today.
    - **Accepted** only with all of: schema exactly `odys.post-seal-leakage.v2`; rule `LEAK-VERDICT-V2`; a verifying
      content stamp; the episode; the same evaluation (schema, stamp and file digest); the same sequence; the
      evaluation's own view binding (for a v1 evaluation, the 15 s view at step 15); the dataset record; the truth seal
      and lifecycle; and a boolean `ok`.
    - **Refusals:** a verdict that is present but not accepted refuses (`E_FACTORY_RECORD_REFUSED`). So does one with no
      sequence evaluation: v2 never replaces it (R-1).
    - **Precedence:** when present, the v2 verdict decides (`factoryeval.Parsed.PostSealOK`). Its `ok:false` refuses
      (`E_POST_SEAL_LEAK`) whatever the recorded verdict says. A malformed recorded verdict still refuses
      (`E_POST_SEAL_UNVERIFIED`).
    - **Contradiction:** v2 `ok:true` beside a recorded `ok:false` is accepted only when the recorded `decision_hits`
      is present and empty. v2 keeps the output rule, so it can never clear an output hit. Any other such pair refuses.
    - **5 s gate (R-2):** unchanged, with `PostSealOK` in place of `leakage_post_seal.ok`. The evaluation must be a
      5s.v1 evaluation bound to that view, and the v2 verdict is bound to the same view.
    - **Evaluator server:** on bundle open it re-applies all of this, and also refuses a bound v2 `ok:false`.
    - **No exemption** for `ok:false` was added. The pre-seal truth-token scan is unchanged.
    - **A2 (fail-closed governance coverage):** the verdict carries `status` (PASS, LEAK or NOT_VERIFIED), and `ok`
      must equal `status == PASS`.
      - An ok:true verdict needs its O2 coverage `VERIFIED` and bound to this source's verified
        `governance-seq/SEQUENCE-GOVERNANCE.json`: the same `content_sha256`, `ledger_head` and `sequence_id`.
        `NOT_APPLICABLE` is allowed only for a sequence with no decisions.
      - NOT_VERIFIED refuses with `E_POST_SEAL_UNVERIFIED`, LEAK with `E_POST_SEAL_LEAK`.
    - **Evaluator panel:** `sequence_evaluation.post_seal` shows both verdicts, each labelled with its version, and
      which one governed the export. The Brain origin receives neither.
    - **Tests:** `internal/export/factory_leakv2_test.go`, `internal/evalplane/postseal_test.go`,
      `web/src/components/PostSeal.test.tsx`.
  - Pre-release security review of `81cc193a` (MEDIUMs fixed fail-closed):
    - **MEDIUM-1:** the sequence evaluation's `sequence.n_decisions` is required and is an integer. It must equal the
      evaluation's decision list, the decisions of the verified Brain sequence the evaluation scores, and the number of
      verified decision records (`factoryeval.Parsed.CheckDecisionCount`, at export and at bundle open). A v2 verdict
      with `NOT_APPLICABLE` coverage can therefore stand only beside a sequence that truly has no decisions.
    - **MEDIUM-2:** every evaluator record whose fields gate an export or a bundle open is read case-exactly
      (`factoryeval.Exact`, `strictkeys.go`). That covers the lifecycle, its events, the sealed truth, the dataset
      record, the journals, the world, the guard result and ledger, the scenario entry, the sequence evaluation and its
      `leakage_post_seal`, the intake, the governance sequence, the v2 verdict, the pack's `BRAIN-INDEX.json` and
      `SCENARIOS.json`. The reader refuses, at any depth:
      - exact duplicate keys;
      - keys that differ only by case (ASCII-only keys make this exactly `strings.EqualFold`);
      - non-ASCII keys;
      - a key that matches a mapped field only case-insensitively, which encoding/json would accept.
      `Lifecycle.Seed`, previously untagged and so matched case-insensitively, is now tagged `seed`.
    - **LOW-6:** bundle open refuses a sequence evaluation whose governing verdict (the recorded one, when there is no
      v2) is not ok:true, as the export gate does.
    - **Tests:** `internal/export/factory_secfix_test.go` (P2, P8, P12, P13, the P5 variants and the other records)
      and `internal/factoryeval/strictkeys_test.go`. The documented test command for `internal/export` needs
      `-timeout 60m` (LOW-7, recorded).
  - **Negative tests M4 (A3):** the governance sequence is bound by its identity. `sequence_id` and `sequence_sha256`
    must equal the evaluated sequence's (Parse). `episode_ref` and `data_state` must equal the verified Brain sequence's
    (`factoryeval.Parsed.CheckGovSequence`, at export and at bundle open). Tests: `internal/export/factory_govident_test.go`.
- **Unchanged.** TEST vs released authority (PRODUCTION refuses a TEST key; no OPERATOR or production key was used),
  the import boundary (`TestBrainServerImportBoundary`), the 72427b7 single-cadence path (its bytes and checks).

## Production isolation (Day 9)

ODYS is never built, installed or run on the Day 9 factory VM, which avoids every known hazard there:

- the H26 protected-tree digest;
- writer locks;
- `lr-*` and `arena-factory-*` unit and process names;
- the memory floor;
- ports 19090–19093;
- `arena-*` namespaces.

The future service unit is named `odys-mission-control.service`, and any namespace is `odys-system`.

## Findings

**Compiled binary in branch history (G4 closure, recorded; not rewritten).**
Commit `1b2c4b0` added `apps/odys-mission-control/odys-eval-server` by
mistake (git blob `c92e12ccb9b21d97f30d52ffd2437db88c4fd607`, 10,136,413
bytes, file sha256 `e1981c2b45745396465f7b4c0b29dfa3ee0b7dfd99e02eaa9b9f17273dff5969`);
`be6bfbd` removed it, and the gate now refuses any ELF file and ignores the
build outputs. It is absent from HEAD. History is not rewritten (no force
push), so the blob stays reachable through `1b2c4b0`.

Inspection (read-only, from the blob):

- `go version -m`: go1.24.7, module `.../apps/odys-mission-control`,
  `cmd/odys-eval-server`, `vcs.revision=1d20385cf50cb56316ea157248de6b777f43e348`
  (`vcs.modified=true`), linux/amd64, CGO_ENABLED=1, not built with
  `-trimpath`. It is ODYS's own evaluator server, compiled from repository
  sources.
- `strings` (33,346 strings of 6+ bytes), searched for private-key blocks,
  GitHub, AWS, Google, Slack and OpenAI-style tokens, JWTs, ODYS key,
  signature and approval JSON values, every canary token of the synthetic
  fixtures, the Day 9 protected path names (`day9-live-roots`, `day9-ops`,
  `LOCAL-RESEARCH-V1`, `autonomous-historical-lab-vm-2`, `evaluator-private/P*`)
  and e-mail addresses: no match. The only environment strings are 30 build
  paths under `/home/user/odys/apps/odys-mission-control/`
  (the cloud development environment container's checkout); the "secret" and "token" words
  present are Go standard-library identifiers (TLS key schedule, JSON
  tokenizer).
- Session keys, approvals and trust anchors are runtime files, never compiled
  in, and no evidence was ever present in the build environment.

Conclusion: no secret, credential or private evidence is embedded. The
residual exposure is the container build path and the source revision,
both already public in the repository.
