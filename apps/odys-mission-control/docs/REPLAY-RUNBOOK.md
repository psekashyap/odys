# Authentic Day 9 replay: runbook (blocker B-1)

The authentic sealed replay is the mandatory G5 acceptance gate. It has **not** been performed. **B-1 is PENDING and
G5 is BLOCKED_ON_EVIDENCE.**

Rules that hold throughout:
- ODYS never presents synthetic data as genuine.
- ODYS never touches the Day 9 VM.
- Nothing in this runbook may be run until the operator has authorized it (U-1).

Every command and flag below is checked against the `cmd/` and `scripts/` sources at the time of writing. If a flag
is refused, follow the source, not this page.

## 1. What the operator authorizes (U-1)

1. **Which case.** Recommended: one small_sparse case with a Q01-PASS E2 and its E1. Examples are F03 `lr-d2-p14`
   (C13, Q01 v3) or the Production V1 F03 smoke pair.
2. **When.** Only while the factory is at rest, established by the read-only preflight below (F-2), run by the factory
   account on the factory host, and never during an active campaign. It reads only: it takes no lock, calls none of the
   supervisor's own subcommands (`arena_factory.py check` and `status --writer-lock` take `factory/WRITER.lock` and
   `check` writes a file), and treats anything it cannot establish as **not at rest** (an unanswering user bus or a
   failing `pgrep` is a STOP, never proof of inactivity). Paths are the supervisor's own (`ops/factory/supervisor/arena_factory.py`:
   `FACTORY/campaigns/<campaign>/STATE.json`, `FACTORY/campaigns/batches/<batch>/BATCH-STATE.json`,
   `FACTORY/campaigns/<campaign>/EVENTS.jsonl`, `…/cases/<case>/CASE-RESULT.json`, the live root
   `<ROOTS>/<case>/control/RUN.lock`). No ODYS binary runs on the VM; this block is plain shell.

   ```sh
   # --- Day 9 read-only preflight: begin (factory account, factory host; reads only; any doubt is a STOP)
   set -u
   : "${CAMPAIGN:?campaign id}" "${BATCH:?batch id}" "${CASE:?case id}"
   FACTORY="$HOME/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/factory"
   ROOTS="$HOME/day9-live-roots/LOCAL-RESEARCH-V1"
   stop() { echo "STOP: $*" >&2; exit 1; }
   # 1. no factory unit is active; an unanswering user bus proves nothing and stops
   units="$(systemctl --user list-units 'lr-*' 'arena-factory-*' --all --no-legend --plain 2>&1)" || stop "systemd user bus unavailable: $units"
   grep -Eq '^[^ ]+ +[^ ]+ +(active|activating|deactivating|reloading)' <<<"$units" && stop "a factory unit is not inactive: $units"
   # 2. no controller, supervisor, gate or canary process (full argv: comm is truncated to 15 characters)
   procs="$(pgrep -af 'arena-factory-production (d9-run|d9-gatea|d9-resume|run|resume)|arena_factory\.py (supervise|batch-supervise)|arena-gate run|arena-factory-campaign-run|arena-factory-canary')"; rc=$?
   [ "$rc" -eq 1 ] || stop "controller processes present, or pgrep failed (rc $rc): $procs"
   # 3. campaign and batch state at rest, read with python -I (no import path, nothing written, no lock)
   python3 -I - "$FACTORY/campaigns/$CAMPAIGN/STATE.json" "$FACTORY/campaigns/batches/$BATCH/BATCH-STATE.json" <<'PY' || stop "controller state is not at rest"
   import json, sys
   rest = {"COMPLETE", "HALTED", "STOPPED", "AWAITING_REVIEW", "REFUSED"}
   for p in sys.argv[1:]:
       with open(p) as f:
           d = json.load(f)
       if d.get("phase") not in rest or d.get("supervisor_pid"):
           print(f"{p}: phase={d.get('phase')!r} supervisor_pid={d.get('supervisor_pid')!r}")
           sys.exit(1)
   PY
   # 4. no pending case: a CASE_START without its CASE-RESULT.json, or a RUN.lock under the live root, is a case in flight
   python3 -I - "$FACTORY/campaigns/$CAMPAIGN" <<'PY' || stop "a case is pending in $CAMPAIGN"
   import json, os, sys
   cdir = sys.argv[1]
   started = set()
   with open(os.path.join(cdir, "EVENTS.jsonl")) as f:
       for line in f:
           line = line.strip()
           if not line:
               continue
           try:
               e = json.loads(line)
           except ValueError:
               continue  # a torn last line is tolerated on a lock-free read; it is never evidence of rest
           if e.get("kind") == "CASE_START":
               started.add(e.get("case"))
   pending = [c for c in started if not os.path.exists(os.path.join(cdir, "cases", str(c), "CASE-RESULT.json"))]
   if pending:
       print("CASE_START without CASE-RESULT: " + ", ".join(sorted(map(str, pending))))
       sys.exit(1)
   PY
   [ ! -e "$ROOTS/$CASE/control/RUN.lock" ] || stop "$ROOTS/$CASE/control/RUN.lock exists"
   [ -f "$FACTORY/campaigns/$CAMPAIGN/cases/$CASE/CASE-RESULT.json" ] || stop "$CASE has no CASE-RESULT.json: not sealed"
   echo "preflight: factory at rest; $CASE sealed"
   # --- Day 9 read-only preflight: end
   ```

3. **Who copies.** The operator, as an account with read-only access to the roots (never `sudo`), with a copy that
   writes nothing at the source. The documented form is
   `rsync -rlt --no-owner --no-group --no-perms --chmod=u=rwX,go= "$SRC/" "$COPY/case/"` (recursive, symlinks kept as
   links, times kept; no devices, no ownership, no source modes: the copy is the operator's, owner-only); the
   prohibited flags are `--delete`, `--delete-*`, `--remove-source-files`, `--inplace`, `--link-dest` (or any
   `--*-dest` pointing into the roots) and `--fuzzy`. The destination lies outside every protected root. Before and
   after the copy the operator records a metadata listing of the copied subtree at the source,
   `find "$SRC" -printf '%T@ %s %m %p\n' | sort | sha256sum`, and the two digests must be identical (the operator's own
   H26-style proof that the copy wrote, renamed, chmod-ed or touched nothing; the factory's H26 digest covers exactly
   path, type, size, mode and mtime). Pin the catalogue version first: `readlink -f "$FACTORY/catalogue/CURRENT"`,
   recorded before the copy and re-read after it.
   - No ODYS process runs on the VM; no `git` command runs in any protected checkout; `episode-inspect` and every other
     arena writer stay off the live root (`NewLocalStore` creates directories).
   - No lock is taken; none of the supervisor's subcommands is called.
   - Nothing is written under `LR/`, the live roots or any protected build tree. The exporter's refusal of a path
     containing `day9-live-roots`, `day9-ops`, `LOCAL-RESEARCH-V1` or `autonomous-historical-lab-vm-2` is the second line of
     defence, not the first.
4. **Where everything lives.** On operator-controlled compute, outside any git repository:
   - the evidence copy;
   - the signing key;
   - the trust anchor;
   - the bundle.

   Whether evaluator-private content may enter the cloud development environment is a separate approval. Signing keys never enter GitHub or
   a cloud session.
5. **Which arena revision** pins the oracle (U-9/U-10). The default is the Day 10 baseline `614ed667…`.
6. **Which topology the browser acceptance runs on (D-7, local part).** The signed deployment pins `https` origins, so a
   browser reaches the servers through the **local TLS front** of §3a (loopback only, disposable test authority). That
   is the only accepted way to put a browser on a `SEALED_EXPORT`; a hosted deployment (any interface beyond loopback)
   stays BLOCKED pending its own assessment (`HOSTED-TOPOLOGY-DESIGN.md`). The operator records acceptance of the local
   topology for B-1 as a decision; it is not implied by this page.

## 2. Minimum material per case (both slots `P000001`, `P000002`)

- **Seals:** `episodes/P00000N/SHA256SUMS`.
- **Archive** (`run/archive/episodes/<ep>/`): `archive.tar.zst`, `archive.sha256`, `COMPLETE`.
- **World:** `run/world-artifacts/worlds/materialized-*.json`.
- **Dataset and journal:** `run/dataset/<ep>.json` and `run/journal/<ep>/*.json`.
- **Prometheus export:** `prometheus-export/*`.
- **Guard:** `state/GUARD-LEDGER.jsonl` and `state/GUARD-RESULT.json`.
- **Evaluator-private:** `evaluator-private/P00000N/{q01/Q01-VERDICT.json, external-dq/out/dq.json, experiment-truth/<ep>.json}`.
- **Records:** `CASE-RESULT.json`, the `CATALOGUE.json` version that contains the case (with its `SHA256SUMS`), and the
  selection disclosure.

The copy root holds an operator-written `ODYS-EVIDENCE-ROOT.json` (`odys.evidence-root.v1`). It scopes the exporter
to the copy; it authenticates nothing (`EXPORT.md`).

## 3. Steps (operator compute; not the Day 9 VM)

**Variables.** Every variable below is assigned here and nowhere else; each directory is the operator's, private,
outside any git checkout (the key tools refuse a checkout or a shared directory). Three key directories are distinct
and never shared: the operator's approval key (`$KEYS_OPERATOR`, operator compute), the Release Authority's keys
(`$KEYS_RA`, the offline ceremony machine only; it never meets the serving host) and the evaluator's session key
(`$KEYS`, root-owned on the serving host, readable by the evaluator account only).

```sh
ODYS="$(git -C . rev-parse --show-toplevel)/apps/odys-mission-control"   # the reviewed checkout (read; nothing is written into it)
BIN="$HOME/odys-private/bin"                                               # built binaries
SCRATCH="$HOME/odys-private/scratch"                                        # oracle build (ODYS_ORACLE_DIR)
COPY="$HOME/odys-private/copy"                                              # the read-only evidence copy (§2; ODYS-EVIDENCE-ROOT.json)
WORK="$HOME/odys-private/work"                                              # plan, approval, the exported bundle before installation
ANCHORS="$HOME/odys-private/anchors"                                        # the approval anchor (pinned by the deployment)
KEYS_OPERATOR="$HOME/odys-private/keys-operator"                            # the operator's approval key (never the serving host)
KEYS_RA="<ceremony machine only>"                                            # Keyset Authority and RELEASE keys (RELEASE-PROTOCOL.md)
BUNDLE=/var/lib/odys/bundle                                                  # the installed bundle (root-owned ancestors; F-3)
KEYS=/var/lib/odys/keys                                                      # the evaluator's session key directory (root:odys-eval 0750)
STATE=/var/lib/odys/state                                                    # the evaluator's revocation store (odys-eval 0700)
WITNESS=/var/lib/odys/witness                                                # the session witness: root-owned, evaluator-readable (CC-CP8-1)
PRIV="$HOME/odys-private/replay"                                            # TLS material, the dedicated browser profile and its NSS store
NSSDB="$PRIV/home/.pki/nssdb"                                               # the dedicated profile's trust store, never the user-wide one
install -d -m 0700 "$BIN" "$SCRATCH" "$COPY" "$WORK" "$ANCHORS" "$KEYS_OPERATOR" "$PRIV" "$PRIV/home" "$PRIV/profile"
```

```sh
cd "$ODYS"
go build -trimpath -o "$BIN/" ./cmd/odys-export ./cmd/odys-approve ./cmd/odys-brain-server ./cmd/odys-eval-server \
  ./cmd/odys-release ./cmd/odys-local-tls-proxy
ODYS_ORACLE_DIR="$SCRATCH/oracle" scripts/build-oracle.sh      # pinned arena oracle, built outside the repository

# 1. Operator key and trust anchor (once). Record the printed anchor sha256 in operator configuration,
#    apart from the anchor file.
"$BIN/odys-approve" keygen --operator "<name>" --key-out "$KEYS_OPERATOR/operator.key" --anchor-out "$ANCHORS/anchor.json"

# 2. Plan: verify the copy and print the manifest of every byte the export will consume. Writes nothing.
"$BIN/odys-export" --evidence-root "$COPY" --case "$COPY/case" --case-result "$COPY/records/CASE-RESULT.json" \
  --disclosure "$COPY/records/SELECTION.json" --oracle-bin "$SCRATCH/oracle/bin" --plan-sources > "$WORK/consumed.json"

# 3. Review the plan, then sign an approval bound to it, the destination, the classification and the oracle.
"$BIN/odys-approve" sign --key "$KEYS_OPERATOR/operator.key" --out "$WORK/approval.json" \
  --approval-id "<id>" --statement "<what is approved, in words>" \
  --evidence-root "$COPY" --case "$COPY/case" --case-result "$COPY/records/CASE-RESULT.json" \
  --disclosure "$COPY/records/SELECTION.json" --consumed-sources "$WORK/consumed.json" \
  --destination "$WORK/bundle" --classification "$ODYS/CLASSIFICATION.json" --oracle-record "$SCRATCH/oracle/ORACLE.json"

# 4. Export. The result is SEALED_EXPORT only if every check passes; otherwise it is refused, never downgraded.
#    The approval binds the destination, so plan, sign and export name the same absolute paths (classification included).
"$BIN/odys-export" --evidence-root "$COPY" --case "$COPY/case" --case-result "$COPY/records/CASE-RESULT.json" \
  --disclosure "$COPY/records/SELECTION.json" --oracle-bin "$SCRATCH/oracle/bin" --out "$WORK/bundle" \
  --approval "$WORK/approval.json" --trust-anchor "$ANCHORS/anchor.json" --trust-anchor-sha256 "<pinned sha256>" \
  --classification "$ODYS/CLASSIFICATION.json"

# 5. Installation, isolation, then the evaluator's key and state (root; F-3, CC-CP8-1). Custody requires every
#    ancestor of the bundle and of the session key to be root-owned and unwritable by group and others, the key
#    owned by the evaluator account, and the witness in a root-owned directory the evaluator can read but never
#    write; so the order is: root-owned tree, byte-identical copy, isolate-bundle (accounts and ownership), then the
#    key, the store directory and the witness directory.
sudo install -d -m 0755 -o root -g root /var/lib/odys
sudo cp -a "$WORK/bundle" "$BUNDLE" && sudo diff -r "$WORK/bundle" "$BUNDLE"       # the installed copy is byte-identical
sudo scripts/isolate-bundle.sh "$BUNDLE"                                           # creates odys-brain, odys-eval, odys-brainread; no key yet
sudo install -d -m 0750 -o root -g odys-eval "$KEYS"
sudo "$BIN/odys-eval-server" new-key --key-file "$KEYS/eval.key"                   # refuses a checkout or a shared directory
sudo chown odys-eval:odys-eval "$KEYS/eval.key" && sudo chmod 0400 "$KEYS/eval.key"
sudo install -d -m 0700 -o odys-eval -g odys-eval "$STATE"                         # the revocation store lives here
sudo install -d -m 2750 -o root -g odys-eval "$WITNESS"                             # root writes the witness; setgid gives it the evaluator's group

# 6. Serve, each server under its own uid. No --allow-synthetic. The Brain server always enforces
#    OS isolation for SEALED_EXPORT, and serves it only under the release pinned by the root-owned
#    deployment configuration (--deployment; see below), from the exact released web build. Each server
#    is told its own pinned https origin (--external-origin; in release mode it must equal the deployment's,
#    and the evaluator's handler applies the deployment's https origin and the Secure cookie whether or not
#    the flag is given) and the other's
#    (--peer-origin). The listeners stay plain HTTP on loopback; the browser reaches them through the
#    local TLS front of §3a.
#    Each server is started in the background and its pid recorded, so the teardown of §3a g can stop exactly it
#    (or use the service manager, and its stop).
sudo setpriv --reuid odys-brain --regid odys-brain --init-groups --no-new-privs --reset-env -- \
  "$BIN/odys-brain-server" --bundle "$BUNDLE" --web-dir "$ODYS/web/dist" --deployment /etc/odys \
  --addr 127.0.0.1:8740 --assert-unreadable "$KEYS/eval.key" \
  --external-origin https://brain.odys.test:8443 --peer-origin https://eval.odys.test:8443 & BRAIN_PID=$!
sudo setpriv --reuid odys-eval --regid odys-eval --init-groups --no-new-privs --reset-env -- \
  "$BIN/odys-eval-server" serve --bundle "$BUNDLE" --web-dir "$ODYS/web/dist" --deployment /etc/odys \
  --addr 127.0.0.2:8741 --key-file "$KEYS/eval.key" --revocation-file "$STATE/revocations" --reset-sessions \
  --external-origin https://eval.odys.test:8443 --peer-origin https://brain.odys.test:8443 & EVAL_PID=$!
```

## 3a. Local HTTPS replay topology (loopback only; not a hosted deployment)

**Why (N-5).** `release.CredentialHost` accepts `https` origins only, so the deployment, the release and the servers'
Host policies name `https://brain.odys.test:8443` and `https://eval.odys.test:8443`, while both servers listen over
plain HTTP on loopback. Real TLS transport is added in front of them by `odys-local-tls-proxy` (`internal/localtls`):
a loopback-only TLS terminator with a one-shot disposable test authority. The verifier is not weakened to accept
`http`, no pin stands in for transport, and the servers' release verification and Host policy are untouched: the
front passes the browser's `Host` through unchanged, and each backend answers its own pinned `https` origin only.

What it is **not**: a hosted deployment. It listens on `127.0.0.1` only, issues certificates for names under the
reserved `.test` domain only, never writes its authority key, adds no HSTS, trusts and forwards no forwarding header,
and does not close the loopback trust boundary (a local process can still send a forged `Host` to the plain backends,
exactly as before). Hosted serving stays **BLOCKED (D-7)**; see `HOSTED-TOPOLOGY-DESIGN.md`.

Prerequisites on the operator's workstation: the two names map to loopback (`/etc/hosts`), and the browser can import
a certificate authority (Chromium on Linux reads the NSS database, `libnss3-tools`; other browsers have their own
import).

```sh
# a. Names to loopback, once (operator workstation); idempotent, and removed again at teardown (g).
grep -qxF '127.0.0.1 brain.odys.test eval.odys.test' /etc/hosts || echo '127.0.0.1 brain.odys.test eval.odys.test' | sudo tee -a /etc/hosts >/dev/null

# b. The disposable authority and one certificate per name (private 0700 directory outside any git checkout;
#    the authority key is never written; validity at most 168h). The output begins with
#    "DISPOSABLE LOCAL TEST CA (NOT FOR PRODUCTION; ...)" and ends with "ca-key discarded"; the printed
#    ca-sha256 (hex) and ca-fingerprint-sha256 (the certificate viewer's colon form) are one digest.
"$BIN/odys-local-tls-proxy" issue --out "$PRIV/tls" --host brain.odys.test --host eval.odys.test --validity 24h | tee "$PRIV/tls-issue.txt"
CA_SHA256="$(awk '/^ca-sha256 /{print $2}' "$PRIV/tls-issue.txt")"

# c. Trust the authority in a DEDICATED browser profile only (never the user-wide store: "$HOME/.pki/nssdb" is read
#    by every Chromium profile of the account). The profile's HOME is $PRIV/home; its NSS store is $NSSDB.
install -d -m 0700 "$PRIV/home/.pki" "$NSSDB"
certutil -N -d "sql:$NSSDB" --empty-password
certutil -A -d "sql:$NSSDB" -t 'C,,' -n odys-local-test-ca -i "$PRIV/tls/ca.pem"
# --- trusted-anchor check: begin (executable; the trusted anchor must be exactly the issued authority, F-1)
got="$(certutil -L -d "sql:$NSSDB" -n odys-local-test-ca -a | openssl x509 -outform DER | sha256sum | cut -d' ' -f1)"
[ -n "$got" ] && [ "$got" = "$CA_SHA256" ] || { echo "STOP: trusted anchor is not the issued authority" >&2; false; }
# --- trusted-anchor check: end
grep '^ca-fingerprint-sha256 ' "$PRIV/tls-issue.txt"   # the colon form to compare, by eye, with the browser's certificate viewer

# d. The ceremony names the https origins, port included (§"Release ceremony"): the deployment pins
#    --brain-origin https://brain.odys.test:8443 --evaluator-origin https://eval.odys.test:8443.

# e. The front: TLS 1.3 on loopback, one hostname to one backend, the browser's Host preserved,
#    every forwarding header dropped, upgrades refused, nothing added. serve verifies that each certificate
#    chains cryptographically to the exact ca.pem of the directory (an issuer name alone proves nothing).
#    serve also checks the directory itself at start (a real 0700 directory owned by the account, no symlink) and reads
#    every file without following a link (F-5). Run it as an unprivileged account; its pid is recorded for g.
"$BIN/odys-local-tls-proxy" serve --listen 127.0.0.1:8443 --cert-dir "$PRIV/tls" \
  --route brain.odys.test=http://127.0.0.1:8740 --route eval.odys.test=http://127.0.0.2:8741 & FRONT_PID=$!

# f. Browser acceptance in the dedicated profile: https://eval.odys.test:8443/ (sign in; the cookie is the Secure
#    __Host-odys_session) and https://brain.odys.test:8443/ (no cookie is ever sent there). The tab's certificate
#    must show the issuer "ODYS LOCAL TEST CA - NOT FOR PRODUCTION" and the fingerprint of the
#    ca-fingerprint-sha256 line. The URL carries the port: https://eval.odys.test/ (port 443) is another origin and
#    is refused (421) by the front and by the backend.
HOME="$PRIV/home" chromium --user-data-dir="$PRIV/profile" https://eval.odys.test:8443/

# g. Teardown, when the acceptance is recorded: stop the front and both servers, remove the authority from the
#    dedicated profile's trust store, remove the names from /etc/hosts, and destroy the disposable material. Keep
#    only the audit record (digests, the tls-issue.txt lines, screenshots of the certificate viewer) the operator
#    decided to retain.
kill "$FRONT_PID"; sudo kill "$BRAIN_PID" "$EVAL_PID"                        # or the service manager's stop
certutil -D -d "sql:$NSSDB" -n odys-local-test-ca                            # the profile trusts nothing of this any more
certutil -L -d "sql:$NSSDB" | grep -c odys-local-test-ca                      # must print 0
sudo sed -i '/^127\.0\.0\.1 brain\.odys\.test eval\.odys\.test$/d' /etc/hosts  # the names resolve nowhere again
find "$PRIV/tls" -type f -name '*-key.pem' -exec shred -u {} +               # leaf keys gone
rm -rf "${PRIV:?}/tls" "${PRIV:?}/home" "${PRIV:?}/profile"                   # certificates, trust store and profile gone
```

What this topology proves, and how it is tested: the browser validates the certificate (an untrusted profile is
refused with `ERR_CERT_AUTHORITY_INVALID`; the trusting profile sees TLS 1.3 from the test authority), the front routes
by the name the TLS connection was opened for at the pinned port (any other `Host`, the port-free or `:443` spelling,
a foreign port and the listener address included, is a constant 421 from the front; an unknown name ends at the
handshake; plain HTTP to the TLS port is refused), the evaluator sign-in sets exactly one `Secure`, `HttpOnly`,
`SameSite=Strict`, host-only `__Host-odys_session` cookie and only for the pinned `https` `Origin` with `Sec-Fetch-Site`
`same-origin`, sign-out revokes it server-side, no request to the Brain host ever carries a cookie and a forged one is
refused by the Brain server with its own 400 through the front, forwarding headers never reach a backend, and the
release gate's constant 503 passes through once the authority lapses. One thing it does **not** rest on:
`brain.odys.test` and `eval.odys.test` are two origins of one site, so `SameSite=Strict` alone does not keep the
evaluator's cookie off a Brain-origin request to the evaluator host; what keeps the Brain origin out is that the
cookie is host-only (never sent to the Brain host), that the Brain application's CSP (`connect-src 'self'`) stops a
Brain-origin page from even attempting the request, that a cross-origin response is unreadable (no CORS reflection),
and that the auth POSTs require the exact pinned `Origin` (a Brain-origin sign-out is refused with 403 and revokes
nothing). Tests: `internal/localtls` (unit),
`cmd/odys-local-tls-proxy` (the commands above through `run`), `TestEvalReleaseBehindLocalTLS` and
`TestBrainReleaseBehindLocalTLS` (release-mode servers behind the front, tagged, root), and
`web/e2e/local-tls-proxy.spec.ts` (real Chromium trusting the authority through its NSS store; never
`ignoreHTTPSErrors`). Rate limiting is keyed on the connection's remote address, so behind the front every browser
shares one bucket; that is the price of trusting no forwarded header.

Keep apart: **local HTTPS replay** (this section: loopback, disposable authority, an analyst's own workstation, the
only accepted browser path for B-1 once the operator records D-7's local part) and **hosted deployment** (any
interface beyond loopback, a real certificate authority, identity-aware proxies, HSTS, per-user limits: BLOCKED, not
assessed, not implied by anything here).

**Sessions across restarts.** Every start of the evaluator server revokes every earlier session; `--reset-sessions`
is needed once, to create the store (it is refused on an existing, bound store, so a lost or replaced store is noticed).
A restart signs every evaluator out unless the operator wants continuity: after a clean stop, root writes the witness
(`sudo "$BIN/odys-eval-server" witness --revocation-file "$STATE/revocations" --out "$WITNESS/session-witness.json"`, for
example from a service manager's `ExecStopPost`) and the next start adds `--session-witness "$WITNESS/session-witness.json"`.
The witness lives in its own root-owned directory (`$WITNESS`, `root:odys-eval` mode 2750, so the file root writes is
`root:odys-eval` 0640: the evaluator reads it and can never write it), **never beneath the evaluator-owned `$STATE`**:
the server's custody check (`checkWitness`) refuses a witness that is not root-owned, is writable by group or others,
or sits in a directory that is not a root-owned directory unwritable by group and others, and then applies the restart
cutoff. A store that does not match the witness (changed, rolled back, not cleanly stopped) applies the restart cutoff
and logs why. This exact path, under the real `odys-eval` identity (store in an evaluator-owned 0700 directory, witness
in the root-owned directory, continuity across a clean stop, refusal of a witness beneath the evaluator's directory,
cutoff without a witness), is the `witness:` row set of `scripts/isolation-test.sh` (CC-CP8-1). Both servers also take
`--peer-origin` (the other server's origin) when the defaults above are not used; the two must never share a host.
Disclosed as **N-3** (review label; `SECURITY-MODEL.md`, "Sessions"): expired revocations are pruned by the earlier of
the wall clock and the process's own elapsed time, so a forward clock step followed by a correction cannot revive a
sign-out within a run; across runs, continuity exists only under the optional root-owned witness, and without it every
start cuts off. No further change is planned unless a reproducible issue is shown.

**Brain-server release enforcement (H-1 R-3).** For a `SEALED_EXPORT`, `odys-brain-server` requires a root-owned
deployment configuration (`odys.deployment.v1`, proposed `/etc/odys`). That configuration pins a release signed under a
pinned Keyset Authority, and the release names this exact bundle (the sha256 of `BUNDLE.json`), its partition seals and
the digest of the web build. The server:
- refuses to start without `--deployment` and `--web-dir`;
- serves loopback only;
- answers only the deployment's Brain origin;
- stops serving when the authority expires, fails re-verification (SIGHUP, or every provisional 60 s) or detects an
  integrity failure.

**Evaluator-server release enforcement (H-1 R-4).** `odys-eval-server` requires the same deployment configuration for
a `SEALED_EXPORT`, loaded for the evaluator role. Its trust anchor is the one the deployment pins
(`approval-anchor.json`); `--trust-anchor` and `--trust-anchor-sha256` are refused in release mode. The deployment's
evaluator binding (`releases/<id>.eval.json`) must match the bundle's case, episodes, provenance, approval,
classification and oracle identity, and the approval must re-verify against the pinned anchor with an `OPERATOR` key.

**Release ceremony (R-5; the operator's, offline, never in the cloud development environment).** With `odys-release` (`RELEASE-PROTOCOL.md`,
"Offline release tooling"): `ka-keygen` and `release-keygen` on the ceremony machine; `keyset sign` (environment
`PRODUCTION`, operators outside the `odys-test` namespace); `binding --bundle "$BUNDLE" --anchor "$ANCHORS/anchor.json"
--environment PRODUCTION`; `release sign` over the final bundle and the exact `web/dist` with
`--brain-origin https://brain.odys.test:8443 --evaluator-origin https://eval.odys.test:8443` (the origins the local
front of §3a presents; `release sign` re-reads the bundle and refuses a binding whose facts are not the bundle's);
`pin` with the same origins; `verify` with every file, the bundle and the web build; then the printed `install-plan`
is performed by the host administrator as root and checked with `check-installed` for both server identities. No
production key or configuration exists today, and none is created by these documents being written: D-1 to D-4 decide
who performs this and how it is witnessed. The ceremony reads the bundle copy `$WORK/bundle` (byte-identical to the
installed `$BUNDLE`, whose evaluator partition the operator account can no longer read after isolation).

**Distinct host identities (H-2).** The two servers must never share a host. A browser sends the evaluator's host-only
session cookie to every port of its host, so on one machine the evaluator gets its own loopback address (`127.0.0.2`,
or `[::1]`). Behind the local TLS front (§3a), each server has its own `.test` hostname and is started with
`--external-origin` set to it. Each server answers its own origin only: any other `Host` gets a 421, and
`X-Forwarded-Host` is never read. The Brain-safe server must never be reachable under the evaluator's hostname; the
front sends each hostname to exactly one backend and refuses a `Host` that is not the connection's own name.

**What each step guarantees, and its limits:**
- **Export.** `odys-export` verifies the chain in order and refuses on the first failure (full list in `EXPORT.md`):
  - path authorization;
  - default-deny classification;
  - stage seals;
  - CP6 archives;
  - strict record parsing;
  - the identity chain;
  - a balanced case with equal Brain windows;
  - a leak scan of the Brain partition;
  - pinned-oracle parity;
  - every approval binding against the bytes actually read.
- **Size cap.** A real BrainView larger than **64 MiB** is refused (`--max-real-brainview-bytes`). This default stays
  unchanged; raising it awaits Command Center acceptance of measured evidence.
- **Startup cost (approved deviation).** Each server verifies every chunk before serving: about 3 s at 0.13 GB and
  about 49 s at 2 GB of BrainView.
- **Evaluator server.** It refuses a `SEALED_EXPORT` without `--deployment`. At startup it re-verifies the copied
  approval against the deployment-pinned anchor as an export-time attestation, checks that the approval binds exactly
  the bundle's archives, and checks the deployment's evaluator binding against the bundle's records.
- **Attestation is not authentication.** A verified approval is an operator attestation checked by signature, and the
  checksums prove integrity from the copy onward. Neither establishes that the source is genuine Day 9 evidence. That
  rests on the operator's custody of the copy.

## 4. G5 acceptance (to be performed; nothing here is done yet)

1. The journey of `DEMO-RUNBOOK.md` performed on the sealed bundle in a real browser, by both roles, through the
   local TLS front of §3a (`https://eval.odys.test:8443`, `https://brain.odys.test:8443`; the certificate issuer shown
   is the disposable test authority). Every panel must show `REPLAY` where a record exists, and there must be no
   SYNTHETIC banner. The catalogue panel is `UNAVAILABLE` in release mode (D35) unless the operator decides otherwise.
2. Recorded hashes:
   - `BUNDLE.json` (the bundle id);
   - the release, keyset and deployment configuration digests;
   - both partition seals;
   - the approval and trust-anchor digests;
   - the oracle `ORACLE.json`;
   - the reviewed source commit.
3. Real-archive oracle parity: 100 %, recorded with the pinned revision.
4. Arm invariance of the real Brain windows confirmed (U-6), or the case refused.
5. Independent code and security review with no open MAJOR finding.
6. Command Center acceptance.

Until then the Independent Evaluator shows `UNAVAILABLE (REQUIRES_SEALED_EVIDENCE)` for Q01 and DQ on the synthetic
demo bundle, and G5 stays `BLOCKED_ON_EVIDENCE`.
