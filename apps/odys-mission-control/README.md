# ODYS Mission Control

Mission Control is the read-only interface to ODYS records. Two Go servers serve the two planes of an episode from
separate loopback origins, and a React application shows them in six perspectives. It never writes to a record, a
store or a cluster.

| Perspective | Shows |
|---|---|
| World | the observed service topology and its health at the timeline cursor; on the evaluator origin, also the declared world and the fault target |
| Brain | the Brain-safe view: metrics, logs, traces and Kubernetes status, and the Brain's decisions with their evidence |
| AI Observability | the model streams: scores, abstentions and their reasons, and each stream's evidence class |
| Evaluator | on the evaluator origin only: the experiment record, the fault and episode science |
| ODYS Replay | incidents, the time-ordered investigation, decisions and governance verdicts; on the evaluator origin, the independent evaluation |
| Fault Catalog | release-level facts about each fault scenario, from a file shipped with the web build |

## Run it

From the repository root, `./odys demo` builds both servers and the web bundle and serves the synthetic demonstration
records ([docs/QUICKSTART.md](../../docs/QUICKSTART.md)). The launcher behind it can also be used directly:

```bash
cd apps/odys-mission-control
(cd web && npm ci --ignore-scripts)
scripts/dev.sh up        # build, generate labelled synthetic bundles outside the repository, start both servers
scripts/dev.sh token     # an evaluator session token for http://127.0.0.2:8741
scripts/dev.sh down
```

`dev.sh` needs no root. It keeps binaries, generated bundles, the evaluator session key, logs and process ids in a
private state directory (`$ODYS_STATE`, by default `${XDG_STATE_HOME:-$HOME/.local/state}/odys-dev`) and refuses one
that is a symbolic link, owned by another user, or below a directory that others can write. It launches only bundles
whose descriptor says `SYNTHETIC_TEST`; each server verifies the bundle again. A scripted synthetic demonstration is in
[docs/DEMO-RUNBOOK.md](docs/DEMO-RUNBOOK.md).

## Guarantees

- **One label per response.** Every response carries exactly one data state from a closed set: `SYNTHETIC`, `REPLAY`,
  `SHADOW`, `LIVE_NOT_VERIFIED`, `UNAVAILABLE` or `NOT_IMPLEMENTED` (`internal/envelope`). `LIVE` is not in the set.
  Panels without data render no values.
- **Synthetic data is labelled.** The servers refuse a synthetic bundle unless started with `--allow-synthetic`, and
  the interface shows a permanent banner.
- **The Brain-safe server never holds evaluator truth.** `odys-brain-server` opens only the Brain partition, has no
  evaluator route, no session key and no evaluator code, and refuses evaluator credentials. A canary bundle with
  planted truth tokens checks that none reaches a Brain-safe response.
- **Separate origins.** The servers listen on `127.0.0.1:8740` and `127.0.0.2:8741` by default (`ODYS_BRAIN_ADDR`,
  `ODYS_EVAL_ADDR`). Browsers send a host's cookies to every port of that host, so the evaluator's session cookie must
  not share a host with the Brain-safe server. Each server answers only its own origin (HTTP 421 otherwise).
- **Read-only.** No write routes; operator actions answer HTTP 501 for every method and role. A non-loopback bind is
  refused unless explicitly allowed. The content security policy is strict and nothing loads from a CDN.

## Serving ODYS records

Both servers can serve verified records of the shared contracts ([contracts/README.md](../../contracts/README.md))
and the Brain-safe views they cite. Nothing is trusted because it is on disk:

| Flag | Loads | Verification | Label |
|---|---|---|---|
| `--odys-records <dir>` (both) | features, scores, decisions, investigation traces, decision sequences | strict JSON, the pinned schema, the cross-field rules (a Go port of `contracts/odys_contracts.py`), the seal recomputed | derived: `REPLAY` only when bound by hash to a verified replayed view; scores `SHADOW`; `SYNTHETIC` only with `--allow-synthetic` |
| `--replay-index <file>` (both, repeatable) | an evidence pack's Brain-view index, or a fixture provenance file | each listed view re-hashed and checked by the Brain-view verifier | `REPLAY` |
| `--eval-records <dir>` (evaluator only) | decision evaluations | schema, and served only for a verified decision seal | the decision's label |
| `--governance <dir>` (both) | governance verdicts | content hash, bound to a verified decision with the same id and label; served as an allowlisted projection | the decision's label |

For each decision the server re-runs the score admission gate at the decision's cutoff and compares the result with
the scores the Brain recorded as used and rejected. Refused records are listed with a reason at
`/api/v1/brain/odys/index` and never served. `ODYS_RECORDS`, `ODYS_REPLAY_INDEX`, `ODYS_EVAL_RECORDS`,
`ODYS_GOVERNANCE`, `ODYS_SCIENCE_RECORDS` and `ODYS_LIVE_OBSERVATIONS` pass these inputs through `dev.sh`.

The live remediation loop (Brain server only, never in release mode): `--live-observations` takes a campaign's live
root (`<post-seal dir>/live`, one directory per episode written by the live loop, read again at most every 5 s while an
episode runs); `--live-operations-state` projects a cluster's persistent governance state through
`odys govern operations` at most every 15 s while asked; `--connector-state` verifies the connector journal on each
request. A live record whose governance executed its action is labelled `LIVE` only when that journal holds the
executed answer of its decision for the same episode, else `LIVE_NOT_VERIFIED`. `odys ui [up] [--cluster I]` sets all
of them (`ODYS_LIVE_OBSERVATIONS`, `ODYS_LIVE_GOVERNANCE`, `ODYS_CONNECTOR_STATE`, `ODYS_SELF_TELEMETRY`) and the one
approvals root (`ODYS_APPROVALS_DIR`, the root `odys approve|deny` and governance use).

```bash
ODYS_RECORDS="$PWD/../../contracts/examples" \
ODYS_REPLAY_INDEX="$PWD/../../factory/tests/fixtures/brainview_episodes/PROVENANCE.json" scripts/dev.sh up
```

## Tests

```bash
umask 022 && go test ./...         # Go packages; 26 tests need root and are declared skips elsewhere
(cd web && npx vitest run)         # web unit tests
sudo scripts/verify.sh             # the full gate: audits, Go with race detection, isolation under real users, Playwright
```

`./odys check --profile export` runs the `mission-control-api` item from the repository root. A skipped security step
makes `verify.sh` fail, never pass.

## Layout

```text
api/                   OpenAPI 3.1 contract and JSON Schemas of every route
cmd/odys-brain-server  the Brain-safe server
cmd/odys-eval-server   the evaluator server (session keys and tokens)
cmd/odys-export        read-only exporter: evidence copy to a two-partition bundle
cmd/odys-approve       offline Ed25519 approval tool for exports
cmd/odys-release       offline release tool: keysets, evaluator bindings, deployment pins
cmd/odys-local-tls-proxy  loopback-only TLS front for a local replay
internal/              envelope (labels), brainserve, evalserve, odysrec (record verification), leakscan, export,
                       archive, approval, release, authz, httpx and the other server packages
testsrc/gen            deterministic generator of labelled synthetic bundles (outputs are never committed)
web/                   React 19, TypeScript and Vite application; e2e/ holds the Playwright specs
scripts/               dev.sh (launcher), verify.sh (gate), isolation tests, bundle isolation
```

## Reference documents

| Document | Content |
|---|---|
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | data path, bundle format and stores |
| [docs/SECURITY-MODEL.md](docs/SECURITY-MODEL.md) | plane separation, operating-system trust model, authentication, HTTP hardening |
| [docs/EXPORT.md](docs/EXPORT.md) | exporter, operator approval, verification chain, refusal codes |
| [docs/RELEASE-PROTOCOL.md](docs/RELEASE-PROTOCOL.md) | release attestation of a final bundle |
| [docs/DEMO-RUNBOOK.md](docs/DEMO-RUNBOOK.md) | the synthetic demonstration, scripted |
| [docs/REPLAY-RUNBOOK.md](docs/REPLAY-RUNBOOK.md) | serving a sealed evidence bundle (needs private evidence) |
| [docs/HOSTED-TOPOLOGY-DESIGN.md](docs/HOSTED-TOPOLOGY-DESIGN.md) | what a hosted deployment would need; not implemented |

These reference documents were written during development and use internal review codes; the repository-level
documents in [docs/](../../docs/) are the maintained description.
