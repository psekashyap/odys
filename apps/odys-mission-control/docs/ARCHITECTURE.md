# ODYS architecture

## Data path

```text
 (operator-approved, off-VM, between cases)              (the cloud development environment / approved dev compute / future separate host)
 sealed case copy --> odys-export (G2) --> ODYS bundle --+--> odys-brain-server  opens brain/ only (os.Root)   :8740
                                                          +--> odys-eval-server   opens brain/ + evaluator/     :8741
                                                                    | HMAC session, evaluator role
 Browser (one origin per deployment, no Kubernetes access, no credentials)
```

An ODYS bundle has two physically separate partitions, each sealed by its own `SHA256SUMS`, plus a root `BUNDLE.json`
that binds the two seals:

```text
BUNDLE.json                      odys.bundle.v1
brain/SHA256SUMS
brain/BRAIN-MANIFEST.json        odys.brain.manifest.v1   episode ids only, sorted
brain/episodes/<ep>/EPISODE.json odys.brain.episode.v2    window, completeness, counts, chunk indexes
brain/episodes/<ep>/metrics.json odys.brain.metrics.v1    every metric series
brain/episodes/<ep>/kubernetes.json odys.brain.kubernetes.v1
brain/episodes/<ep>/logs-NNNNN.json   odys.brain.logs-chunk.v1   <= 5000 log records (writer: 1000), time order
brain/episodes/<ep>/spans-NNNNN.json  odys.brain.spans-chunk.v1  <= 5000 spans (writer: 1000), (start, trace, span) order
brain/episodes/<ep>/traces-NNNNN.json odys.brain.spans-chunk.v1  the same spans, (trace, start, span) order
evaluator/SHA256SUMS
evaluator/EVAL-MANIFEST.json     odys.eval.manifest.v1    cases, slots, arms
evaluator/episodes/<ep>.json     odys.eval.episode.v1     experiment truth + declared world
```

A partition is opened through `os.Root` and verified completely before anything is served. The checks are:

- every file is listed in `SHA256SUMS`;
- every listed file exists and matches its digest;
- no symlinks;
- the `SHA256SUMS` digest equals the one in `BUNDLE.json`.

Brain records are arena.brainview.v1 field for field with window-relative time, chunked so that no process holds a
whole episode (G4.2, `internal/brainplane/chunked.go`). At start the Brain store decodes every file once, one chunk at
a time, with unknown fields refused. Every value is re-checked against the same closed vocabularies as
`arena/internal/brainview`, and a test (`TestVocabularyParity`) pins that parity against arena's source. The store also
checks:

- record order inside and across chunks;
- agreement between the chunk indexes, their files and the header counts;
- that the time-ordered and trace-ordered span chunks hold the same spans (an order-independent digest).

The derivations are computed on the way, one trace at a time. Afterwards it keeps only the headers, the metric series,
the Kubernetes view and the derivations. Log and span pages are decoded on demand through an LRU cache bounded in bytes
and charged to the process memory account. A page is located by binary search over the chunk index and resumed by an
time cursor (`<t_ms>.<seq>`, see `EXPORT.md`). A page can also start at an instant inside the range (`at_s`): it then
carries `prev_cursor`, which resumes the other way with `order=desc`, so a client loads both directions from the cursor
(G4.5). A `odys.brain.episode.v1` file (one JSON per episode) is refused as `E_UNSUPPORTED_SCHEMA`. Every Brain
episode of a bundle must share one window shape, so shape cannot reveal the arm.

## Trust boundaries (current, G4 accepted)

```text
 OPERATOR COMPUTE (never the Day 9 VM)                                     ║ trust boundary: signature
                                                                           ║
  isolated evidence copy ─────┐        odys-approve (Ed25519, offline) ────╫──► signed approval
  ODYS-EVIDENCE-ROOT.json     │        operator key: 0600, never in git    ║    binds case, records, seals,
  (scopes; authorizes nothing)│        trust anchor + pinned sha256        ║    archives, destination,
                              ▼        (outside evidence, output, repo)    ║    classification, oracle
                        odys-export ◄──────────────────────────────────────╝
                         │  read-only (os.Root); default-deny classification; stage seals; CP6 archives;
                         │  strict records; identity chain; balanced case; truth-token leak scan
                         │        ║ trust boundary: independent oracle
                         ├───────►║ pinned arena episode-archive / episode-inspect (built off-repo from
                         │        ║ 614ed667, run only on ODYS-owned scratch copies): verdict + byte parity
                         ▼
   bundle ── BUNDLE.json (binds both seals; kind decided from provenance: SYNTHETIC_TEST | SEALED_EXPORT)
          ├─ brain/      SHA256SUMS  Brain-safe only: window-relative time, no case/slot/seed/digest ids
          └─ evaluator/  SHA256SUMS  truth, Q01, DQ, case, provenance, APPROVAL.json
═══════════════════════════ trust boundary: kernel (uid/gid, isolate-bundle.sh) ═════════════════════════
 SERVING HOST
   odys-brain-server  uid odys-brain {odys-brainread}     odys-eval-server  uid odys-eval {odys-eval, odys-brainread}
   opens brain/ only; evaluator/ → EACCES (self-test)     opens both; re-verifies the approval (SEALED_EXPORT)
   no key, no session code, no evaluator code             session key 0400; durable revocation store
═══════════════════════════ trust boundary: authentication (evaluator only) ═════════════════════════════
   :8740 loopback, GET/HEAD, no auth                      :8741 loopback; HMAC session cookie (HttpOnly,
   (holds only Brain-safe data)                           SameSite=Strict); exact Origin on auth POSTs; rate limits
          ▼                                                       ▼
   Brain-role browser (never calls evaluator routes)      Evaluator-role browser
```

Each crossing and its enforcement:

| Crossing | Enforced by | Documented in |
|---|---|---|
| Evidence copy → exporter | `os.Root`, physical-path checks, default-deny classification, refusal on the first failure | `EXPORT.md` |
| Approval → production export | Ed25519 signature over every consumed byte, verified against a pinned trust anchor; TEST keys never authorize | `EXPORT.md` § Operator approval |
| Archive format → ODYS | pinned-oracle verdict parity and Brain byte parity on scratch copies | `EXPORT.md` § Oracle parity mapping |
| Brain partition ↔ evaluator partition | separate seals; leak scan before sealing; Brain process import boundary; `os.Root`; kernel EACCES | `SECURITY-MODEL.md` |
| Browser → evaluator data | HMAC session, durable revocation, exact Origin, constant error bodies, rate and size bounds | `SECURITY-MODEL.md` § Authentication |

## Integration status (G4 accepted; B-1 pending)

| Source | Status | How ODYS uses it |
|---|---|---|
| `arena.brainview.v1` (archive member `brain/brainview.json`) | Verified interface | Format mirrored field for field. Verified by streaming (G4.1) and projected into chunked `odys.brain.episode.v2` (G4.2). Parity with `episode-inspect --brain-safe` is proven on labelled synthetic archives; real-archive parity is PENDING (B-1). |
| `day9.factory.catalogue.v1` (the sealed C13 catalogue v0016 and its `SHA256SUMS`: private records, not in this repository) | Verified, committed, sealed in the private repository | Served as `REPLAY` after seal verification against its `SHA256SUMS`. Host paths are redacted. |
| DQ v4 `dq.json` and eligibility | Verified format; parser implemented (`internal/science`) | Shape pinned against the real committed outputs in `arena/internal/factory/externaldq/testdata`. Shown as `SYNTHETIC` on exported synthetic bundles; no real instance has been exported. |
| Q01 verdicts, CASE-RESULT, experiment truth, dataset manifest, world, guard ledger, CP6 archives | Verified formats; reader, parsers and exporter implemented (G2) | `SYNTHETIC` on exported synthetic bundles. `UNAVAILABLE (REQUIRES_SEALED_EVIDENCE)` on the G1 synthetic bundle, and for real data until an operator-approved export exists (B-1). |
| arena-prometheus (Day 9 cluster) | Deployed, no ODYS live check | `LIVE_NOT_VERIFIED`. No values are shown. |
| ODYS Brain records: sealed decisions and sequences, investigation traces, governance verdicts, SHADOW model streams, decision evaluations | Produced by ODYS (`apps/odys-brain`, `ops/factory/v2/governance.py`, the evaluator plane) and verified on load (`internal/odysrec`) | Served by the ODYS Replay and Evaluator panels when ODYS records are given; the matching capability cards are listed as "served by" those panels. |
| Governed live operations (`odys.live-operation.v1`) | Produced by governance on the operator's live path, which stays closed | `LIVE_NOT_VERIFIED`, and refused in release mode. |
| Incident clustering, human approvals, model health, drift, inference telemetry and logs, score distributions, model comparison | No producer exists | `NOT_IMPLEMENTED` with a versioned contract (`api/schemas`). |

## Derivations on the Brain plane

These are computed only from one Brain episode. The formula is named in each response's `source.derivation`:

- **Topology:** edge `parent(span).service -> span.service`, binned by span start.
- **Health:** rate of `http_requests_total`, 5xx ratio, and Prometheus-style `histogram_quantile(0.95)` over bucket
  increases.
- **Gaps and resets:** undefined values stay `null`, and counter resets count the new value.
- **Display status thresholds** (error ≥ 5% critical, ≥ 1% or p95 ≥ 3× the service's own baseline degraded) are
  presentation only. They are stated in the UI legend and are never detections.

## Future Brain integration

Every future capability is a stable route plus a JSON Schema. Today each route answers `NOT_IMPLEMENTED`, and the panel
renders that contract. Attaching a real producer changes the route's provider, not the UI. Evaluator scoring of Brain
outputs (`odys.*.evaluation.v1`) is evaluator-only and commit-then-reveal: an output is scored only after its
`decision_sha256` is frozen.

**Provider seam (G3).** `internal/providers` defines the read-only Brain-plane interfaces (`ModelRegistry`,
`ModelHealthSource`, `DetectionSource`, `IncidentSource`, `RCASource`, `ExplanationSource`, `DecisionSource`,
`SafetySource`) and one record type per contract, pinned field for field to `api/schemas` (`TestRecordsMirrorSchemas`).
Records reference evidence only through BrainView digests and JSON pointers and carry no truth, fault, family,
actuator, case, slot or seed field (`TestNoTruthFields`); the package cannot depend on evaluator code
(`TestProvidersIsolatedFromEvaluator`). Evaluator-side seams live in `internal/evalplane/evaluations.go`:
`FrozenOutputEvaluator` (scoring of frozen outputs) and `LineageSource` (model lineage, which carries training-label
lineage).

| Capability | Route(s) | v1 answer |
|---|---|---|
| Model registry | `/brain/models` | `NOT_IMPLEMENTED odys.model.descriptor.v1` |
| Model health, drift, inference telemetry | `/brain/model-health`, `/brain/drift`, `/brain/inference-telemetry` | `NOT_IMPLEMENTED` |
| Detections, inference logs, anomaly scores | `/brain/detections`, `/brain/inference-logs`, `/brain/anomaly-scores` | `NOT_IMPLEMENTED` |
| Incidents and clusters | `/brain/incidents`, `/brain/incident-clusters` | `NOT_IMPLEMENTED` |
| Root-cause hypotheses, explanations | `/brain/rca-hypotheses`, `/brain/explanations` | `NOT_IMPLEMENTED` |
| Decisions, policy evaluations, decision audit | `/brain/decisions`, `/brain/policy-evaluations`, `/brain/decision-audit` | `NOT_IMPLEMENTED` |
| Safety budgets, approvals, observed recovery | `/brain/safety-budgets`, `/brain/approvals`, `/brain/recovery-evaluations` | `NOT_IMPLEMENTED` |
| Model lineage (evaluator) | `/evaluator/model-lineage` | `UNAVAILABLE NOT_CONFIGURED` |
| Evaluation of frozen outputs (evaluator) | `/evaluator/{detection,rca,xai,decision}-evaluations` | `NOT_IMPLEMENTED` |

No producer is authorized, so nothing is ever fabricated: if a provider offers items, v1 still answers `UNAVAILABLE
PRODUCER_NOT_VERIFIED` and serves none of them (`TestProviderDataIsNeverServedInV1`). A lineage entry claiming
`DEPLOYED` is refused (`LINEAGE_UNVERIFIED`): no deployment verifier exists, so a historical artifact can only ever
be `HISTORICAL_NOT_DEPLOYED`. No model is trained, deployed or run.
