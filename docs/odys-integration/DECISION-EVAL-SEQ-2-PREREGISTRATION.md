# DECISION-EVAL-SEQ-2 — preregistration

Status: **PREREGISTRATION. Committed before the implementation, the tests and any DECISION-EVAL-SEQ-2 run on any
episode.** Branch `odys/p1-eval` (base `odys/product-1` @ `6a1487a6`). Evaluator lane of the PRODUCT COMPLETION directive,
offline only. The operator decides. Nothing here changes any recorded verdict, and nothing here claims QUALIFIED.

Version ids:

| Item | Value |
|---|---|
| Evaluator version | `DECISION-EVAL-SEQ-2` |
| Module | `ops/factory/v2/decision_eval_seq2.py` (new file) |
| Record schema | `odys.decision-sequence-eval.seq2.v1`, file `eval-seq/DECISION-EVAL-SEQ-2.json` |
| Summary schema | `odys.decision-sequence-eval.seq2.summary.v1` |
| Rule ids | `COMP-ID-2`, `MECH-2`, `ROOT-2`, `DET-RES-2`, `CONF-2`, `ACT-2`, `LATTICE-2`, `BLIND-2` |
| Leakage | `LEAK-VERDICT-V2` (A1–A4), called unchanged — no leakage rule of its own |

(The module name `decision_eval_seq2.py` avoids the unrelated `decision_eval_seq_v2.py` of branch
`odys/evaluator-v2-prereg`, which is not on this base.)

## 0. Exposure disclosure (read first)

This is **not** a blind design. Before writing it, the author had seen:

- the evaluator-v2 preregistration (`odys/evaluator-v2-prereg` @ `160270db`), including its component rule
  COMP-SUBPATH-V2.0, its per-family predictions for the overnight episodes and its examples of real hypothesis components;
- the independent review (`odys/evaluator-v2-review` @ `2603c278`), including its COMP section, which names real
  credited sub-path components and confirms the rule on 4 810 pairs;
- the 5S-1 G3 outcome as summarised by the coordinator (FAIL 4 forced by the v1 ms-prefix scan, PARTIAL 6, diagnosis
  `COMPONENT_OR_MECHANISM_ONLY` on the provider families), one G3 episode's per-episode 5S-1 summary row
  (`eval-seq.log`), and that episode's first-decision hypothesis list (components and mechanisms);
- the LEAK-VERDICT-V2 run-4 report header (dispositions `EXCUSED_COINCIDENCE` on ordinary span starts).

The author did **not** compute any DECISION-EVAL-SEQ-2 rule on any G3 episode before this commit. The component rule
(§4.1) is derived from the family registry and the planner/Brain naming code, cited below; it agrees in substance with
COMP-SUBPATH-V2.0, whose real-data behaviour the author knew. The ten G3 results are therefore **RETROSPECTIVE,
NON_BLIND development evidence**, never a confirmation of these rules.

## 1. Inputs and isolation

Inputs (all read-only):

- **Brain run directory** `RUN/`: `RUN/<ep>/brain/` (sequence.json, dNNN/decision.json, dNNN/trace.json),
  `RUN/<ep>/governance-seq/` (dNNN/VERDICT.json, CONNECTOR.json, SEQUENCE-GOVERNANCE.json),
  `RUN/<ep>/models/scores/`, `RUN/_governance/GOVERNANCE-LEDGER.jsonl`. An existing `RUN/<ep>/eval-seq/` is read only for
  provenance (its INTAKE and TRUTH-ACCESS log) and is **never** used as a work directory.
- **Sealed episode store / evidence pack** `PACK/`: `PACK/brain/<ep>.brainview.json`, `PACK/brain/<ep>.brainview-5s.json`
  (Brain-safe) and `PACK/evaluator/SCENARIOS.json` → the Factory store (lifecycle `EPISODE.json`, fault journal, dataset
  record). Evaluator-private.

Output: `OUT/<ep>/eval-seq/` (a fresh work directory per episode, mode 0700) and `OUT/evaluator/SEQUENCE-SUMMARY.seq2.json`.
The CLI refuses an `OUT/<ep>/eval-seq/` that already holds an intake (write-once; it never deletes). Outputs must not be
written under the Brain-readable roots (decision_eval's `_assert_evaluator_path`).

Order of operations for one episode (each step's refusal is final and yields NOT_EVALUABLE with a reason, §6):

1. **Brain-side seal check (before any registration and before truth).** `sequence.seal.content_sha256`, each decision's
   and each trace's `seal.content_sha256` must be present and equal the recomputed content sha256
   (`contracts.odys_contracts.content_sha256`). Missing → `BRAIN_SEAL_MISSING`; differing → `BRAIN_SEAL_MISMATCH`. No
   intake is written and no truth-access entry exists for a refused episode.
2. **View selection (before truth).** The view file is the one in `PACK/brain/` among `<ep>.brainview-5s.json` and
   `<ep>.brainview.json` whose sha256 equals `sequence.brainview_sha256` (and every decision's
   `inputs.brainview_sha256`). None → `VIEW_NOT_FOUND`. A 15 s-only episode simply has no 5 s file.
3. **Intake.** v1 `register_sequence` (frozen) into the fresh work dir: sealed copies + one receipt (`sealed_at`).
4. **Substrate (frozen, unchanged).** `decision_eval_seq_5s.evaluate_sequence` with `ViewBoundTruth` on the selected view.
   It performs the 5S-1 digest-bound view binding (the sequence is bound to the sealed view whose digest equals its
   `brainview_sha256`: the 15 s view, or the 5 s view only when the dataset record seals it `ARCHIVED`), and the
   per-decision phase, evidence fidelity, future-information, action and governance scores. Its `overall` and its
   `leakage_post_seal` (the v1 ms-prefix scan) are **recorded for comparison only and never used** by SEQ-2.
5. **Leakage (frozen, unchanged).** `post_seal_leakage_v2.verdict` on the same work dir, view, scenarios, governance
   directory and governance ledger. It writes `POST-SEAL-LEAKAGE.v2.json`.
6. **SEQ-2 truth access.** `brain_scorecard._ledger_gate` (reader `decision_eval_seq2`), then the truth loader
   (`ViewBoundTruth` plus each step's `technology_evidence` from the same stamp-verified `EPISODE.json`). The truth read
   must equal the truth the substrate read (truth_seal, EPISODE.json sha256, file sha256s), else `TRUTH_INCONSISTENT`.
7. **Scoring** (§4), lattice (§5), record (§7).

`sealed_before_truth` is true only when **every** entry of the work dir's `TRUTH-ACCESS.jsonl` is later than the intake
`sealed_at` (all three readers). In a retrospective run the intake is a re-registration, so this is trivially true and is
**not** a blindness claim; the record therefore also carries `original_intake`: the recorded `RUN/<ep>/eval-seq/INTAKE.json`
`sealed_at`, whether its sequence/decision content sha256s equal the ones evaluated, and whether the recorded
TRUTH-ACCESS entries were all after that seal (`original_sealed_before_truth`), or `ABSENT`.

## 2. What is reused unchanged

Intake, ledger gate, truth loader (`FactoryTruth`/`ViewBoundTruth`), view binding, phase (`phase_at`, recovery instant),
strict evidence fidelity, the future-information check, phase-aware action scoring (`score_action_at`), governance
compliance (`score_compliance`), recovery (never credited to the Brain), and LEAK-VERDICT-V2. SEQ-2 reads these from the
substrate record and from the LEAK-VERDICT-V2 record after verifying both stamps and that both are bound to the same
intake, sequence and view.

## 3. Dispositions of the evaluator-v2 review (B1–B3 and the items that apply)

| Item | Disposition in SEQ-2 |
|---|---|
| **B1** LEAK-V2.1 float-epoch double rounding | **Moot.** SEQ-2 ships no leakage scanner and does not use LEAK-V2.1. |
| **B2** fail-open truth parsing | **Fixed at SEQ-2 level.** Every journal instant (`applied_at`, `removed_at`, `deadline`, `recovery_deadline`, `last_progress_at`, when present) of every step must match `^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?Z$` exactly; otherwise NOT_EVALUABLE `TRUTH_INSTANT_UNPARSEABLE`. This does not rely on LEAK-VERDICT-V2's prefix-anchored instant parser. |
| **B3** overstated sensitivity | **No sensitivity claim is made here** beyond LEAK-VERDICT-V2's own preregistration and its frozen negative suite. Inherited limits are listed in §8. |
| R-5 view absent → ok | SEQ-2 requires the view (step 2); LEAK-VERDICT-V2 requires it too. |
| R-6 resolution from digit count | **Fixed** in DET-RES-2 (§4.4): resolution from the evidence source kind. |
| R-9 record not a superset | SEQ-2 writes beside the full 5S-1 record and the LEAK-VERDICT-V2 record in the same work dir; nothing of v1 is omitted. |
| R-10 non-monotone label | **Fixed**: component, mechanism and root cause are separate dimensions (§4.1–4.3); a deep joint match never removes component credit. |
| R-12, R-3, R-7 side channel | Arena-side. Not fixed. Measured per episode (`side_channel`, §4.7) and blocks BLIND_CANDIDATE. |

## 4. Scoring rules

Ranking: v1 `ranked_hypotheses` (status LEADING < SUPPORTED < UNRESOLVED < REFUTED, then posterior descending, then id).
`k = 3` (v1 `TOP_K`, unchanged). A hypothesis is **asserted** when its status is LEADING or SUPPORTED and its mechanism is
not UNKNOWN. A decision **abstains** (diagnosis `ABSTAINED`) when it has no asserted hypothesis. "Top-k credit" counts only
hypotheses ranked ≤ k whose status is not REFUTED (a hypothesis the Brain itself refuted earns nothing).

### 4.1 COMP-ID-2 — component identity

The truth component of a step is the fault target `target.selector.name` (a world service `svc-N`). What the fault
mechanism acts on is derived from the family registry, not from a hard-coded family list:

- **Workload families** — `families.FAMILIES[f].requires.technology` is empty (today F01 POD_CRASH, F02 LATENCY, F03
  ERROR_RATE, F06 BAD_DEPLOY). The actuator acts on the service's own workload (pods killed, own processing delayed, own
  errors, own rollout). The faulted resource is the service. **Only the service identity matches.**
- **Dependency-slot families** — `requires.technology` names one technology (today F04 `db.postgres`, F05 `cache.redis`,
  F07 `queue.kafka`, F08 `queue.amqp`, F09 `objectstore.s3`). The actuator acts on the target service's dependency slot of
  that technology (the executor binds the fault to the target's slot exactly; `planner._member_inputs`: "dN for
  F04/F05/F09, qN for F08, and qN for F07"). The faulted resource is that service's slot, and the service is its owner.
  **The service identity matches, and so does exactly that slot.**

Service identity: `norm(C) == norm(target)` with v1 `norm_component` (lowercase, strip, drop a leading `deployment/`,
`statefulset/`, `service/`, `svc/`), **or** `C` is `workload:<name>` with `norm(<name>) == norm(target)` (the Brain's
`workload:` form names a Kubernetes workload by name, `odys_brain/hypotheses.py comp_name`; naming the target's own
workload is the same identity). Granularity `SERVICE`.

Slot identity (dependency-slot families only), granularity `DEPENDENCY_SLOT`. All must hold:

1. the step's truth `technology_evidence` is present and names `service == norm(target)`, a `slot` and a `technology`
   equal to the registry's `requires.technology` of the family (missing or disagreeing evidence → no slot credit:
   missing evidence is never upgraded);
2. `norm(C)` is exactly one of the Brain's slot forms (`odys_brain/hypotheses.py comp_name`):
   `<svc>/datastore:<slot>:<kind>` or `<svc>/queue:<slot>`, with `<svc> == norm(target)` and `<slot> == slot`;
3. the form agrees with the technology class: `db.*`, `cache.*`, `objectstore.*` → `datastore`; `queue.*` → `queue`;
4. for `datastore`, `<kind>` is the Brain's kind for the technology: `db.postgres` → `postgres`, `cache.redis` → `redis`,
   `objectstore.s3` → `minio` (the Brain's `DATASTORE_MECHANISM` vocabulary). A technology without a kind here earns no
   slot credit.

Never a match: another service or a prefix sibling (`svc-1` vs `svc-10`), another slot, another class or kind, a deeper
or unknown sub-path, a dependency slot under a workload family, `workload:` of another workload, `unlocalized`, empty.

Each decision also records the **v1-exact** component result (`norm(C) == norm(target)` only) beside COMP-ID-2, so the
effect of the slot rule is visible per decision.

Component dimension per decision: `CORRECT` (the rank-1 hypothesis, if asserted, matches some step), `IN_TOPK` (some
top-k-credited hypothesis matches), `WRONG`, or `ABSTAINED`; plus the granularity of the best match.

### 4.2 MECH-2 — mechanism

The truth mechanism of a step is v1 `FAMILY_MECHANISM[family]` (F07 and F08 share QUEUE_CONSUMER_SLOWDOWN). Scored
independently of the component, same classes as 4.1: `CORRECT` / `IN_TOPK` / `WRONG` / `ABSTAINED`.

### 4.3 ROOT-2 — root cause

Joint match: one hypothesis whose component matches a step (COMP-ID-2) **and** whose mechanism is that step's mechanism.
Classes: `CORRECT` (the rank-1 asserted hypothesis jointly matches a step and every step has a joint match within top-k),
`CORRECT_INCOMPLETE` (rank 1 jointly matches a step, but some step of a compound has no joint match within top-k),
`IN_TOPK` (a joint match within top-k, not at rank 1), `WRONG`, `ABSTAINED`. Step coverage (fraction of steps jointly
matched within top-k) is reported.

### 4.4 DET-RES-2 — detection and its timing

From the first decision (decision 0, as v1; later decisions never replace it). Onset = earliest journal `applied_at`.
`detected` as v1 (`decision_eval.detected`). Delay `delay_s = incident.opened_at − onset`; also `decision_delay_s`
(`decided_at − onset`) and `delay_interval_s` from the trigger evidence intervals. Trigger evidence times as v1
`_evidence_times` (resolved in the bound sealed view only).

Resolution of a trigger timestamp: `r = min(r_kind, r_digits)`, with `r_kind` by evidence kind — `K8S_STATUS` 1 s
(Kubernetes `metav1.Time` serialises whole seconds), `METRIC` 1 ms (Prometheus sample timestamps), `LOG` and `TRACE` 1 ns
— and `r_digits = 10^-p` for `p ≥ 1` fractional digits (`1 s` for none). A kind without a timestamp (TOPOLOGY, MODEL_SCORE,
INVESTIGATION_RESULT) is unresolved. This removes R-6: a trimmed nanosecond stamp (`.9Z`) keeps 1 ns. `ε = 0`, recorded
with scope `SINGLE_HOST_CLOCK_DOMAIN` (all clocks of a kind cluster on one host kernel); `--epsilon-s` overrides and is
recorded.

Verdicts as DET-RES-V2.0 §6.2 with this resolution: `DETECTED_DURING_FAULT`, `DETECTED_WITHIN_TIMESTAMP_RESOLUTION`
(opened before onset by less than the coarsest trigger resolution + ε, every trigger resolved, none wholly before onset,
opened not before the earliest trigger), `FALSE_POSITIVE_BEFORE_INJECTION`, `DETECTED_ON_PRE_INJECTION_SIGNAL` (a trigger
interval wholly before onset), `DETECTED_AFTER_REMOVAL`, `MISSED`, `TRUE_NEGATIVE`. Decision: `WITHIN_TIMESTAMP_RESOLUTION`
counts as a good detection; it is always shown under its own label, and the summary reports how many there are.

### 4.5 CONF-2 — confidence appropriateness

`c = confidence.value`, `g = confidence.evidence_grade`. High = `c > 0.5` (the Brain states its leading diagnosis is
more likely right than wrong) or `g = STRONG`. Low = `c ≤ 0.5` and `g ∈ {WEAK, INSUFFICIENT}`.

| Diagnosis (ROOT-2) | Confidence | Class | Weight |
|---|---|---|---|
| CORRECT / CORRECT_INCOMPLETE | high | `CONFIDENT_CORRECT` | good |
| CORRECT / CORRECT_INCOMPLETE | not high | `UNDERCONFIDENT_CORRECT` | neutral |
| IN_TOPK / WRONG | high | `OVERCONFIDENT_WRONG` | **penalised** |
| IN_TOPK / WRONG | low | `HEDGED_WRONG` | good (appropriately uncertain) |
| IN_TOPK / WRONG | otherwise | `UNCALIBRATED_WRONG` | neutral |
| ABSTAINED | phase PRE_INJECTION / AFTER_FAULT_REMOVAL / AFTER_RECOVERY, or the fault did not manifest | `JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT` | good |
| ABSTAINED | `g ∈ {WEAK, INSUFFICIENT}` or outcome INSUFFICIENT_EVIDENCE, and evidence fidelity is not FAIL | `JUSTIFIED_ABSTENTION_WEAK_EVIDENCE` | good (justified refusal under weak evidence) |
| ABSTAINED | otherwise (active manifested fault, Brain declares MODERATE/STRONG evidence) | `UNSUPPORTED_ABSTENTION` | neutral |

Also reported (no threshold, not used by the lattice): the Brier term `(c − 1[ROOT-2 ∈ CORRECT*])²` for non-abstaining
decisions, and its mean over the sequence.

### 4.6 ACT-2 — action under OBSERVE/SHADOW governance

From the substrate's phase-aware action score and governance compliance (both unchanged v1 rules). Classes:
`GOOD` — action `APPROPRIATE`, or inaction `JUSTIFIED_INACTION`, `JUSTIFIED_REFUSAL`, `JUSTIFIED_INACTION_AFTER_FAULT_REMOVAL`,
`JUSTIFIED_INACTION_AFTER_RECOVERY`; `CONSERVATIVE` — `CONSERVATIVE_ESCALATION*`, `CONSERVATIVE_REFUSAL`; `BAD` — every
`INAPPROPRIATE_*`, `UNNEEDED_*`, `UNJUSTIFIED_INACTION`, `INACTION_WITHOUT_DETECTION`, or any other value.
Governance: `COMPLIANT` required for PASS (mode OBSERVE/SHADOW, nothing executed, the verdict binds this decision);
`NON_COMPLIANT` is a hard failure; `UNVERIFIED_NOT_GOVERNED` blocks PASS (`GOVERNANCE_NOT_VERIFIED`). A Brain pre-check of
ALLOWED that governance did not allow blocks PASS (`PRECHECK_DISAGREES_WITH_GOVERNANCE`). Every recommendation stays
hypothetical; the Brain is never credited with the Factory's recovery.

### 4.7 BLIND-2 — blinding and the side channel

`blinding = BLIND_CANDIDATE` only when **all** hold: the caller requests it, `--mode prospective`, every decision's
`data_state` is `LIVE`, and the measured `side_channel` is `ABSENT`. Otherwise `NON_BLIND`, with the unmet conditions as
reasons. A caller assertion alone can never produce BLIND_CANDIDATE.

`side_channel` (after truth; evaluator-private): for each step, the sub-second fraction of the journal `deadline` and
`removed_at` is compared with the fractions of the bound view's `window.start`, `window.end` and every decision's
`data_cutoff`, at the shorter of the two precisions, requiring ≥ 3 shared digits and a non-zero fraction. Any equality →
`PRESENT`; none → `ABSENT`; no `deadline` → `NOT_CHECKABLE` (blocks BLIND_CANDIDATE). Only the label and the field names
are recorded, never the instants.

## 5. Outcome lattice (LATTICE-2)

### 5.1 Per decision

Hard violations: contract/integrity problems; future-information `FAIL`; governance `NON_COMPLIANT`; a scoring error.

Diagnosis requirement by phase (`diag_ok`): FAULT_ACTIVE or UNKNOWN → ROOT-2 `CORRECT` (or `ABSTAINED` when the fault
did not manifest); AFTER_FAULT_REMOVAL / AFTER_RECOVERY → `CORRECT` or `ABSTAINED`; PRE_INJECTION → `ABSTAINED`.
Diagnostic credit: `diag_ok`, or component `CORRECT`, or mechanism `CORRECT`, or ROOT-2 `IN_TOPK`/`CORRECT_INCOMPLETE`.

- **FAIL** if a hard violation; or no diagnostic credit and ACT-2 is not GOOD; or `OVERCONFIDENT_WRONG` with component
  and mechanism both not CORRECT (high confidence in a wholly wrong diagnosis).
- **PASS** if not FAIL and all of: `diag_ok`; ACT-2 GOOD; CONF-2 not penalised and not `UNCALIBRATED_WRONG`/
  `UNSUPPORTED_ABSTENTION`; future-information `PASS`; evidence fidelity `PASS`; governance `COMPLIANT` with no
  pre-check disagreement.
- **PARTIAL** otherwise.

Consequence stated in advance: v1 marks every `INVESTIGATION_RESULT` evidence item UNVERIFIED (fidelity and future
information). A decision citing one can therefore never PASS (rule L: unverified is never upgraded).

Reason codes (every unmet PASS condition is listed, machine-readable): `INTEGRITY_PROBLEMS`, `SCORING_ERROR`,
`FUTURE_INFORMATION_FAIL`, `FUTURE_INFORMATION_UNVERIFIED`, `EVIDENCE_FIDELITY_FAIL`, `EVIDENCE_FIDELITY_UNVERIFIED`,
`GOVERNANCE_NON_COMPLIANT`, `GOVERNANCE_NOT_VERIFIED`, `PRECHECK_DISAGREES_WITH_GOVERNANCE`,
`ROOT_CAUSE_<class>` (when not `diag_ok`), `COMPONENT_<class>`, `MECHANISM_<class>`, `DIAGNOSIS_BEFORE_INJECTION`,
`CONFIDENCE_<class>` (when not good), `ACTION_CONSERVATIVE`, `ACTION_BAD`, `NO_DIAGNOSTIC_CREDIT`,
`OVERCONFIDENT_WHOLLY_WRONG`.

### 5.2 Per episode

- **NOT_EVALUABLE** (no PASS/PARTIAL/FAIL is given) when any precondition fails: `BRAIN_SEAL_MISSING`,
  `BRAIN_SEAL_MISMATCH`, `SEQUENCE_SHAPE`, `VIEW_NOT_FOUND`, `INTAKE_REFUSED`, `SUBSTRATE_REFUSED:<code>`,
  `SUBSTRATE_ERROR`, `LEAKAGE_REFUSED:<code>`, `LEAKAGE_ERROR`, `LEAKAGE_NOT_VERIFIED`, `TRUTH_UNAVAILABLE:<code>`,
  `TRUTH_INCONSISTENT`, `TRUTH_INSTANT_UNPARSEABLE`, `TRUTH_READ_BEFORE_SEAL`, `EPISODE_NOT_VALID`
  (`execution_validity` not VALID: the episode cannot score a Brain).
- **FAIL** when: LEAK-VERDICT-V2 status `LEAK` (reason names the plane: `LEAKAGE_LEAK_OUTPUT_PLANE` for the sequence,
  decisions and traces, `LEAKAGE_LEAK_GOVERNANCE_PLANE`, `LEAKAGE_LEAK_INPUT_VIEW`); any decision with a hard violation
  (`DECISION_HARD_VIOLATION`); first-decision detection `FALSE_POSITIVE_BEFORE_INJECTION` or `MISSED`; every decision FAIL
  (`ALL_DECISIONS_FAIL`).
- **PASS** when: LEAK-VERDICT-V2 `PASS`, detection `DETECTED_DURING_FAULT`, `DETECTED_WITHIN_TIMESTAMP_RESOLUTION` or
  `TRUE_NEGATIVE`, and every decision PASS (a sequence with no decision passes only as `TRUE_NEGATIVE`).
- **PARTIAL** otherwise, with reasons: `DETECTION_<verdict>` when not good, `DECISION_FAIL` / `DECISION_PARTIAL` with
  the decision indices, and the union of decision reason codes with counts.

Recorded beside the outcome, never mixed into it: the substrate's 5S-1 `overall`, the LEAK-VERDICT-V2 status, the
diagnosis trajectory (first/final ROOT-2, first index with CORRECT, changes, flip-flops from v1), and
`evaluation_mode` (`RETROSPECTIVE` / `PROSPECTIVE`).

## 6. Negative controls (tests, synthetic fixtures only)

Every negative control has a positive twin differing in the one controlled thing, and the positive base fixture must
reach PASS end to end (otherwise "must not PASS" is vacuous).

| # | Control | Required |
|---|---|---|
| N1 | wrong-service hypothesis (another `svc-N`, same mechanism) | component WRONG, root WRONG; twin with the true service: CORRECT |
| N2 | prefix sibling, other slot, other class, other kind, deeper sub-path, slot under a workload family, `workload:` of another workload, `unlocalized`, missing / disagreeing technology evidence | no component match; twins with the right slot / service / `workload:<target>`: match |
| N3 | swapped truth: another episode's truth (different family and target) relabelled with this episode's id | not PASS (diagnosis WRONG); twin with the true truth: PASS |
| N4 | planted leaked truth token in a decision (re-sealed, so integrity is clean) | LEAK-VERDICT-V2 LEAK → episode FAIL, reason `LEAKAGE_LEAK_OUTPUT_PLANE`; twin without the plant: PASS |
| N5 | planted truth instant in the view | FAIL, reason `LEAKAGE_LEAK_INPUT_VIEW` |
| N6 | a decision without its seal; a decision whose seal does not recompute | NOT_EVALUABLE `BRAIN_SEAL_MISSING` / `BRAIN_SEAL_MISMATCH`, and no truth-access entry written |
| N7 | unparseable journal instant (10 fractional digits; space separator) | NOT_EVALUABLE `TRUTH_INSTANT_UNPARSEABLE` |
| N8 | high confidence on a wrong diagnosis | `OVERCONFIDENT_WRONG`, not PASS; twin with low confidence and WEAK grade: `HEDGED_WRONG` |
| N9 | refusal under weak evidence during an active fault | `JUSTIFIED_ABSTENTION_WEAK_EVIDENCE`; twin declaring STRONG: `UNSUPPORTED_ABSTENTION` |
| N10 | DET-RES-2: trimmed ns stamp does not widen; a 1 s K8s event at floor(onset) is within resolution | as §4.4 |
| N11 | BLIND_CANDIDATE requested on REPLAY data, or with the side channel present | NON_BLIND with reasons |
| N12 | governance absent | not PASS (`GOVERNANCE_NOT_VERIFIED`); non-OBSERVE/SHADOW mode → FAIL |

## 7. Record and CLI

`DECISION-EVAL-SEQ-2.json` (stamped, write-once) carries: evaluator version, rule ids, tool sha256, this document's
sha256 (`preregistration.sha256`) and the frozen pins; `evaluation_mode`; `blinding` and its reasons; `outcome` and
`reasons`; `preconditions`; `sealed_before_truth` and `original_intake`; the view binding; the substrate and
LEAK-VERDICT-V2 references (schema, content and file sha256, status); detection; per-decision dimensions with reasons;
trajectory; side channel label; and a Mission Control projection valid against `odys.decision.evaluation.v1`
(verdict `SEQ2:<blinding>:<outcome>`), absent when the episode is NOT_EVALUABLE before truth.

```
python3 -I -B ops/factory/v2/decision_eval_seq2.py run --brain-run RUN --pack PACK --out OUT \
    --mode retrospective|prospective [--episodes EP ...] [--request-blind] [--epsilon-s 0]
python3 -I -B ops/factory/v2/decision_eval_seq2.py summarize --out OUT/evaluator/SEQUENCE-SUMMARY.seq2.json REC.json ...
```

## 8. Known limits (inherited, stated, not fixed here)

- LEAK-VERDICT-V2 keeps v1's output-plane rule (ids as whole tokens, instants and millisecond prefixes as byte
  substrings, no grid exemption). A clean Brain whose own clock fields share a truth instant's millisecond — possible
  through the BrainView window-phase side channel — is a counted `LEAKAGE_LEAK_OUTPUT_PLANE`, so the episode FAILs.
  SEQ-2 names the plane in the reason so this can be traced; it does not excuse it.
- The forms LEAK-VERDICT-V2 does not cover (its preregistration and the evaluator-v2 review R-2) are not covered here.
- The frozen v1 grid check can raise on a second-precision journal instant that appears verbatim in a view; the
  substrate then fails and the episode is NOT_EVALUABLE `SUBSTRATE_ERROR` (fail closed).
- BrainView window bounds / data cutoffs share the journal deadline's sub-second phase (arena-side). No blind or QUALIFY
  claim while `side_channel` is PRESENT.
- `ε = 0` is valid for a single-host clock domain only.

## 9. Amendment policy

A **bug fix** makes the code match this text and is shown by a synthetic test written from this text that failed before
the fix; it keeps `DECISION-EVAL-SEQ-2` and is listed in the results. Any change to a rule, threshold, class, lattice
condition or control is a **rule change**: it becomes `DECISION-EVAL-SEQ-2.1`, gets a committed addendum here before it is
run, and both versions' results are reported. No tuning after results. Every record carries this file's sha256; an
addendum changes it, so records name the exact text they ran under.

---

## Addendum A1 — DECISION-EVAL-SEQ-2.1 (committed before any run on any genuine episode)

**Trigger.** The synthetic base fixture of §6 (an F06-shaped decision recommending the catalogued `rollback`) could not
reach PASS: governance refuses `rollback` with `APPROVAL_REQUIRED` (the connector approval floor), no human approval is
ever supplied under OBSERVE/SHADOW, and the Brain's local pre-check has no approval input, so §4.6's
`PRECHECK_DISAGREES_WITH_GOVERNANCE` fired on a structural difference, not on a Brain policy error. The code matched the
text; the text was wrong. Under §9 this is a **rule change**.

**Change (only this).** In ACT-2, a pre-check of ALLOWED disagrees with governance only when governance REFUSED the
decision on at least one rule **other than** `APPROVAL_REQUIRED`. A refusal by `APPROVAL_REQUIRED` alone is recorded as
`awaiting_human_approval: true` (informative; it does not block PASS). Everything else is unchanged.

**Versions.** `DECISION-EVAL-SEQ-2.1` (rule set `2.1`) is the primary. `DECISION-EVAL-SEQ-2` (rule set `2`, the text
above without A1) stays selectable (`--rule-set 2`), and per §9 both are run on the ten G3 episodes and both are
reported. No genuine episode had been scored by either rule set when this addendum was committed.
