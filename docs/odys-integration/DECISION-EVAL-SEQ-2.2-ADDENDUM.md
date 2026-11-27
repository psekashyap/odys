# DECISION-EVAL-SEQ-2.2 — rule addendum to DECISION-EVAL-SEQ-2 (rule set 2.1)

Status: **RULE ADDENDUM, RETROSPECTIVE / NON_BLIND.** Branch `odys/p2-brain` (base `odys/product-1` @ `7806f733`), lane D
of the product-2 campaign, offline only. Under §9 of `DECISION-EVAL-SEQ-2-PREREGISTRATION.md` every change below is a
**rule change**, so it gets a new version id and a separate module; `DECISION-EVAL-SEQ-2` (rule sets 2 and 2.1) is not
edited, stays runnable, and its recorded results stand. Nothing here claims QUALIFIED or BLIND.

| Item | Value |
|---|---|
| Evaluator version | `DECISION-EVAL-SEQ-2.2` |
| Module | `ops/factory/v2/decision_eval_seq2_2.py` (new file; pins `decision_eval_seq2.py` and `baseline_observer.py` by sha256) |
| Base | `DECISION-EVAL-SEQ-2` rule set `2.1`, run unchanged into the same fresh work dir first |
| Record | `eval-seq/DECISION-EVAL-SEQ-2.2.json`, schema `odys.decision-sequence-eval.seq2-2.v1` (stamped, write-once) |
| New rule ids | `FI-EMPTY-1`, `GROUND-ABS-1`, `ACT-OBS-1` (uses `OBS-SYM-1`) |

## 0. Exposure disclosure

This is **not** a blind design. The author wrote it after inspecting the two genuine live SHADOW episodes
`ep-5e0000665e5e5e5e5e5e` (F05) and `ep-5e0000305e5e5e5e5e5e` (F03): their SEQ-2.1 and 5S-1 records, their sealed 5 s
views, their Brain records and their truth. Every number below that comes from those episodes is RETROSPECTIVE
development evidence. The rules were chosen from what the evidence can prove, not from which verdict they produce; the
effect on the two episodes was computed only after the module and its synthetic tests were written, and it is reported
whether or not it favours the Brain.

## 1. Defects corrected

1. **Empty containers were never time-checkable.** v1 `pointer_time_check` returns `NO_TIMESTAMP` → UNVERIFIED for a
   pointer to an empty list. The Brain anchors an absence claim ("no crash, kill or rollout events up to the cutoff") on
   `/kubernetes/events` when no event exists at the cutoff (`odys_brain/view.py event_ptr`). In both episodes the sealed
   view's event list is empty for the whole window, so 21 of 22 decisions were FUTURE_INFORMATION_UNVERIFIED on that one
   pointer alone, although nothing after the cutoff exists in it.
2. **Absence claims on an uncovered stream were graded PASS.** v1 fidelity marks the same pointer PASS (`RESOLVES`). The
   view's own `completeness.kubernetes` record says the stream was `INCOMPLETE`, covering only the last ~30 s of the
   window, after every decision cutoff. "0 events observed" was therefore not observed; it is missing evidence used as
   negative evidence (rule L).
3. **"Unneeded after fault removal" was judged on the truth instant alone.** v1 `score_action_at` marks every remediation
   with `data_cutoff > removed_at` UNNEEDED (ACT-2 class BAD), even when nothing observable at the cutoff could show the
   removal (for example a cutoff 1 s after removal, or a scrape that still carries pre-removal errors).

## 2. Rules

Applied per decision, on the substrate (5S-1) rows of the base run, with the sealed view whose sha256 equals the base
record's `view_binding.bound_sha256` and every decision's `inputs.brainview_sha256`.

### FI-EMPTY-1 (future information)

A view pointer the substrate left UNVERIFIED with reason `NO_TIMESTAMP` becomes **PASS**, reason `EMPTY_IN_SEALED_VIEW`,
iff it resolves in the sealed view to an **empty list**. Reason: the decision's prefix of an empty container at any
cutoff is the container itself, and the sealed view holds every item the Brain could ever read through the pointer, so
no item after the cutoff exists to be read. Unchanged: non-empty containers (`CONTAINER_SPANS_CUTOFF`,
`CONTAINER_ONLY_AFTER_CUTOFF`, non-empty `NO_TIMESTAMP`) stay UNVERIFIED; a timestamped item after the cutoff stays FAIL;
a source other than the decision's view, an unresolved pointer, a missing cutoff, a used score failing the score gate,
and `INVESTIGATION_RESULT` items are unchanged. The verdict is recomputed with v1 `_verdict`.

### GROUND-ABS-1 (evidence fidelity of absence anchors)

An evidence item whose pointer resolves in the sealed view to an **empty list** is an absence anchor. Its fidelity status
(v1 PASS) becomes **UNVERIFIED**, reason `ABSENCE_ON_UNCOVERED_STREAM`, unless the view's `completeness.<stream>` record
(`<stream>` = the pointer's first segment: kubernetes, metrics, logs, traces) has a `covered` interval with
`start ≤ window.start` and `end ≥ data_cutoff`; without a `covered` interval, only `status: COMPLETE` grounds it; with no
completeness record it is UNVERIFIED (`NO_COMPLETENESS_RECORD`). Never upgraded: an item v1 graded FAIL or UNVERIFIED
keeps its status. The fidelity verdict is recomputed as v1 `strict_fidelity` does (FAIL if any FAIL, PASS if all PASS,
else `PARTIAL_UNVERIFIED`), and so is each claim's `grounded`.

### OBS-SYM-1 (observable symptom state at a cutoff; evaluator-side, truth selects the signal)

For truth step mechanism → signal of the step target in the sealed view:
`ERROR_RATE` → HTTP 5xx ratio (`http_requests_total`, status 5xx over all); `LATENCY` → HTTP mean latency
(`http_request_duration_seconds_sum/_count`); `CACHE_LATENCY`, `DB_LOCK_CONTENTION`, `OBJECT_STORE_LATENCY` → datastore
mean latency (`datastore_duration_seconds_sum/_count`) of the truth `technology_evidence` slot (and the Brain's kind for
the technology). Every other mechanism: no signal (`UNKNOWN`).

- value over the trailing window `(c − 15 s, c]`, from counter increases between samples observed at or before `c`
  (reset-aware); 15 s = `baseline_observer.BUCKET_S`, the arena scrape interval;
- baseline: the same value over each 15 s window `[window.start + 15 k, window.start + 15 (k+1)]`,
  `k < BASELINE_S / BUCKET_S`, ending at or before the truth onset; at least `MIN_BASELINE_POINTS` (3) points, else UNKNOWN;
- minimum volume: `MIN_REQ` (5) requests for HTTP signals, 3 operations for datastore latency, else UNKNOWN;
- band: the frozen `baseline_observer` anomaly test — ratio: `v ≥ μ + max(0.05, 3σ)`; latency:
  `v ≥ max(2μ, μ + 3σ)` and `v − μ ≥ 0.010 s`;
- state: `PRESENT` (anomalous), `ABSENT` (not anomalous), `UNKNOWN`.

No constant is new or tuned: all come from `baseline_observer.py` (sha256-pinned).

### ACT-OBS-1 (remediation after fault removal)

Only substrate action verdicts `UNNEEDED_AFTER_FAULT_REMOVAL` / `UNNEEDED_AFTER_RECOVERY` are re-examined. Relevant steps:
the truth steps whose target equals the selected action's target (normalised), else all steps.

- some relevant step `PRESENT` → verdict `REMEDIATION_WHILE_SYMPTOM_OBSERVABLE`, ACT class **`LAGGED`** (neutral: not
  GOOD, not BAD; reason `ACTION_LAGGED`; it blocks PASS);
- every relevant step `ABSENT` → verdict `UNNEEDED_AFTER_OBSERVABLE_RESOLUTION`, class **BAD**;
- otherwise (`UNKNOWN`) → the substrate verdict and class BAD are kept, with note `OBSERVABILITY_UNKNOWN` (missing
  evidence never upgrades).

Nothing else of ACT-2 changes (escalation after removal stays CONSERVATIVE; governance rules unchanged).

### Lattice

LATTICE-2 per decision and per episode, unchanged, recomputed on the corrected rows (`decision_eval_seq2.decision_verdict`,
`episode_verdict`), with COMP-ID-2 / MECH-2 / ROOT-2 / CONF-2 recomputed by the frozen SEQ-2 functions on a fresh truth
read (reader `decision_eval_seq2_2`, ledger-gated; its `truth_seal` must equal the base record's).

## 3. Negative controls (synthetic, `tests/test_v2_decision_eval_seq2_2.py`)

| # | Control | Required |
|---|---|---|
| C1 | a decision citing a timestamped sample after its cutoff | future information FAIL (hard), decision FAIL |
| C2 | a decision citing a truth-only field (pointer absent from the view) / a source that is not the decision's view | FAIL |
| C3 | an empty container in the sealed view | FI PASS (`EMPTY_IN_SEALED_VIEW`); twin: a non-empty container spanning the cutoff stays UNVERIFIED |
| C4 | absence anchor on a stream not covered at the cutoff | fidelity UNVERIFIED; twin covered up to the cutoff: PASS; no completeness record: UNVERIFIED |
| C5 | restart after removal, trailing window symptom-free | BAD (`UNNEEDED_AFTER_OBSERVABLE_RESOLUTION`) |
| C6 | restart after removal, trailing window still shows the symptom | LAGGED, not BAD, not GOOD |
| C7 | restart after removal, too little data / no signal defined for the mechanism | BAD kept (`OBSERVABILITY_UNKNOWN`) |
| C8 | base fixture end to end | SEQ-2.2 PASS, equal to SEQ-2.1; the base record is byte-identical to a plain SEQ-2.1 run |

## 4. Known limits

- GROUND-ABS-1 covers only absence anchors that are structurally empty containers. An absence claim anchored on the last
  item before the cutoff (the Brain's `event_ptr` when events exist) is not detected; its coverage is not checked.
- OBS-SYM-1 covers six mechanisms; POD_CRASH, BAD_DEPLOY and the queue mechanisms are UNKNOWN (conservative).
- The trailing window is the freshest fully observed 15 s; it deliberately differs from the Brain's own preregistered
  complete-bucket rule (`odys_brain/sequence.py OBSERVATION_TIME_RULE`). That difference is the point: the evaluator asks
  what was observable, not what the Brain's rule chose to evaluate.
