# Release protocol (`odys.bundle-release.v1`)

**Status: verification library (R-1), deployment-configuration verifier (R-2), Brain-server enforcement (R-3),
evaluator-server enforcement (R-4) and offline tooling (R-5).** Both servers serve a `SEALED_EXPORT` only under the
release their deployment pins (see [Brain server enforcement](#brain-server-enforcement-r-3) and
[Evaluator server enforcement](#evaluator-server-enforcement-r-4)). H-1 remains open: engineering completion is not
independent security acceptance (the R1-R5 review package, private). No production release has been signed, and no production
key or configuration exists.

## Purpose

A release is the Release Authority's offline, signed statement that **one exact final bundle** may be served by **one
deployment** within a **validity window**.

Authority never comes from the bundle, a key's own claims or a command-line value. The chain of trust is:

1. The **root administrator** pins, outside the bundle and the checkout, in root-owned configuration:
   - the deployment id;
   - the fingerprints of the trusted Keyset Authority keys;
   - the exact release id, bundle id and sequence the deployment expects.
2. The **Keyset Authority**, a separate offline key, signs the keyset that grants RELEASE purpose to release keys.
3. A **release key** signs the release.

The Release Authority and the root administrator are separate roles. Neither can authorize a deployment alone.

## Encoding

Every document is **canonical JSON**:
- compact, with keys in the schema's field order;
- no escapes beyond JSON's minimum;
- integers only, no floats;
- timestamps written `YYYY-MM-DDTHH:MM:SSZ`;
- no trailing newline;
- at most 64 KiB.

A verifier refuses anything else before trusting any field. Every key must appear exactly once, byte for byte; a
duplicate, a case variant or a Unicode-fold variant is refused. After strict decoding, re-encoding must reproduce the
input exactly.

Signatures are Ed25519 over `schema + "\x00" + canonical(record)`. Each document type has its own domain, so a
signature never verifies as another kind of document:

| Domain | Signed by | Covers |
|---|---|---|
| `odys.release-keyset.v1` | Keyset Authority | the keyset |
| `odys.bundle-release.v1` | a RELEASE key | the release |
| `odys.bundle-release.evaluator.v1` | — (hash commitment) | the evaluator binding |
| `odys.web-assets.v1` | — (digest) | the web-asset manifest |
| `odys.evidence-approval.v1` | an operator key (existing) | an evidence approval |

## Keyset (`odys.release-keyset.v1`)

```text
{"keyset":{"schema":"odys.release-keyset.v1","deployment_id":"…","environment":"PRODUCTION","sequence":N,
  "issued_at":"…","expires_at":"…",
  "keys":[{"key_id":"<16 hex of sha256(pub)>","purpose":"RELEASE","operator":"…","ed25519_pub":"<base64>",
           "not_before":"…","not_after":"…","status":"ACTIVE"|"REVOKED","revoked_at":""|"…"}]},
 "authority_pub":"<base64>","signature":"<base64>"}
```

- **Signer.** The sha256 of the authority public key must be one of the fingerprints pinned in the deployment
  configuration.
- **Purpose.** RELEASE is the only purpose a keyset grants. Purpose is read only from the signed keyset. The
  authority key can never also be a RELEASE key.
- **Rollback and revocation.**
  - The sequence must be at least the pinned minimum.
  - Revoked keys stay listed with status REVOKED.
  - A revocation takes effect at a server's next re-verification after the administrator pins a keyset carrying it
    (on SIGHUP at once, otherwise within one refresh interval plus one reload; see C2). A release signed by a revoked
    key is refused whatever its issue date.
- **Validity.** Keys and keysets expire, and every verification needs the current time.

## Release (`odys.bundle-release.v1`)

This record is visible to the Brain server.

```text
{"release":{"schema":"odys.bundle-release.v1","release_id":"…","deployment_id":"…","sequence":N,"supersedes":""|"…",
  "bundle":{"bundle_id":"<sha256 of the exact BUNDLE.json bytes>","bundle_kind":"SEALED_EXPORT",
            "brain_seal":"<sha256 brain/SHA256SUMS>","evaluator_seal":"<sha256 evaluator/SHA256SUMS>"},
  "origins":{"brain":"https://…","evaluator":"https://…"},
  "web_assets_sha256":"…","evaluator_binding_sha256":"…",
  "validity":{"issued_at":"…","not_before":"…","expires_at":"…"},"key_id":"…"},
 "signature":"<base64>"}
```

Verification steps, in order:

1. **Signer:** the key is in the verified keyset, has purpose RELEASE, is not revoked, and the release was issued
   within the key's validity window. The key has not expired now.
2. **Signature:** it verifies over the canonical release.
3. **Pins:** the deployment, release id, bundle id and sequence must equal the deployment's pins exactly, and the
   sequence must reach the pinned minimum. A correctly signed release for another bundle is refused exactly like a
   forged one.
4. **Validity:** `not_before ≤ now ≤ expires_at`, with two minutes of tolerance for clock skew. `issued_at` must not
   lie in the future.
5. **Kind:** only `SEALED_EXPORT` can be released. Synthetic bundles never are.
6. **Origins:**
   - both are canonical `https` origins, equal to the deployment's;
   - the two servers have distinct credential hosts, because cookies ignore ports.
7. **Bundle (`BindBundle`):** the sha256 of the BUNDLE.json bytes actually parsed, the kind and both partition seals
   must equal the release. The bundle id is the existing contract, `sha256(exact BUNDLE.json bytes)`, as computed by
   `bundle.ReadDescriptor`. It is not a digest of a `SHA256SUMS` file; the partition `SHA256SUMS` digests are bound
   separately as `brain_seal` and `evaluator_seal`.
8. **Web assets (`BindWebAssets`):** the digest must equal the release's.

## Evaluator binding (`odys.bundle-release.evaluator.v1`)

This record is evaluator-only. It holds:
- the release id and deployment id;
- a 32-byte random nonce;
- the case id;
- the episode ids (sorted, unique);
- the provenance sha;
- the approval sha, id and key id;
- the evidence-approval anchor sha;
- the classification sha;
- the oracle identity: arena revision and tree, oracle record sha, both binary digests, parity status `PASS` and the
  parity result sha.

The release carries `sha256("odys.bundle-release.evaluator.v1\x00" + canonical(binding))`. The nonce makes this a
hiding commitment, so the Brain server verifies the release without seeing these identifiers. The binding names its
release, so it cannot be moved to another one. Package `internal/release/evalbind` must never be imported by the Brain
server.

**Where each field comes from** (the facts the evaluator server establishes from the bundle itself, `evalbind.Facts`,
and compares with the binding field by field, `evalbind.Check`):

| Binding field | Bundle fact |
|---|---|
| `case_id` | the single case of `evaluator/EVAL-MANIFEST.json` (a release binds exactly one case) |
| `episode_ids` | the evaluator episodes (sorted, unique) |
| `provenance_sha256` | sha256 of `evaluator/PROVENANCE.json` |
| `approval_sha256`, `approval_id`, `approval_key_id` | sha256 of `evaluator/APPROVAL.json`, and the verified approval's id and key id |
| `approval_anchor_sha256` | the deployment-pinned anchor (`deployment.approval_anchor_sha256`); the export-time anchor recorded in the provenance must be the same one |
| `classification_sha256` | `PROVENANCE.classification_sha256` (also the approval's `policy.classification_sha256`) |
| `oracle.arena_revision`, `oracle.arena_tree`, `oracle.oracle_record_sha256` | `PROVENANCE.oracle.arena_revision`, `.arena_tree`, `.record_sha256` (the exact `ORACLE.json` bytes) |
| `oracle.episode_inspect_sha256`, `oracle.episode_archive_sha256` | `PROVENANCE.oracle.binaries` |
| `oracle.parity_status`, `oracle.parity_result_sha256` | `PROVENANCE.oracle.status` and `.results_sha256` = `sha256("odys.oracle-parity.v1\x00" + canonical(results))` |

## Web assets (`odys.web-assets.v1`)

- **Inventory:** every file under the built application, by its `/`-separated path, sorted bytewise, with its size
  and sha256.
- **Allowed entries:** only directories and regular files with the extensions `.html .js .css .svg .woff2`, names
  matching `[A-Za-z0-9_-][A-Za-z0-9._-]*`, at most 8 levels deep.
- **Refused:** symlinks, devices, FIFOs, sockets, dot-files, other extensions, a missing root `index.html`, and
  oversized files.
- **Digest:** `sha256("odys.web-assets.v1\x00" + canonical(manifest))`.

**Serving.** The digest is a commitment to the tree as it was read; on its own it does not make HTTP serving
immutable. Since R-3 (Brain) and R-4 (evaluator), both servers digest and serve one immutable in-memory snapshot of
`--web-dir` (see below).

## Time

Every verification takes the current time and refuses a zero time.

- **Keys:** a RELEASE key must be valid when the release was issued (`not_before ≤ issued_at ≤ not_after`) and at
  verification time (`not_before − skew ≤ now ≤ not_after`).
- **Windows:** inverted validity windows are refused.
- **Lifetimes:** every lifetime is bounded.

| Bound | Provisional engineering value (enforced now) | Operational value |
|---|---|---|
| Clock skew tolerance | 2 minutes | awaiting approval (D-4) |
| Release lifetime (`issued_at` to `expires_at`) | at most 31 days | awaiting approval (D-4) |
| Keyset lifetime | at most 400 days | awaiting approval (D-4) |
| RELEASE key lifetime | at most 3 years | awaiting approval (D-4) |

The provisional values are structural limits for engineering and tests. The approved operational values may only
tighten them.

## Verified objects

`VerifyKeyset`, `VerifyRelease` and `evalbind.Verify` are the only producers of verified objects. Their state is
private, and every accessor returns a copy, slices included, so editing a returned value changes nothing that was
verified. A zero-value object, or a nil one, is refused wherever a verified object is required. A zero `Policy`
verifies nothing.

## Policy

`release.Production()` is the only verification policy available to a program:
- it accepts PRODUCTION keysets only;
- it refuses any operator in the `odys-test` namespace.

The TEST policy exists only inside test binaries: through `export_test.go` for this package, and through
`TestOnlyPolicy` (`testpolicy.go`), which is compiled only with the `odys_testpolicy` build tag, for other packages'
tests. Only the gate's dedicated `go test` step passes that tag. Both servers carry a compile guard
(`cmd/*/testpolicy_guard.go`) that makes a build with the tag fail, and `TestProductionBinariesExcludeTestPolicy` builds
both servers as the scripts do and checks that neither carries the tag or the `TestOnlyPolicy` symbol. A test,
`TestNoRuntimeBypass`, checks the non-test source: no other exported function returns a policy, and nothing exported
signs. `TestTestPolicyConfined` checks that nothing else in the application names the TEST policy or its tag.

Every refusal is a typed `release.Refusal` with a stable code.

## Deployment configuration (`odys.deployment.v1`, `internal/trustconfig`)

The root administrator installs the configuration outside every bundle and checkout. The proposed location is
`/etc/odys` (decision D-2; nothing is installed yet). It holds a fixed inventory:

```text
/etc/odys/                          root:root 0755
  deployment.json                   root:root 0644   odys.deployment.v1
  keyset.json                       root:root 0644   odys.release-keyset.v1
  approval-anchor.json              root:odys-eval 0640   evidence-approval anchor (evaluator only)
  releases/                         root:root 0755
    <release_id>.json               root:root 0644   odys.bundle-release.v1
    <release_id>.eval.json          root:odys-eval 0640   evaluator binding (evaluator only)
```

`deployment.json`, canonical like every other document:

```text
{"schema":"odys.deployment.v1","deployment_id":"…","environment":"PRODUCTION",
 "origins":{"brain":"https://…","evaluator":"https://…"},
 "keyset":{"sha256":"<sha256 of keyset.json>","min_sequence":N,"authority_fingerprints":["<sha256 of a Keyset Authority public key>"]},
 "approval_anchor_sha256":"…",
 "expected":{"release_id":"…","bundle_id":"<sha256 of the exact BUNDLE.json bytes>","sequence":N},
 "min_release_sequence":N,"clock_floor":"…"}
```

### Loading

`Load(dir, role, server identity, Production(), now)` runs these steps in order.

1. **Walk the trust path.** Starting from `/`, each component is opened with `openat(O_DIRECTORY|O_NOFOLLOW)` and
   checked with `fstat` on the open descriptor. Every directory must be:
   - root-owned;
   - not writable by group or others (there is no sticky exception, so `/tmp` can never hold a trust root);
   - traversable by the server account.
2. **Check the inventory.**
   - Only the fixed names may exist, and each required entry must.
   - `releases/` holds only `<id>.json` and `<id>.eval.json`.
   - Every file's custody is checked with `fstatat(AT_SYMLINK_NOFOLLOW)` without opening it. Each must be a regular
     file with one link, owned by root (never by the server), with no group or other write, no setuid, setgid or
     sticky bit, and within the size bound.
3. **Read the files the role needs.** Each is opened with `openat(O_NOFOLLOW|O_NONBLOCK)`, checked again through the
   open descriptor (including that the server account can read it), and read from that same descriptor.
4. **Verify the content.**
   - `deployment.json` is decoded strictly, and the clock must be at least `clock_floor`.
   - The sha256 of `keyset.json` must equal the pin. The keyset is then verified against the pinned Keyset Authority
     fingerprints and `min_sequence`. The deployment and keyset environments must be equal.
   - Only `releases/<expected.release_id>.json` is read, and it is verified against `expected` and
     `min_release_sequence`. Any other release file present is ignored. An unpinned release, even a valid, correctly
     signed one, is never loaded.

### Roles

- **The Brain role never opens evaluator-only files.** The anchor and the evaluator bindings are checked for custody
  only, by `fstatat`.
- **The evaluator role reads them only through `ReadPinned`.** It takes a fixed kind, not a path, and has no other
  route to these files:
  - `PinnedApprovalAnchor`: the sha256 must equal `approval_anchor_sha256`.
  - `PinnedEvaluatorBinding`: `sha256("odys.bundle-release.evaluator.v1\x00" + bytes)` must equal the pinned release's
    `evaluator_binding_sha256`.

  Each call re-walks the trust path with fresh, verified directory handles.

The returned `Authority` exposes only copies or immutable verified objects. Its pin, keyset and release cannot be
replaced after loading.

### What this does not protect against

- **Configuration rollback by root.** Pins and monotonic sequences stop an attacker who cannot modify the trusted
  operator configuration. They do **not** stop a compromise or rollback of that configuration by its administrator
  (root), who can install any older pin. Decision D-3 makes changes to the pin an audited, independently checked
  administrative process.
- **Changes after loading.** A loaded `Authority` reflects the configuration at load time. Both servers reload it on
  SIGHUP and on the provisional interval (R-3 and R-4, below).
- **Custody of a genuine `/etc/odys` installation.** This is not tested. Tests simulate root-owned metadata, and they
  run real custody checks on a disposable root-owned directory under `/var/lib`.

## Brain server enforcement (R-3)

`odys-brain-server` is a thin flag parser over `internal/brainserve`. The gate itself (admission, the guarded
response writer, effective time, serialized bounded reloads, sequence high-water marks, the terminal integrity state)
lives in `internal/releasegate`, a neutral package that knows neither server's role, so the evaluator server (R-4)
enforces releases with the very same code. `internal/brainserve` always verifies with
`release.Production()`. No flag, field or caller can supply another policy, an identity, a trust anchor or a pin.

### Startup order

1. **Descriptor, once.** The bundle directory is opened as an `os.Root`. `BUNDLE.json` is read once through it, and
   those exact bytes are parsed (`bundle.ParseDescriptor`) and later bound to the release.
2. **Mode.** A `SEALED_EXPORT` bundle, or any `--deployment` flag, puts the server in release mode. A synthetic bundle
   with `--deployment` is refused: synthetic bundles are never released. Synthetic bundles otherwise keep their rules
   (`--allow-synthetic`, labels in every response).
3. **OS isolation.** The existing self-test, unchanged, still runs before any authority or content is read.
4. **Topology.** Release mode serves loopback only: `--allow-non-loopback` is refused (see C5).
5. **Authority.** `--deployment <absolute trust directory>` is required. `trustconfig.Load` runs for the Brain role,
   with the process's identity taken from the kernel (`/proc/self/status`: effective uid, effective gid and
   supplementary groups). Root is refused. `--external-origin`, if given, must equal the deployment's Brain origin.
6. **Bundle binding.** `BindBundle` checks the release against the bytes and parsed values from step 1: bundle id
   (sha256 of the bytes), kind and both partition seals.
7. **Brain partition.** It is opened from the same bundle root (`OpenPartitionAt`) and fully verified
   (`brainplane.OpenVerified`). Integrity failures are reported to the gate (C4). The evaluator partition is never
   opened.
8. **Web snapshot.** `--web-dir` is required in release mode: there is no API-only release mode, so the signed
   web-assets commitment is always enforced. The snapshot (C3) is digested with `WebAssetsFromFiles` and bound with
   `BindWebAssets`.
9. **Gate.** The gate is granted by a fresh verification of the same authority, made through the same serialized path
   as every reload, after the partition and web checks. It then re-verifies on every SIGHUP and every refresh
   interval.

The Host allowlist answers only the deployment's Brain origin. The gate is the outermost handler, outside the Host
guard, so every route is behind it: static files, `/api/v1/meta`, the operator routes and every 404.

### C1: every response emission is gated

Validity means: the authority is loaded, no integrity failure has occurred, and the time is before the deadline.

- **Deadline.** The earliest of the release's `expires_at`, its signing key's `not_after` and the keyset's
  `expires_at`, and no later than the verification's maximum age (C2).
- **Admission.** A request admitted while the authority is not valid gets a constant `503 release_not_valid` with
  `Cache-Control: no-store`, and no handler runs.
- **Emission.** Handlers see only the gate's writer. Every `WriteHeader`, `Write` and `Flush`, including the implicit
  header write of a handler that writes nothing, is authorized by a validity check. The writer has no `Unwrap`,
  `ReadFrom`, `Hijack` or `Push`, so `http.ResponseController` and `io.Copy` cannot reach the connection.
- **After the authority lapses.** A response not yet started is replaced by the refusal; headers the handler set are
  discarded. A response already started is aborted (`http.ErrAbortHandler`: the connection is closed). Its status is
  never rewritten.

**The exact invariant.** Each emission is authorized by a check made while holding the read side of a lock.
Invalidation (a failed or timed-out reload, an integrity failure) takes the write side. When invalidation completes, no
authorized emission is in progress, and none is authorized afterwards. Time-based expiry needs no lock: each emission is
checked before it starts. Bytes already handed to `net/http` (buffered, in the kernel or on the network) are outside the
gate's control. No claim is made about them.

### C2: revocation freshness

- **Cryptographic expiry** of the release, key and keyset is checked at admission and at every emission, continuously
  and without any reload.
- **Revocation and pin changes** are discovered only by re-verification:
  - immediately on `SIGHUP`;
  - otherwise every `ProvisionalRefreshInterval` = 60 s.

  The 60 s interval is a **provisional engineering value, not an approved production revocation SLA** (D-4).
  Polling never makes revocation instantaneous: the maximum discovery delay without a SIGHUP is one interval plus one
  reload.
- **Reload.** Each one is a complete, fresh `trustconfig.Load`, followed by `BindBundle` against the served descriptor
  bytes and `BindWebAssets` against the served snapshot's digest. The deployment's origins must also be unchanged.
  Success replaces the state atomically; any failure refuses serving at once. Content never changes in-process: a new
  bundle or web application needs a restart.
- **Serialized reloads.** SIGHUP and timer reloads run one at a time under one lock. Each reload is bounded by
  `ProvisionalReloadTimeout` = 10 s. A reload that misses its deadline refuses serving. Its late result is discarded,
  and no second verification starts while it is still running. A stale success can never undo a newer failure.
- **Sequences.** The release and keyset sequences may never fall below the highest this process has accepted
  (in-process high-water marks; a rollback refuses serving). A different release presented at the release sequence
  this process already accepted is refused the same way: a replacement release carries a greater sequence.
- **Maximum age.** A verification is honoured for at most two refresh intervals plus the reload timeout on the
  monotonic clock. If re-verification stops succeeding, or stops running, serving stops.

### Clock

The gate measures validity in **effective time**, which is maintained for the life of the process:

- Effective time is the later of the wall clock and an anchor advanced by the monotonic time elapsed since the anchor
  was set. A wall-clock reading ahead of that projection becomes the new anchor.
- It therefore never moves backwards, keeps advancing with the monotonic clock while the wall clock is frozen or set
  back, keeps a forward step of the wall clock, and no later rollback undoes that.
- Every validity check and every re-verification (the `now` given to `trustconfig.Load`) uses effective time. Once
  expiry has been reached in effective time, the same authority is never granted again, however the wall clock reads
  and however often re-verification succeeds: repeated successful reloads cannot carry an authority past its
  deadline. A replacement release with a greater sequence is enforced on its own deadline.
- Each grant also keeps a deadline on the monotonic clock as an independent second check.
- All of this lives in memory: a restart re-verifies from scratch, and the deployment's `clock_floor` is the only
  persistent lower bound. No protection is claimed against a wall clock set back across a process restart, and no
  trusted time source is assumed.

### C3: web snapshot

`internal/safefs` builds the snapshot.

- **Reads (Linux amd64 and arm64).** Each directory and file is opened relative to its parent's descriptor with
  `O_NOFOLLOW`, and files also with `O_NONBLOCK`. The open descriptor is checked with `fstat`, and the file is read from
  that same descriptor with a bound (its size + 1).
- **Refused.** Symlinks, FIFOs, devices, sockets, hard-linked files, dot-names, unexpected names, files that grow or
  shrink while read, and trees beyond the file, size or depth limits.
- **Serving.** The retained bytes are exactly the bytes digested. They are served from memory (`httpx.StaticFS`) as
  copies. A change during acquisition can only cause a refusal, or produce different bytes, which the release's digest
  then refuses. A change after acquisition has no effect.
- **Other platforms.** A best-effort fallback (`os.Root` and `Lstat`) keeps the synthetic demonstration on macOS. It
  reports itself as not strict, and release mode refuses it.

### C4: Brain content integrity and the cache

- **No modified or unverified bytes are served.** Every disk read of a partition file is re-hashed against the sums
  sealed by `brain_seal`, which the release binds.
- **Cached chunks.** Decoded chunks may be served from the in-memory cache: they are immutable copies of bytes verified
  when read, from this process's one verified partition. They are served only while the authority is valid, because
  the gate refuses every request, cache hits included, once it is not.
- **When a change is detected.** A change on disk is detected when the file is next read from disk, not before. Not
  every disk mutation is detected immediately.
- **What counts as a change.** A sealed file is acquired relative to the partition's own directory descriptor, every
  path component opened with `O_NOFOLLOW` and the file with `O_NONBLOCK`, then checked on that descriptor: a regular
  file with exactly one hard link, of the size recorded when its seal was verified, read in full from the same
  descriptor and matching its sealed digest. A sealed file that is missing, a symlink, a FIFO, a device, a socket, a
  hard-linked file, truncated, grown, unreadable or of other content is an integrity failure. A refused decode-memory
  reservation on an unchanged file is not: it is that request's `503 resource_limit`, and serving continues.
- **A detected integrity failure is terminal.** The request that met it returns the constant refusal, never data.
  Every later request, on every route (static files, `/api/v1/meta`, the operator routes, unknown paths), gets the
  refusal until restart. No reload can undo it.

### C5: topology

- **Loopback only.** Release mode refuses a non-loopback bind.
- **Host answered.** The server answers only the deployment's canonical Brain origin. The evaluator's origin, aliases,
  the listener's own address and any other Host get a 421. Distinct Brain and evaluator credential hosts are enforced
  by the deployment and the release.
- **Not a TLS guarantee.** An https origin in the configuration is **not** evidence of TLS termination or of a trusted
  proxy. Reverse-proxy, TLS and forwarded-header requirements await a separate hosted-topology assessment. R-3 gives no
  hosted production-security acceptance.

### Not yet covered

- **Production authority.** No production key, release or `/etc/odys` installation exists. `odys-release` (R-5) can
  author and verify them; the ceremony itself is the operator's (D-1 to D-4).
- **Composition of isolation and release.** Real-uid isolation and release verification are tested separately.
  `isolation-test.sh` shows that a `SEALED_EXPORT` fixture passes real-uid isolation and is then refused without a
  deployment. The in-process release tests stub the isolation self-test and the identity, because the test process runs
  as root.

## Evaluator server enforcement (R-4)

`odys-eval-server` is a thin command over `internal/evalserve`, which shares the gate (`internal/releasegate`) with the
Brain server and always verifies with `release.Production()`. Nothing about the authority is taken from a flag: in
release mode `--trust-anchor` and `--trust-anchor-sha256` are refused, because the approval anchor is pinned by the
deployment.

### Startup order

1. **Descriptor, once.** As for the Brain server: `BUNDLE.json` is read once through the bundle root and those bytes
   are parsed and later bound.
2. **Mode.** `SEALED_EXPORT` or `--deployment` means release mode; a synthetic bundle with `--deployment` is refused.
3. **Custody.** The existing evaluator custody self-test (bundle, parents, session key, accounts) runs first,
   unchanged.
4. **Topology.** Release mode is loopback only and takes no CLI-selected anchor; `--deployment` must be absolute.
5. **Authority.** `trustconfig.Load` for the **evaluator role**, with the kernel's identity; `--external-origin`, if
   given, must equal the deployment's evaluator origin.
6. **Bundle binding.** `BindBundle` on the exact descriptor bytes, kind and both seals.
7. **Pinned evaluator-only files.** `ReadPinned(PinnedApprovalAnchor)` (its sha256 is the deployment's pin) parsed by
   `approval.ParseAnchor`; `ReadPinned(PinnedEvaluatorBinding)` verified by `evalbind.Verify` against the release.
8. **Partitions.** Both are opened from the same bundle root. The Brain store's integrity hook is the gate's `Fail`.
   The evaluator plane (`evalplane.OpenAt`) loads every record and then cross-checks:
   - the provenance says `SEALED_EXPORT`, carries no synthetic signature, oracle `PASS`, and its
     `oracle.results_sha256` is the digest of its own results;
   - the approval re-verifies as an **export-time attestation** (`approval.VerifyAttestation`: signature over the exact
     bytes, key present in the pinned anchor and valid when the approval was issued, a well-formed window, not issued
     in the future of the server's clock). The approval's 24 h window bounded when the export could run (the exporter
     enforces it with a real clock); serving lifetime is governed only by the release. `time.Time{}` is no longer used;
   - the approval's identity (key, purpose, id, operator, expiry) equals the provenance's record; its purpose is the
     one the deployment's environment requires (`PRODUCTION` → `OPERATOR`, `TEST` → `TEST`); its case is a case of the
     manifest; it approves the export's classification and, when the oracle ran, its arena revision;
   - the export-time anchor digest equals the deployment-pinned anchor (fail closed; there is no anchor rotation
     protocol, so a changed anchor needs re-export and re-release);
   - exactly one case, and `evalbind.Check(binding, facts)` for every field of the table above.
9. **Web.** `--web-dir` is required and served from the strict snapshot bound to the release.
10. **Gate.** Granted by a fresh verification through the serialized reload path, then re-verified on SIGHUP and every
    provisional interval. A reload is a fresh load for the evaluator role, the release bound to the served descriptor
    bytes and web digest, the pinned anchor byte-identical to the one the approval was verified against (otherwise
    "restart to re-verify"), and the pinned binding re-verified against the release **and** against the served records
    (`evalbind.Check`), so a legitimate rotation to a new release over the same bundle is accepted and anything else is
    not.

The gate wraps the whole evaluator handler, outside the Host guard: static files, `/api/v1/meta`, the auth routes,
every evaluator and Brain route, the operator stubs and every 404 get the constant `503 release_not_valid` once the
authority is invalid. Sessions, the Origin check on auth POSTs, `Authorize` and the roles are unchanged.

The evaluator partition is wholly resident after open (no lazy read at serve time); only the Brain store inside the
evaluator process reads lazily, and a detected change there is terminal for the whole server.

### Environment-bound approval purpose

A `SEALED_EXPORT` is served only with a verified approval whose key purpose matches the deployment's environment.
Production servers verify only `PRODUCTION` deployments, which require `OPERATOR` approvals. `TEST` deployments, which
exist only under the TEST policy of tagged test builds, require `TEST` approvals. No `OPERATOR` key is ever generated in
the engineering environment, and a TEST approval can never serve under a production binary. The exporter's own rule is
unchanged: only an `OPERATOR` approval yields a real `SEALED_EXPORT`.

### TEST fixtures are not evidence

The release-enforcement tests use `testkit.SealedFixture`: a labelled synthetic export, approved under a disposable
TEST key, relabelled to the `SEALED_EXPORT` shape with fabricated oracle identity and marked `TEST FIXTURE, NOT
EVIDENCE` in every relabelled record. It is test infrastructure only. It cannot be served by a production binary (it
needs a `TEST` deployment, which `Production()` refuses) and it is never presented as evidence.

## Offline release tooling (R-5): `cmd/odys-release`

The tool authors every document of this protocol and verifies them independently. It signs only with keys the
operator holds, never installs anything, and verifies with `release.Production()` only, so TEST authority is refused
by the tool exactly as a server refuses it. `binding` and `release sign` read the bundle's own records with the
deployment's environment (`--environment`) and refuse what the evaluator server would refuse at open: an approval whose
key purpose is not the one the environment requires, whose identity differs from the provenance, or which approves
another classification, oracle revision, case, archive set or consumed sources. The Brain server is approval-blind by
design (it never reads evaluator-class material): what keeps it from serving a sealed-shaped TEST fixture is that no
PRODUCTION Release Authority signs and no root installs a release for it, not any check on the approval. Its verification cores (`internal/releasetool`: the bundle facts a binding
commits to, `Verify`, `CheckInstalled`) take the policy as a parameter, so the tagged TEST-authority end-to-end
demonstration (`internal/releasedemo`, where the TEST policy exists) exercises the same code the command runs under
`Production()`: a positive verification step by step, and the refusal of every substitution (another keyset, altered
release or binding bytes, another anchor, another descriptor over the same partitions, a changed web build, a tampered
pinned binding).

| Step | Command | Output |
|---|---|---|
| Keyset Authority key | `ka-keygen --operator <name> --key-out <file>` | `odys.release-signing-key.v1` key (0600, never inside a git checkout or a group/other-writable directory); prints the fingerprint the pin lists |
| RELEASE key | `release-keygen --operator <name> --not-before <t> --not-after <t> --key-out <file> --entry-out <file>` | the key, and its canonical keyset entry |
| Keyset | `keyset sign --ka-key <file> --deployment-id <id> --environment <env> --sequence <n> --issued-at <t> --expires-at <t> --key-entry <file>... [--revoke <key_id>=<t>]... --out <file>` | canonical `odys.release-keyset.v1`; operator namespaces must match the environment; a PRODUCTION keyset is re-verified under `Production()` before it is written |
| Evaluator binding | `binding --bundle <dir> --release-id <id> --deployment-id <id> --environment <env> --anchor <file> --out <file>` | canonical `odys.bundle-release.evaluator.v1` built from the bundle's own sealed records (one case, episodes, provenance and approval digests, approval identity verified against the anchor, classification, oracle identity); refuses a synthetic bundle, an export-time anchor other than the one given, or a provenance without oracle `PASS`; prints the commitment |
| Release | `release sign --key <file> --deployment-id <id> --release-id <id> --sequence <n> [--supersedes <id>] --bundle <dir> --web-dir <dir> --brain-origin <o> --evaluator-origin <o> --binding <file> --anchor <file> --environment <env> --issued-at <t> --not-before <t> --expires-at <t> --out <file>` | canonical `odys.bundle-release.v1` over the exact `BUNDLE.json` bytes, both seals, the web digest and the binding's commitment; refuses a binding that names another release or that does not match the bundle's own records (re-read with the anchor and environment, as the evaluator server reads them) |
| Deployment pin | `pin --deployment-id <id> --environment <env> --brain-origin <o> --evaluator-origin <o> --ka-fingerprint <hex>... --keyset <file> --min-keyset-sequence <n> --release <file> --min-release-sequence <n> --anchor <file> --clock-floor <t> --out <file>` | canonical `odys.deployment.v1` with the keyset and anchor digests and the release's id, bundle and sequence as `expected` |
| Verification | `verify --deployment <file> --keyset <file> --release <file> [--binding <file> --anchor <file>] [--bundle <dir> --web-dir <dir>]` | every verification a server performs, under `Production()`: keyset against the pin, release against the pin, binding against the release, anchor against the pin, descriptor bytes and seals, binding fields against the bundle's records, web digest |
| Installation plan | `install-plan --staging <dir> --trust-dir </etc/odys> [--eval-group <group>]` | the ordered `install`/`mv` commands with the owners and modes of the deployment layout (releases and keyset first, the pin last, then `SIGHUP`); it writes nothing |
| Dry run | `check-installed --trust-dir </etc/odys> --role brain\|evaluator --uid <n> --gids <n,...>` | `trustconfig.Load` under `Production()` as the given server identity, plus both `ReadPinned` kinds for the evaluator role; nothing is changed |

Timestamps are `YYYY-MM-DDTHH:MM:SSZ`. Output files are written exclusively (never overwritten) as the exact canonical
bytes the servers decode. No command reads the Day 9 VM, installs into a trust directory or creates production
authority: the ceremony, its hardware and its two-person rule are D-1 to D-4.

## HTTPS origins and the local TLS front (N-5)

`CredentialHost` accepts `https` origins only, while both servers listen over plain HTTP on loopback (release mode
refuses `--allow-non-loopback`). The two meet at a TLS terminator in front of the servers, never at a weakened
verifier: the pinned origins carry the terminator's port (`https://brain.odys.test:8443`, `https://eval.odys.test:8443`;
an explicit port other than 443 is canonical), each server is started with `--external-origin` equal to its own pinned
origin (release mode requires equality; `evalserve.Prepared.Handler` applies the verified deployment's `https` origin
to the evaluator's auth-POST `Origin` policy and switches the keyring to the `Secure` `__Host-` cookie itself, so no
flag can make them follow a plain-http spelling) and `--peer-origin` equal to the other's, and the Host policy
compares the browser's `Host` with the pinned `https` origin whatever the listener's scheme. The pinned origin carries
the port, so the browser's `Host` must carry it too: `eval.odys.test:8443` is the origin, `eval.odys.test` alone (port
443) is another and is refused by the front and by the backend. The terminator must therefore pass `Host` through
unchanged.

For a local replay the terminator is `cmd/odys-local-tls-proxy` (`internal/localtls`, standard library only): a
one-shot disposable authority constrained to `.test` whose key is never written, one certificate per hostname, each
leaf verified at load to chain cryptographically to the exact `ca.pem` of its directory (name, constraints, key usage,
`.test` name constraint, P-256 and self-signature of the authority; hostname, single SAN, serverAuth, validity and key
match of the leaf), TLS 1.3 and HTTP/1.1 only, a loopback listener only, one hostname to one loopback backend, a `Host`
that must be the connection's own name at the pinned port (else a constant 421 of the front's own), upgrades refused,
every forwarding header dropped and none added, responses passed through unchanged. It is the only TLS path this repository provides, and it is a
loopback topology: hosted serving stays BLOCKED (D-7, `HOSTED-TOPOLOGY-DESIGN.md`). Tests: `internal/localtls`,
`cmd/odys-local-tls-proxy`, `TestEvalReleaseBehindLocalTLS`, `TestBrainReleaseBehindLocalTLS`,
`web/e2e/local-tls-proxy.spec.ts`.

## Oracle digest incorporation (D-8 interface; not implemented)

D-8 (the source of independently reproduced expected oracle-binary digests) is an operator decision that is **not**
recorded. This section states only the interface a recorded decision would use, so that the decision can be taken
against something concrete. **No digest pin exists, none is committed, and no production digest-pin protocol is
implemented by this section.** Today the exporter pins the arena *source* (revision and tree) and records the
*measured* digests of the private copy it executes in `PROVENANCE.oracle` and `ORACLE.json`; those measurements are
evidence, not expectations (O-2, O-4; D33).

The operator-approved digest set would be one record, held outside the repository and the bundle:

```text
odys.oracle-digests.v1
{"schema":"odys.oracle-digests.v1","arena_revision":<40 hex>,"arena_tree":<40 hex>,
 "binaries":[{"name":"episode-inspect","sha256":<64 hex>},{"name":"episode-archive","sha256":<64 hex>}],
 "approved_by":<operator>,"approved_at":<YYYY-MM-DDTHH:MM:SSZ>}
```

canonical and strictly decoded like every other document of this protocol. Three consumers would verify it, in this
order, and each refuses on mismatch:

1. **Exporter** (`cmd/odys-export`, `internal/oracle.PrivateCopy`): a new flag names the record (never a path inside
   the evidence root, the bundle or the repository). For a `SEALED_EXPORT` the measured sha256 of each private-copy
   binary must equal the record's entry for its name, and the record's revision and tree must equal the source pins;
   `PROVENANCE.oracle` gains `expected_digests_sha256` (the sha256 of the record's canonical bytes). Without the flag
   the SEALED export keeps today's behaviour until D-8 says otherwise.
2. **Release tool** (`internal/releasetool.BundleFacts`, `binding`, `release sign`, `verify`): given the same record
   (`--oracle-digests`), it checks `PROVENANCE.oracle.expected_digests_sha256` against the record and the record's
   revision and tree against the provenance; the binding already commits to `oracle.oracle_record_sha256` and the
   revision and tree, so no binding field changes.
3. **Evaluator trust chain** (`internal/trustconfig`, `internal/evalplane.OpenAt`, check E7): the deployment pins the
   record as a new pinned file kind (`oracle-digests.json`, `deployment.json: oracle_digests_sha256`), read with
   `ReadPinned` under the same custody as the anchor and the binding; at open, `PROVENANCE.oracle.expected_digests_sha256`
   must equal the pinned record's digest and the record's revision and tree the provenance's. The Brain server reads
   nothing of this (it is evaluator-class material).

What the interface deliberately does not do: generate digests (that is the independent reproduction D-8 decides),
accept a digest from the bundle or the evidence copy, or let the exporter pass without the flag once D-8 requires it.
Until D-8 is recorded, `ORACLE.json` stays self-declared (the R1-R5 review package (private) C/F10) and D-8 stays
`BLOCKED_ON_OPERATOR_DIGEST_SOURCE`.

### Two independent reproductions (D-8 protocol proposal; not implemented, not enforced)

**Status.** This subsection is a policy **proposal** for the operator's D-8 decision (the B-1 operator checklist (private) §3,
rows D-8.a–c). Nothing of it exists in code: no production digest pin, no mandatory flag, no change to the release
authority, and **none of the three consumers above enforces any of it today**; they are described in the conditional
because they would have to be built once, and only if, the operator records D-8. `D-8 = BLOCKED_ON_OPERATOR_DIGEST_SOURCE`.

**Why two.** A digest measured by the party that also builds and runs the oracle is self-declared (O-1, C/F10). An
expectation is independent only when a second party, on another machine, from the same pinned source, produces the same
bytes. The record of each reproduction and the rule for turning two records into one approved digest set are:

```text
odys.oracle-build-provenance.v1   (one per reproduction; unsigned by ODYS; the builder's own record)
{"schema":"odys.oracle-build-provenance.v1","builder":<person>,"host_id":<opaque, the builder's>,
 "built_at":<YYYY-MM-DDTHH:MM:SSZ>,"go_version":<the exact `go version -m` toolchain line>,
 "arena_revision":<40 hex, the pinned source commit>,"arena_tree":<40 hex, the pinned arena tree>,
 "build_flags":"-trimpath -mod=readonly",
 "binaries":[{"name":"episode-inspect","sha256":<64 hex>},{"name":"episode-archive","sha256":<64 hex>}]}
```

- **Reproducible provenance.** Each builder checks out exactly the pinned source (`git archive <arena_revision> arena`),
  verifies the tree digest, builds with the pinned Go toolchain and `-trimpath -mod=readonly`, and records the sha256 of
  every binary it produced. Neither builder sees the other's record before writing its own.
- **Digest equality.** The approved digest set `odys.oracle-digests.v1` is valid only when the two records agree on
  `arena_revision`, `arena_tree`, `go_version`, `build_flags` and on every binary digest, byte for byte; it names both
  records' sha256 (`"reproductions":[<64 hex>,<64 hex>]`) so that the set can be traced to the builds that justify it.
- **Stop on mismatch.** Any disagreement is a refusal to approve: no digest set, no third attempt until the cause is
  understood and recorded, and the measured digests of `ORACLE.json` stay evidence only. The same rule would apply to
  every consumer once built (exporter `E_ORACLE_DIGEST_MISMATCH` for a SEALED export, release tool `oracle:` refusal,
  evaluator E7), with no override flag; it does not apply to anything today, because nothing consumes a digest set.

What is **not** proposed: generating the digests inside ODYS, committing a digest set to the repository, trusting a
digest found in the bundle or the evidence copy, or making the flag mandatory before the operator records D-8.
