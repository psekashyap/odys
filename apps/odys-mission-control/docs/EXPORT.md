# ODYS export: read-only scientific evidence integration (G2)

`odys-export` turns one completed Day 9 case into an ODYS Evidence Bundle. It
only reads: the source is opened through `os.Root` with read-only handles, and
nothing is created, locked, chmodded or synced in it (tests hash and stat the
whole source tree before and after every export).

```text
odys-export --evidence-root <copy> --case <copy>/case \
            --case-result <copy>/records/CASE-RESULT.json --out <new dir> \
            [--disclosure <copy>/records/SELECTION.json] [--oracle-bin <dir>] \
            [--allow-synthetic] [--protected-root <dir> ...] [--max-*-bytes n]
```

## Authorized source, never inferred

- `--evidence-root` is mandatory. It must be a directory holding
  `ODYS-EVIDENCE-ROOT.json` (`odys.evidence-root.v1`: `authorized_by`,
  `statement`, `copy_of`). This record, written by the operator for an
  isolated copy, is the only thing that authorizes a root. A path's name never
  does.
- Every input (`--case`, `--case-result`, `--disclosure`) is resolved
  physically (`filepath.EvalSymlinks`) and must lie inside the root. Inside the
  case root, any symlink or non-regular file is refused.
- The output must not exist, or must be empty. It must not overlap the
  evidence root, the source, the repository checkout, or any
  `--protected-root`. The evidence root must not overlap a protected root
  either.
- A root whose path names a Day 9 production location (`day9-live-roots`,
  `day9-ops`, `LOCAL-RESEARCH-V1`, `autonomous-historical-lab-vm-2`) is refused as
  an extra safeguard.
- The Day 9 VM and its live evidence are never touched. Copies are made by
  the operator.
- `ODYS-EVIDENCE-ROOT.json` is a self-declared record inside the copy. It
  scopes the exporter to a root; it does **not** authenticate anything. Only
  the signed operator approval below can authorize a production export.

## Operator approval (G3, `internal/approval`)

A source with no synthetic signature is exported only under an offline,
signed operator approval. Nothing else, including matching checksums inside
the copy, makes an evidence tree production-authorized.

- **Pinned anchor identity** (`--trust-anchor-sha256`). The anchor file's
  sha256 must equal a value from operator configuration held apart from the
  anchor (a flag, not a file beside it); `odys-approve keygen` prints it.
  Replacing the anchor, alone or together with an approval signed by the
  replacement's key, is refused.
- **Trust anchor** (`odys.trust-anchor.v1`, `--trust-anchor`). It holds
  operator public keys only (`key_id` = first 16 hex of sha256(public key),
  `operator`, `purpose` OPERATOR or TEST, `not_after`). It is refused when it
  is a symlink, not a regular file, writable by group or others, or lies
  physically inside the evidence root, the output, the repository checkout
  or a `--protected-root`: an anchor shipped with the evidence would vouch
  for itself.
- **Approval** (`odys.evidence-approval.v1`, `--approval`). An Ed25519
  signature over `"odys.evidence-approval.v1\x00"` + the canonical compact
  record. The record must be canonical, have no unknown fields and live at
  most 30 days. It binds:
  - `case_id`
  - `evidence_root_authorization_sha256` (the bytes of
    `ODYS-EVIDENCE-ROOT.json`)
  - `case_result_sha256`, `disclosure_sha256`
  - per slot: the stage `SHA256SUMS` digest and the CP6 archive digest
  - `consumed_sources`: the canonical digest manifest (path and sha256,
    sorted) of **every file the export consumes**: stage seals, stage
    records and the evaluator-private records no stage seal covers
    (experiment truth, DQ, eligibility, Q01). `odys-export --plan-sources`
    verifies the source, writes nothing, and prints this manifest
    (`odys.consumed-sources.v1`) for the operator to review and sign
    (`odys-approve sign --consumed-sources`). Without this binding, an
    altered `eligibility.json` would pass every other check (found by a
    probe in G3); with it, any change, addition or removal is named and
    refused, and the exporter checks again just before sealing.
  - `destination`: the physical output directory
  - `policy`: allowed kind (`SEALED_EXPORT`), `classification_sha256`, and
    the arena revision of the pinned oracle (checked against the oracle's
    `ORACLE.json`, whose binary digests must also match)
- **Checks.** The signature and key are verified before the source is read.
  Every binding is compared with the bytes actually verified, after the
  archives and records are read; every mismatching binding is named.
- **Kind.** A synthetic signature always gives `SYNTHETIC_TEST`; an approval
  on a synthetic source is verified and recorded but never upgrades it.
  Without any signature, the export needs a verified approval signed by an
  OPERATOR key (TEST keys are refused) and the pinned oracle.
- **Record.** `evaluator/PROVENANCE.json` carries `approval` (status,
  approval id, key id and purpose, operator, approval and anchor digests, the
  attestation statement). `evaluator/APPROVAL.json` is the signed file, byte
  for byte. It holds the destination path, so it stays evaluator-only.
- **Evaluator server.** A `SEALED_EXPORT` bundle is served only with
  `--trust-anchor`; the server re-verifies the copied approval and checks it
  binds exactly the bundle's archives. A bundle whose approval no longer
  verifies is refused.
- **Signing.** `odys-approve keygen | sign | verify` runs on operator
  compute. The signing key is written 0600 and never inside a git checkout;
  signing keys never enter GitHub or a cloud session. Tests use generated
  TEST keys in temporary directories, on synthetic sources only.

A verified approval is an operator attestation checked by signature. It is
not proof that the evidence is genuine Day 9 data.

## Verification chain (refuse on the first failure)

1. **Path authorization** (above).
2. **Classification.** Every file of the case root is classified by
   `CLASSIFICATION.json`, which is default-deny. One unmatched path refuses
   the export.
3. **Stage seals.** Each stage `episodes/P%06d/SHA256SUMS` must verify
   completely (`check_sums` semantics). Every consumed stage file must be
   listed in it.
4. **CP6 archives.** Each archive goes through `internal/archive`: arena's
   read path, in arena's order, with streaming digests. The archive digest
   must equal its stage-seal entry.
5. **Records.** Every record is parsed by `internal/science`, which mirrors
   its producer's contract and refuses unknown schemas, unknown fields and
   non-canonical bytes.
6. **Identity chain.** For each slot, these must all agree:
   - archive id and truth seal
   - experiment truth: episode, sequence, mode, seal and fault target
   - dataset manifest: episode, seal, archive digest and BrainView digest
   - materialized world: world bundle digest, recomputed over its files
   - guard ledger namespace
   - DQ identities, and the eligibility stage seal, which must equal the
     stage `SHA256SUMS` digest
   - Q01: episode and actuator
   - the CASE-RESULT slot row: episode, mode, world, and the Q01 digest,
     outcome and non-PASS list
7. **Balanced case.** Exactly one HEALTHY and one CONTROLLED_FAULT episode,
   with equal Brain window lengths. Metric samples must sit on the 15 s grid.
8. **Leak scan.** The Brain partition is scanned for each episode's truth
   tokens in six spellings:
   - archive and episode ids, slot names
   - seals and digests
   - plan, case and campaign ids
   - fault ids, actuators and provider refs
   - absolute window start
   - evaluator vocabulary
9. **Pinned oracle** (`--oracle-bin`). It runs on a scratch copy of each
   archive store. `episode-archive verify` must report VERIFIED for the same
   digest, and `episode-inspect --brain-safe` must be byte-identical to the
   member ODYS verified.

## Bundle kind: decided from provenance only

There is no flag that sets the kind.

- **SYNTHETIC_TEST.** Any synthetic signature makes the bundle
  `SYNTHETIC_TEST`, however valid its bytes are under CP6. The signatures are:
  - the `ODYS-SYNTHETIC-SOURCE.json` marker
  - an authorization by `odys-synth`
  - an `odys-synthetic` campaign or plan id
  - generator `odys-synth`
  - `SYNTHETIC FIXTURE` in a verdict detail

  A synthetic source without `--allow-synthetic` is refused
  (`E_SYNTHETIC_MISLABELED`). Removing one signature does not upgrade it.
- **SEALED_EXPORT.** Requires no synthetic signature, a verified approval
  signed by an OPERATOR key (`E_APPROVAL_REQUIRED`, `E_UNTRUSTED_KEY`
  otherwise), the complete chain above, and the pinned oracle
  (`E_ORACLE_REQUIRED` otherwise).
  - The Brain server will then only start under OS isolation.
  - The evaluator server refuses an evaluator partition readable by other
    users.
  - See `SECURITY-MODEL.md`.

## Refusal codes

| Code | Meaning |
|---|---|
| `E_PROTECTED_SOURCE` | No authorized evidence root, a Day 9 location, an input outside the root, or a root overlapping a protected root |
| `E_OUTPUT_OVERLAP` | Output missing, not empty, or overlapping a source or protected root |
| `E_UNCLASSIFIED_PATH` | A path matches no classification rule (default-deny), or a consumed file is not EVAL-class |
| `E_UNSAFE_SOURCE` | Symlink or non-regular file in the case root |
| `E_STAGE_SEAL_MISMATCH` | A stage file does not match its `SHA256SUMS` |
| `E_UNSEALED_EVIDENCE` | A consumed stage file is not listed in its stage seal |
| `E_MISSING_RECORD` | A required record is absent |
| `E_ARCHIVE_REFUSED` | The CP6 reader refused an archive (the archive category and code are in the detail) |
| `E_RESOURCE_LIMIT` | The input exceeds an ODYS operational budget; the limit is named. Never a corruption verdict |
| `E_RECORD_REFUSED` | A record parser refused a record. Codes underneath: `E_UNSUPPORTED_SCHEMA`, `E_UNKNOWN_FIELD`, `E_NONCANONICAL`, `E_INVALID_RECORD`, `E_Q01_INCONSISTENT`, `E_GUARD_CHAIN_BROKEN`, `E_DIGEST_MISMATCH` |
| `E_IDENTITY_MISMATCH` | Records of one slot disagree on identity |
| `E_UNBALANCED_CASE` | Not exactly one HEALTHY and one CONTROLLED_FAULT slot |
| `E_WINDOW_MISMATCH` | Brain window lengths differ across arms (the length would reveal the arm) |
| `E_STEP_IRREGULAR` | Metric samples off the 15 s grid |
| `E_LEAK_DETECTED` | An evaluator token reached the Brain partition |
| `E_SYNTHETIC_MISLABELED` | Synthetic source without `--allow-synthetic` |
| `E_ORACLE_REQUIRED` | A non-synthetic export without the pinned oracle, or an oracle directory without its `ORACLE.json` build record |
| `E_APPROVAL_REQUIRED` | A source without synthetic signatures and without a signed operator approval |
| `E_APPROVAL_INVALID` | Approval or trust anchor malformed, non-canonical, expired, badly signed, or the anchor held inside the evidence, output or repository |
| `E_APPROVAL_MISMATCH` | The approval binds a different case, root authorization, record, stage seal, archive, destination, classification or oracle revision |
| `E_UNTRUSTED_KEY` | The signing key is not in the trust anchor, has expired, or is a TEST key used for a non-synthetic source |
| `E_ORACLE_MISMATCH` | The oracle did not verify what ODYS verified |

### CP6 archive categories (`internal/archive`)

| Category | Codes |
|---|---|
| `INVALID_ID` | `E_INVALID_ID` |
| `NOT_FINALIZED` | `E_NOT_FINALIZED` |
| `CORRUPT` | `E_DIGEST_MISMATCH`, `E_MARKER_MISMATCH`, `E_MALFORMED_MARKER`, `E_UNKNOWN_MEMBER`, `E_MEMBER_ORDER`, `E_UNSAFE_MEMBER`, `E_TRUNCATED`, `E_CORRUPT_STREAM`, `E_TRAILING_DATA`, `E_MANIFEST_MISMATCH`, `E_NONCANONICAL`, `E_SEAL_MISMATCH`, `E_LIMIT_EXCEEDED` (beyond arena's own contract), `E_IO` |
| `UNSUPPORTED_SCHEMA` | `E_UNSUPPORTED_SCHEMA` |
| `RESOURCE_LIMIT` | `E_LIMIT_EXCEEDED`, with `limit`, `limit_bytes` and `observed_bytes`. CP6-valid input beyond an ODYS budget |
| `IO` | Untyped read failures |

A whole-file digest mismatch takes precedence over any scan error, so a
damaged file is reported as `CORRUPT`, never as `RESOURCE_LIMIT`.

## Oracle parity mapping

Arena's stable error codes (`episode-inspect` / `episode-archive`) map to ODYS
categories. Error strings are never compared.

| Arena code | ODYS category |
|---|---|
| `invalid_episode` | `INVALID_ID` |
| `not_finalized` | `NOT_FINALIZED` |
| `corrupt_archive` | `CORRUPT` |
| `unsupported_schema` | `UNSUPPORTED_SCHEMA` |
| `archive_error` | `IO` |
| exit 0, `result: VERIFIED` | accepted. For a `RESOURCE_LIMIT` case this is the expected divergence: CP6-valid, beyond an ODYS budget |

- **Valid archives:** member bytes (truth, outcome, BrainView), archive digest,
  truth seal, manifest, meta, observation planes and the Brain projection must
  all be identical.
- **Invalid archives:** both implementations must refuse, with the same mapped
  category.
- **Arena's truth schema.** Arena reports a wrong truth schema as
  `corrupt_archive`, so ODYS does too.

**Real-production parity is PENDING (B-1).** No genuine Day 9 archive has
been exported.

## Bundle additions

These are additive; G1 bundles stay valid. Evaluator-only records, in
window-relative time (`t_s`, the Brain plane origin):

| File | Schema |
|---|---|
| `evaluator/records/<ep>/q01.json` | `odys.eval.q01.v1`: the verdict as recorded, never recomputed |
| `evaluator/records/<ep>/dq.json` | `odys.eval.dq.v1`: DQ v4 and eligibility; host paths dropped |
| `evaluator/records/<ep>/phases.json` | `odys.eval.phases.v1`: measured effect and recovery, the latter labelled "Experiment restoration (harness)" |
| `evaluator/records/<ep>/metrics.json` | `odys.eval.metrics.v1`: Prometheus `DERIVED` at 5 s |
| `evaluator/records/<ep>/guard.json` | `odys.eval.guard.v1`: verified guard chain and ticks |
| `evaluator/cases/<case>.json` | `odys.eval.case.v1`: CASE-RESULT slot categories. `LOCAL_RESEARCH_TRAINABLE` is never canonical admission |
| `evaluator/PROVENANCE.json` | `odys.eval.provenance.v1`: sources, seals, identity checks, oracle results, kind decision |

## Unsupported scientific sources (shown as recorded, or not exported)

- **q01c compound verdicts:** parsed and checked; not compound-visualized.
- **Dataset-manifest v6 compound sections** (`compound`, `compound_edges`,
  `drain_checks`, `compound_reads`): kept verbatim, not interpreted.
- **DQ v4c compound requirements:** carried in CASE-RESULT raw fields only.
- **Not exported:** raw observation planes, lr-inspect output, and the Kafka
  offset evaluator series.

## Streaming BrainView verification (G4.1)

The CP6 reader never retains the BrainView member. It streams through
`brainplane.VerifyArenaStream` (an `io.Pipe` beside the tar reader), whose
memory is bounded by the largest single element (`max_element_bytes`,
default 8 MiB), not by the view:

- each element (log, metric series, span, pod, deployment, event, header
  section) is decoded strictly and re-encoded the way `MarshalArenaView`
  encodes it; the sha256 of that canonical stream must equal the member's
  sha256, so the bytes are proven canonical without being held;
- canonical order is checked between adjacent elements with the comparators
  `canonical()` sorts by;
- `Validate`'s rules run per element through one shared `viewValidator`
  (the whole-view `Validate` uses the same code);
- the verdict sits where the whole-view decode sat in the check order, with
  the same precedence (strict-decode error, then schema version, then
  validation or canonical form), so archive categories are unchanged.

Bytes after the view are scanned incrementally in fixed 32 KiB buffers,
never through the JSON decoder and never into a slice, and every byte
reaches the digest. The whole decoder's rule is kept:

- the next non-whitespace byte other than `]` or `}` is trailing data
  (strict);
- anything else after the view is non-canonical.

A 64 MiB tail (whitespace, malformed bytes, or a bracket followed by either)
allocates about 105 KiB in total (`TestLargeTrailingDataIsBounded`). Inside
an archive, a sealed tail stays `E_NONCANONICAL` and an unsealed one is
`E_MANIFEST_MISMATCH` first (`TestLargeBrainViewTailInArchive`).

Equivalence with the whole-view decoder is tested by a mutation corpus and
a fuzz target (`FuzzArenaStream`, also a 30 s gate step). The fuzzer found
three decoder subtleties now mirrored exactly: a missing `schema_version`
is a schema verdict, `json.Decoder.More` ignores bytes before `]`/`}`, and
object keys match case-insensitively.

Oracle parity streams too: `episode-inspect --brain-safe` output is piped,
and its `brain_view` value is compacted by a whitespace state machine into a
digest that must equal the member digest (`oracle.DigestField`, checked
against `json.Compact`). Parity on the 3 valid and 44 hostile archives is
unchanged.

Memory, measured (`TestStreamingVerificationIsBounded`, 24 MiB soft limit):
a 13 MB and a 41 MB LABELLED SYNTHETIC BrainView (100k and 300k logs) both
verify with a peak heap growth of about 11 MB, and under 0.3 MB retained
afterwards. A caller that passes `archive.Options.BrainView` receives the
elements and nothing is materialized; without one, the view is collected
(small views only; the `max_decode_memory` preflight then applies).

## Chunked Brain episodes and streaming projection (G4.2)

Brain episodes are written in the chunked `odys.brain.episode.v2` layout
(`internal/brainplane/chunked.go`; schemas `odys.brain.episode.v2`,
`odys.brain.logs-chunk.v1`, `odys.brain.spans-chunk.v1`,
`odys.brain.metrics.v1`, `odys.brain.kubernetes.v1`):

```text
brain/episodes/<ep>/EPISODE.json       window, completeness, counts, chunk indexes (with each chunk's sha256)
brain/episodes/<ep>/metrics.json       every metric series
brain/episodes/<ep>/kubernetes.json    pod, deployment and event status
brain/episodes/<ep>/logs-NNNNN.json    <= 5000 log records (the writer closes at 1000), time order
brain/episodes/<ep>/spans-NNNNN.json   <= 5000 spans (the writer closes at 1000), (start, trace, span) order
brain/episodes/<ep>/traces-NNNNN.json  the same spans, (trace, start, span) order
```

The two span orders have different jobs. Time order serves navigation.
Trace order serves trace lookup, and it lets every derivation join a span to
its parent one trace at a time.

The writer closes a chunk at 1000 records or 4 MiB (the format admits up to
5000), and a record is never split, so a token cannot straddle two files. At
1000 records a cold chunk decodes in about 4 ms (measured: about 4 µs per
record), so a page costs at most a couple of decodes. Every chunk-index entry
carries the chunk's sha256; at open the store requires it to equal the
chunk's entry in `brain/SHA256SUMS`, and the seal is re-checked on every
chunk read. `odys.brain.episode.v1` (one JSON per
episode) is refused as `E_UNSUPPORTED_SCHEMA`; re-export the bundle.

**Exporter.** The exporter projects while the archive streams. The G4.1
verifier hands each verified element to `brainplane.ArenaProjector`, which
writes chunk files into a staging directory beside the output. Memory is
bounded by one chunk, one trace (`max_trace_spans`, 100000) and one span sort
run: time order is an external merge sort over 32768-span runs.

A projection refusal (off-grid samples, a value outside the vocabulary, a
resource bound) is recorded, not returned to the verifier. It is reported
after every verification verdict, at the position the whole-view projection
had, so verdict precedence is unchanged.

Once the bundle kind is decided, each episode's header is written. The
truth-token leak scan then reads every Brain file once, one file at a time,
and the files are moved into the bundle. A plan run (`--plan-sources`)
verifies and discards: it writes nothing.

**Brain store.** Every file is decoded and checked once at start, one chunk
at a time, as described in `ARCHITECTURE.md`. Afterwards the store keeps the
headers, metric series, Kubernetes views and derivations. Log and span pages
are decoded on demand through an LRU cache: 48 MiB by default, charged to
the process memory account, with at most two concurrent chunk decodes. A
cached chunk is charged its retained heap, measured from its records (the
record array, every string's bytes, every pointed-to scalar); the earlier
fixed estimate of 4x the encoded bytes overstated it about fourfold, so the
cache held a quarter of what its bound allowed and thrashed on the stress
fixture.

**Pages.** `logs` and `spans` pages are located by binary search over the
chunk index. Filters:

- logs: `service`, `event`, and `q` (a case-insensitive substring of the
  Brain-safe text fields, at most 64 characters);
- spans: `service`, `status`.

Pages run in either direction (`order=asc|desc`) and can start at an instant
(`at_s`, which also returns `prev_cursor`). A cursor is `<t_ms>.<seq>`: the
millisecond of the record where the page resumes (floor of `t_s` x 1000) and
its position among that millisecond's records. Bundles are immutable, so a
cursor stays valid; one naming no record is refused with 400. A page stops at
`limit` matches, at the end of the range, or after 5000 examined records
(`MaxScan`), so one request does bounded work and a rare filter returns
`next_cursor` for the client to continue.

`MaxScan` was 50000 until the G4 closure. The server-latency gate failed on
the stress fixture (filtered pages p95 143–181 ms) and was profiled before
any bound changed: the cost was chunk decoding on cache misses (about 4 µs
per record; at the time also a cache that held a quarter of its bound).
After the chunk and cache fixes, `TestScanBudgetProfile` (build tag
`scanprofile`, not part of the gate) timed pages whose filter matches
nothing on the stress fixture, 80 requests per row:

| Scan budget | Cold p50 / p95 / max | Warm p50 / p95 / max |
|---|---|---|
| 50000 | 22.8 / 176.9 / 188.6 ms | 11.2 / 13.7 / 14.3 ms |
| 10000 | 19.1 / 36.5 / 43.8 ms | 2.3 / 3.2 / 3.9 ms |
| 5000 | 17.5 / 24.5 / 28.0 ms | 1.2 / 1.6 / 2.0 ms |

The CPU profile is JSON decoding, the seal re-check (sha256) of each chunk
read, and garbage collection. At 10000 the HTTP measurement with four
concurrent clients reached p95 39.6 ms, so 5000 was chosen for margin. A
smaller budget only makes a rare filter take more requests:
`TestFilteredPagingIsCompleteAndTerminates` pages rare and empty filters
over a stress episode (about 100k logs and 50k spans) forward and backward
at the production `MaxScan` and requires exactly the matching records, in
order, within ceil(total / MaxScan) + ceil(matches / 400) + 1 requests.

`total` counts the records of the
time range before filters. A trace is found through the trace-ordered chunk
index (`first_trace_id`/`last_trace_id` per chunk).

The arena BrainView has no log level, so the plane offers no `level` filter.

**Equivalence tests.**

- `TestStreamingProjectionEqualsWholeProjection`: streaming projection
  writes byte-identical chunk files to the whole-view projection.
- `TestChunkedEpisodeServesTheWholeEpisode`: every page, filter, trace and
  derivation served from chunks (forced to 97-record chunks, 101-span sort
  runs and a 7-record scan budget) equals the in-memory episode.
- Oracle projection parity: the pinned oracle's `brain_view`, piped through
  the same verifier and projector, writes chunk files byte-identical to the
  member's projection, on all three valid archives.
- `TestChunkedRefusals`: out-of-order records, a changed time-ordered span,
  an index disagreeing with its chunk, an unindexed chunk, an out-of-vocabulary
  value and a v1 file are each refused even after resealing (with fresh index
  digests, so each is refused by its own check, which the test asserts by
  message); a resealed chunk whose index digest is stale, and an index entry
  without a digest, are refused.
- `TestPageCursorBounds`, `TestBidirectionalPages`: cursors are
  `<t_ms>.<seq>`, resume exactly at the record they name, and malformed or
  forged cursors (no such millisecond, `seq` beyond its records) get 400.
- `TestTimeCursorDuplicateMillis`: on a fixture whose log times and span
  starts are floored to 5 s (runs of records share one millisecond, and 75
  chunk boundaries fall inside such a run, with 97-record chunks), forward,
  reverse, filtered and anchored walks, at page sizes 1, 5 and 400 and scan
  budgets 7 and `MaxScan`, return every record exactly once, in order; a
  walk with page size 1 shows every cursor is distinct and resumes at the
  record it names; and at the edges of the longest run, its last `seq` is
  accepted while one past it, a far `seq` and the neighbouring empty
  milliseconds are refused. With the encoder broken to always emit `seq` 0,
  the test fails (checked).

**v2 contract and the approved G4.2 text (G4 closure).** Implemented as
approved: the time cursor (`<t_ms>.<seq>`) and per-chunk sha256 in the chunk
index. Three deviations were disclosed and are approved by the Command
Center (G4 final closure authorization); the validation they carry is kept:

1. Trace lookup uses a first/last trace-id range per trace-ordered chunk,
   searched by binary search, instead of a `{trace_id -> chunk}` map: the
   same lookup cost with an index of one entry per chunk instead of one per
   trace.
2. The derivations (topology, health, quality) are computed at server start,
   one trace at a time with bounded state, during verification, instead of
   being read from a projected `derived.json`.
3. The server decodes and verifies every chunk at start instead of loading
   headers only, so every served record was strictly decoded and checked
   before the first request. The disclosed cost: start time grows with the
   view, about 3 s at 0.13 GB and 49 s at 2 GB of BrainView (measured below).

**Stress fixture** (`go run ./testsrc/gen stress <dir>`, LABELLED
SYNTHETIC): 200 services, about 100k log records and 50k spans per episode.
It is generated step by step straight into the chunked writer, in 1.6 s.
`synth.WriteStressEvidence` streams arena BrainViews of any size into a
synthetic evidence tree. Each view is written in canonical order by
`brainplane.ArenaViewWriter`, which `TestArenaViewWriterIsCanonical` checks
is byte-identical to `MarshalArenaView`, and is then compressed into its
archive from disk.

## Server chunk latency (G4 closure)

`go run ./testsrc/measure serve-latency <scratch> <bundle>...`, a gate step
on the labelled synthetic large-v1 and stress-v1 bundles. The real
`odys-brain-server` binary runs as its own process on loopback with its
default API limits (64 requests in flight, 100 requests per second per
client with a burst of 400, a 15 s deadline); none is raised. All clients
come from one loopback address and so share one rate bucket. Each request
is timed by the client from send to the last body byte.

The workload is seeded (`workload_seed` in the report). For each episode,
50 anchors spread over the window each issue: an anchored log page and an
anchored span page (`limit=400&at_s=X`, the UI's page size); 3 pages forward
on `next_cursor` and 3 back on `prev_cursor` (`order=desc`) from each;
`traces/{id}` for 3 trace ids of the span page; four filtered pages (service,
event, `status=ERROR`, a matching `q`); and a bounded scan whose `q` matches
nothing, so the request examines its whole scan budget. Passes: cold (a
fresh process, so each first touch of a chunk is a decoded-chunk cache miss;
the OS page cache is warm because the server hashes every file at start),
warm (the same requests again on that process), and concurrent (a fresh
process, 4 clients at 20 requests per second each). A single client is
paced at 40 requests per second.

The gate requires, for every request class of every pass on both fixtures,
at least 100 requests, p95 under 50 ms, and every response 200 (no 429, 503
or error is retried or dropped). The report (`SERVER-LATENCY.json`) gives n,
p50, p95, p99 and max latency, response sizes, status counts and the
decoded-chunk cache activity of an in-process replay of the same requests;
every request is also written to `SERVER-LATENCY-SAMPLES.ndjson`.

Measured in the closure's first gate run (commit `c8c75a3`; 4 CPUs, go1.24.7; 11523 requests, every response 200):

| Fixture | Pass | Class | n | p50 / p95 / p99 / max (ms) | Response bytes p50 / p95 |
|---|---|---|---|---|---|
| large-v1 | cold | bounded-scan | 100 | 0.74 / 1.02 / 1.24 / 1.24 | 252 / 253 |
| large-v1 | cold | filtered | 400 | 0.70 / 1.36 / 1.74 / 4.43 | 3101 / 90318 |
| large-v1 | cold | log-anchored | 100 | 1.16 / 1.91 / 5.43 / 5.43 | 96729 / 96877 |
| large-v1 | cold | log-cursor | 329 | 1.11 / 1.80 / 2.56 / 4.02 | 96368 / 96885 |
| large-v1 | cold | span-anchored | 100 | 1.22 / 3.66 / 6.14 / 6.14 | 107718 / 107794 |
| large-v1 | cold | span-cursor | 329 | 1.08 / 1.86 / 3.10 / 6.08 | 107454 / 107822 |
| large-v1 | cold | trace | 292 | 0.63 / 1.03 / 4.49 / 8.34 | 8217 / 8568 |
| large-v1 | warm | bounded-scan | 100 | 0.74 / 1.06 / 1.28 / 1.28 | 252 / 253 |
| large-v1 | warm | filtered | 400 | 0.73 / 1.55 / 2.09 / 2.40 | 3101 / 90318 |
| large-v1 | warm | log-anchored | 100 | 1.19 / 1.74 / 1.98 / 1.98 | 96729 / 96877 |
| large-v1 | warm | log-cursor | 329 | 1.12 / 1.81 / 2.50 / 3.33 | 96368 / 96885 |
| large-v1 | warm | span-anchored | 100 | 1.17 / 2.32 / 3.68 / 3.68 | 107718 / 107794 |
| large-v1 | warm | span-cursor | 329 | 1.12 / 1.97 / 2.60 / 10.15 | 107454 / 107822 |
| large-v1 | warm | trace | 292 | 0.66 / 0.92 / 1.45 / 4.72 | 8217 / 8568 |
| large-v1 | concurrent | bounded-scan | 100 | 0.80 / 1.62 / 3.28 / 3.28 | 252 / 253 |
| large-v1 | concurrent | filtered | 400 | 0.82 / 2.32 / 6.29 / 8.28 | 3101 / 90318 |
| large-v1 | concurrent | log-anchored | 100 | 1.57 / 2.77 / 8.41 / 8.41 | 96729 / 96877 |
| large-v1 | concurrent | log-cursor | 329 | 1.33 / 2.58 / 3.72 / 6.59 | 96368 / 96885 |
| large-v1 | concurrent | span-anchored | 100 | 1.61 / 4.06 / 8.07 / 8.07 | 107718 / 107794 |
| large-v1 | concurrent | span-cursor | 329 | 1.52 / 2.82 / 3.81 / 4.10 | 107454 / 107822 |
| large-v1 | concurrent | trace | 292 | 0.68 / 1.77 / 3.43 / 6.29 | 8217 / 8568 |
| stress-v1 | cold | bounded-scan | 100 | 1.90 / 2.32 / 2.62 / 2.62 | 277 / 278 |
| stress-v1 | cold | filtered | 400 | 2.05 / 9.97 / 14.24 / 16.48 | 37675 / 100751 |
| stress-v1 | cold | log-anchored | 100 | 1.26 / 2.33 / 15.68 / 15.68 | 96921 / 97110 |
| stress-v1 | cold | log-cursor | 597 | 1.25 / 1.97 / 4.35 / 6.31 | 96924 / 97106 |
| stress-v1 | cold | span-anchored | 100 | 1.29 / 2.20 / 11.33 / 11.33 | 107738 / 107815 |
| stress-v1 | cold | span-cursor | 594 | 1.25 / 2.05 / 4.43 / 8.51 | 107772 / 107845 |
| stress-v1 | cold | trace | 300 | 0.77 / 5.10 / 9.00 / 10.78 | 8234 / 9098 |
| stress-v1 | warm | bounded-scan | 100 | 1.80 / 2.35 / 2.61 / 2.61 | 277 / 278 |
| stress-v1 | warm | filtered | 400 | 1.96 / 9.93 / 15.20 / 17.78 | 37675 / 100751 |
| stress-v1 | warm | log-anchored | 100 | 1.18 / 4.22 / 10.60 / 10.60 | 96921 / 97110 |
| stress-v1 | warm | log-cursor | 597 | 1.23 / 1.87 / 5.57 / 10.22 | 96924 / 97106 |
| stress-v1 | warm | span-anchored | 100 | 1.36 / 1.95 / 9.30 / 9.30 | 107738 / 107815 |
| stress-v1 | warm | span-cursor | 594 | 1.23 / 2.01 / 5.99 / 8.35 | 107772 / 107845 |
| stress-v1 | warm | trace | 300 | 0.76 / 5.18 / 8.28 / 10.07 | 8234 / 9098 |
| stress-v1 | concurrent | bounded-scan | 100 | 2.12 / 3.15 / 3.46 / 3.46 | 277 / 278 |
| stress-v1 | concurrent | filtered | 400 | 2.88 / 10.52 / 14.68 / 35.95 | 37675 / 100751 |
| stress-v1 | concurrent | log-anchored | 100 | 1.99 / 8.28 / 23.48 / 23.48 | 96921 / 97110 |
| stress-v1 | concurrent | log-cursor | 597 | 1.78 / 5.35 / 8.39 / 13.73 | 96924 / 97106 |
| stress-v1 | concurrent | span-anchored | 100 | 1.67 / 4.71 / 21.99 / 21.99 | 107738 / 107815 |
| stress-v1 | concurrent | span-cursor | 594 | 1.85 / 3.69 / 7.59 / 9.55 | 107772 / 107845 |
| stress-v1 | concurrent | trace | 300 | 1.09 / 6.31 / 10.16 / 16.18 | 8234 / 9098 |

Fixtures: large-v1 2 episodes, 2703 log records, 2703 spans; stress-v1 2 episodes, 200201 log records, 101783 spans. Decoded-chunk cache in the replay of the cold pass: large-v1 {"capacity_mib": 48, "entries": 12, "evictions": 0, "hits": 4560, "misses": 24, "used_mib": 4}; stress-v1 {"capacity_mib": 48, "entries": 98, "evictions": 302, "hits": 7884, "misses": 800, "used_mib": 47}.

## Peak RSS (G4.2, re-measured at the G4 closure; labelled synthetic stress evidence, the cloud development environment container: 4 vCPU, 16 GiB)

`go run ./testsrc/measure g4 <scratch> <oracle-bin|-> <traces-per-step>...`
(here 20 and 1800 without the oracle, 100 with it). Exporter peak RSS is
`wait4` `ru_maxrss`. The servers' figures are `VmHWM` once `/api/v1/meta`
answers, and again after paging every log record and span of every episode
in pages of 1000. Archives with members above 512 MiB need
`--max-entry-bytes` raised; the harness passes 4 GiB budgets. Re-measured
after the closure's changes (1000-record chunks, a 48 MiB cache charged its
measured retained size).

| BrainView (both slots) | Run | Wall | Peak RSS | Detail |
|---|---|---|---|---|
| 0.04 GB (0.02 GB per view) | export (exporter only) | 2.1 s | 89 MiB | archives decompressed 38750720 bytes; Brain partition 36017437 bytes |
| 0.04 GB | odys-brain-server verified and loaded | 0.8 s | 41 MiB |  |
| 0.04 GB | odys-brain-server after paging every record | 0.6 s | 103 MiB | 80090 records in pages of 1000 (rate limit honoured) |
| 0.04 GB | odys-eval-server verified and loaded | 0.8 s | 45 MiB |  |
| 0.13 GB (0.06 GB per view) | export (exporter only) | 6.9 s | 99 MiB | archives decompressed 127240704 bytes; Brain partition 146279464 bytes |
| 0.13 GB | export with pinned oracle (max over exporter and oracle processes) | 24.0 s | 695 MiB | the oracle's peak (arena's whole-view tool) |
| 0.13 GB | odys-brain-server verified and loaded | 3.0 s | 44 MiB |  |
| 0.13 GB | odys-brain-server after paging every record | 2.8 s | 138 MiB | 402719 records in pages of 1000 |
| 0.13 GB | odys-eval-server verified and loaded | 3.1 s | 44 MiB |  |
| 1.99 GB (1.00 GB per view) | export (exporter only) | 111.6 s | 108 MiB | archives decompressed 1992830976 bytes; Brain partition 2460813020 bytes |
| 1.99 GB | odys-brain-server verified and loaded | 48.6 s | 57 MiB |  |
| 1.99 GB | odys-brain-server after paging every record | 68.1 s | 155 MiB | 7203828 records in pages of 1000 |
| 1.99 GB | odys-eval-server verified and loaded | 49.4 s | 57 MiB |  |

The exporter's own memory is flat: 89–108 MiB from 0.04 GB to 2 GB of
BrainView. The Brain server keeps headers, metric series and derivations
(41–57 MiB after loading) plus the bounded chunk cache: 155 MiB after paging
every one of 7.2 million records (193 MiB before the closure, when the cache
bound was an estimate). Every ODYS figure is under the 256 MiB target; the
pinned arena oracle's 695 MiB is arena's tool, not ODYS.

Exporter time is dominated by verification (about 22 MB/s). The truth-token
scan is one Aho–Corasick pass per Brain file (`leakscan.Matcher`, equal to
the per-token scan on random and planted corpora). It replaced about 240
separate searches per file, which had taken most of a large export.

Server start verifies every chunk, so loading a 2 GB view takes about 49 s (approved deviation 3 above).

The exporter is measured as a child of a small process: Linux keeps
`ru_maxrss` across exec, so a parent that had generated the evidence itself
would inflate the figure. An earlier harness did exactly that and read
270 MiB at the largest scale.

The pinned oracle is arena's `episode-inspect`, which decodes the whole
view. With it, the export's peak is the oracle's: 693 MiB at 0.13 GB. Large
real exports with oracle parity therefore need memory sized for arena's
tool, not for ODYS.

These are synthetic measurements. `--max-real-brainview-bytes` stays at
64 MiB until the Command Center accepts this evidence. Real-production
parity remains PENDING B-1.

## Resource safety (G3)

Resource refusals are `RESOURCE_LIMIT`: an operational budget, never a
verdict on the evidence. Canonical validation is unchanged.

- **Memory ceiling.** `--memory-limit` (default 2 GiB) on the exporter and
  both servers sets the Go runtime's soft memory limit and the decode
  budget. `debug.SetMemoryLimit` is a garbage-collection target, **not a
  hard RSS guarantee**; the hard refusals are the preflights below, and RSS
  is measured, not assumed.
- **Decode preflight.** Whole-file JSON decoding was measured at about 12x
  its encoded size (G2). Before a whole file is decoded, the estimated peak
  (size x 16) must fit the budget, otherwise `RESOURCE_LIMIT
  max_decode_memory`:
  - the CP6 reader checks the BrainView member's tar header before
    buffering the member, when a caller asks for the whole view
    (`TestBrainViewDecodePreflight`: a 32 MiB member under a 64 MiB budget
    is refused with no member allocation). The exporter never asks: it
    streams (G4.2);
  - both servers check every bundle file before reading it to decode, and
    the Brain store charges each chunk decode to its account while it
    decodes and each cached chunk while it is kept; partition seals are
    verified by streaming hashes, which allocate nothing per file
    (`TestServerDecodePreflight`, `TestChunkDecodeIsCharged`).
  - the export no longer keeps any BrainView: its memory is bounded by one
    element (`max_element_bytes`, default 8 MiB), one chunk, one trace and
    one span sort run (`TestStreamingExportIsBoundedByElement`).
- **Large real evidence is bounded by configuration.** A non-synthetic
  export whose BrainView exceeds `--max-real-brainview-bytes` (default
  64 MiB) is refused (`RESOURCE_LIMIT max_real_brainview_bytes`). The
  streaming pipeline's memory is measured below. Raising the default is a
  Command Center decision on that evidence, never taken by the exporter.
- **Time.** `--timeout` bounds the whole export (default 30 min; checked
  between stages, nothing is written after expiry), and every oracle run is
  bounded (10 min).

## Peak RSS (G3, labelled synthetic stress inputs, the cloud development environment container: 4 vCPU, 16 GiB)

Measured with `getrusage` (children `ru_maxrss`) for the exporter and
`VmHWM` from `/proc/<pid>/status` for the servers once `/api/v1/meta`
answers. Inputs are the labelled synthetic 200-service case (two
9.1 MB BrainViews, 18.3 MB decompressed); never evidence.

| Run | Wall | Peak RSS | Result |
|---|---|---|---|
| Export, large case, default 2 GiB budget | 1.9 s (29.6 MB/s) | 174–212 MiB (two runs) | bundle written |
| Export, same case, `--memory-limit 64 MiB` | 0.01 s | 10 MiB | `RESOURCE_LIMIT max_decode_memory` before the BrainView is buffered |
| Brain server, load the large bundle | 0.47 s | 71 MiB | ready |
| Evaluator server, load the large bundle | 0.46 s | 82 MiB | ready |
| Brain server, large bundle, `--memory-limit 16 MiB` | 0.02 s | 11 MiB | `RESOURCE_LIMIT max_decode_memory`, refused at start |
| Decompression bomb, 4 GiB stream, default budgets | 7.0 s | 29 MiB | `RESOURCE_LIMIT max_stream_bytes` |

Export peak RSS was about 10–12x the total BrainView bytes it kept, within
the 16x preflight factor. G4.2 replaced that whole-view path (see "Peak RSS
(G4.2)" above); these G3 numbers are kept for comparison.

## Measurements (G2, labelled synthetic inputs, the cloud development environment container)

Taken with `go run ./testsrc/measure <scratch>` and the exporter's `--stats`.
Peak RSS is from `wait4` (`ru_maxrss`).

| Run | Archive bytes (compressed / decompressed) | Wall | Archive read | Peak RSS | Result |
|---|---|---|---|---|---|
| Default fixture export (21 services) | 0.34 MB / 4.1 MB | 0.49 s | 0.11 s (38 MB/s) | 59 MiB | `SYNTHETIC_TEST` |
| Large fixture export (200 services) | 1.0 MB / 18.3 MB | 1.81 s | 0.59 s (31 MB/s) | 236 MiB | `SYNTHETIC_TEST` |
| Large fixture export with the pinned oracle | same | 4.67 s (oracle 2.79 s) | 0.63 s | 240 MiB | `SYNTHETIC_TEST`, oracle PASS |
| 4 GiB zero-padding bomb, default budgets | 0.46 MB / refused at 2 GiB | 5.6 s | (stream budget) | 30 MiB (heap 11 MiB) | `RESOURCE_LIMIT` `max_stream_bytes` |
| 1 GiB bomb, 64 MiB stream budget (`TestDecompressionBomb`) | 0.1 MB / refused at 64 MiB | <1 s | (stream budget) | heap 11 MiB | `RESOURCE_LIMIT` |

Notes:

- **Throughput.** Read throughput is bounded by strict JSON decoding and the
  canonical re-encoding of the BrainView member, not by zstd. Byte
  canonicality requires the member in memory, exactly as arena's reader does.
- **Memory risk (G4 work).** Peak RSS grows roughly 11–12× the decompressed
  BrainView size. A 228 MB BrainView (the largest medium episode arena
  documents) would need about 2.6 GiB. The default `--max-entry-bytes` of
  512 MiB keeps a single run bounded, but a streaming canonical BrainView
  verifier is needed before very large real episodes are exported. Real
  sizes are unmeasured: PENDING (B-1).
- **Scope of these numbers.** They were measured on synthetic fixtures, not
  on Day 9 evidence.
