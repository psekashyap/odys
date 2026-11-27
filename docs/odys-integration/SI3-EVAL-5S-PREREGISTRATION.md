# DECISION-EVAL-SEQ-5S-1 — preregistration (SI3 S3; gates G3 and G6)

**Status: PREREGISTERED.** This document, the evaluator code and the control script below are committed **before**
DECISION-EVAL-SEQ-5S-1 is run on any genuine 5 s Brain view. Offline only. Branch `odys/si3-chain`.

| Item | Value |
|---|---|
| Version id | `DECISION-EVAL-SEQ-5S-1` |
| Module | `ops/factory/v2/decision_eval_seq_5s.py` (code commit `4cd13304`) |
| Record schemas | `odys.decision-sequence-eval.5s.v1`, summary `odys.decision-sequence-eval.5s.summary.v1` |
| Frozen v1 (imported unchanged, sha256 asserted at import) | `decision_eval.py` `6ca8d549…`, `decision_eval_seq.py` `fe0dfd3a…`, `brain_scorecard.py` `c72d4ebb…` (= freeze-2 `047296f3`) |
| Control script | `apps/odys-demo/si3_eval5s_controls.py` (committed with this document) |
| Evaluator v2 | **not used**: no v2 rule is imported (B1–B3 unresolved). The reviewer's control *method* is re-implemented |

## 1. Exact rule delta against frozen v1

The module is v1's `evaluate_sequence` (`decision_eval_seq.py:404-563`), copied with only the edits marked `SI3` in the
source. Every scorer, the intake, the truth gate, the truth loader, the future-information check, the trajectory,
recovery, the Mission Control projection checks and the summary row are v1's functions, called unchanged.

**(a) View binding.**
- v1 refuses a sequence whose `brainview_sha256` differs from the sealed dataset record's `brainview_sha256`, the 15 s
  `FACTORY_72427B7` view (`decision_eval_seq.py:432-433`).
- 5S-1 takes the episode's **sealed views** from the same dataset record file v1's `FactoryTruth` reads and hashes. It
  reads that file only inside the truth loader, so after the truth gate, and re-checks the file's sha256. The sealed
  views are:
  - `brainview_sha256`: profile `FACTORY_72427B7`, cadence 15s;
  - `brainview_5s_sha256`: profile `BRAIN_5S`, cadence 5s, **only** when the same record has
    `brainview_5s_status = ARCHIVED` and the digest is a sha256. Any other combination seals no 5 s view, and the
    reason is recorded.
- The sequence is bound to the sealed view whose digest equals its `brainview_sha256`. A sequence made on neither view
  is refused `TRUTH_MISMATCH`, as in v1.
- The supplied `--brainview` must be exactly the bound view's bytes (file sha256 = bound digest), else
  `BRAINVIEW_MISMATCH`. A missing view is refused `BRAINVIEW_REQUIRED`. So the view the leak scan reads is the view the
  sequence was made on. In v1 that check is vacuous: it compares the file with itself.

**(b) Grid step.**
- The post-seal leak scan treats a millisecond journal-instant hit inside the view on the scrape grid
  (`window.start + k·step`, 1 ms tolerance) as grid-aligned: it is reported, not counted.
- v1: step = 15 s (`brain_scorecard.py:129-133`, `BUCKET_S = 15.0`, `baseline_observer.py:52`).
- 5S-1: step = the bound profile's step, 15 s for `FACTORY_72427B7` and 5 s for `BRAIN_5S`. The formula, tolerance,
  tokens and matching (`brain_scorecard._hits`) are unchanged. `bo.BUCKET_S` is **not** modified; the step is passed
  as an argument.

**Provenance-only differences (no scoring effect):**
- the record schema;
- `evaluator_version`, `evaluator_v1_pins`, `preregistration` (this file's sha256 at run time) and `view_binding`
  (bound profile, cadence, grid step, both sealed digests, record status, dataset-record sha256);
- the module's own `evaluator_tool_sha256`;
- the truth-ledger reader label `decision_eval_seq_5s`;
- the leak-scan `method` text, which names the step instead of "15 s".

**Unchanged v1 behaviour, disclosed:**
- The decision plane has no grid exemption, at any cadence.
- The grid check crashes (`ValueError`) on a second-precision journal instant found inside the view. That is v1's
  formula, kept as it is.
- No other view-cadence constant exists in v1 scoring. `grep` of `decision_eval.py` and `decision_eval_seq.py` finds
  `bo.*` used only for `ts`, `iso` and `canonical_view_bytes`. `contracts.score_admission` is shared contract code and
  unchanged.
- Brain constants are untouched, including its 15 s bucketing. The Brain's only change is S1, the input allowlist.

## 2. Criteria (copied from `SI3-MANDATORY-GATES.md`, fixed before implementation)

> **G3 5 s full chain.** On the 10 genuine 5 s views: 10/10 sequences VALID; `executor_factory_calls` 0;
> `score_path_check` 0 problems; the versioned evaluator **evaluates** 10/10 (no binding refusal); the leakage precheck
> PASS; the provenance names the bound view, its cadence and both sealed digests.

> **G6 Specificity and sensitivity of the 5 s evaluator.** **SPEC-1:** with each episode's real truth, no leak hit on
> the 5 s view falls on a 5 s grid instant. **SPEC-2:** the sham-truth sweep (the reviewer's window-phase method) gives
> a false-hit rate on the 5 s views no higher than frozen v1's on the 15 s views, measured by the same sweep.
> **SENS-1:** the planted-leak forms that v1 catches on the 15 s views are caught on the 5 s views at the same rate
> (grid-point plants are a documented exemption, as at 15 s). Each criterion is reported per episode.

### 2.1 Operational definitions (fixed now)

**Episodes.** The ten genuine overnight episodes in the exact-stage pack:

| Episode | Episode | Episode | Episode | Episode |
|---|---|---|---|---|
| ep-5e0000bd5e5e5e5e5e5e | ep-5e0001075e5e5e5e5e5e | ep-5e0000af5e5e5e5e5e5e | ep-5e0000985e5e5e5e5e5e | ep-5e0001085e5e5e5e5e5e |
| ep-5e0000375e5e5e5e5e5e | ep-5e00016b5e5e5e5e5e5e | ep-5e0001045e5e5e5e5e5e | ep-5e00004a5e5e5e5e5e5e | ep-5e0000c05e5e5e5e5e5e |

**Sides.**
- **15 s side:** the recorded freeze-2 `run-seq` output for each episode. That is its single-episode campaign run under
  `~/odys-work/live-shadow/odys-factory.*/run/<ep>`, with its pack's 15 s view and `SCENARIOS.json` (truth from
  `~/factory-store`). It is scanned with the frozen v1 `brain_scorecard.leakage_scan`.
- **5 s side:** the SI3 G3 `run-seq` output, with the 5 s pack's view and `SCENARIOS.json` (truth from the exact-stage
  store). It is scanned with `decision_eval_seq_5s.leakage_scan` at step 5 s.
- For each episode the control reports whether the truth tokens of the two sides are identical.

**SPEC-1.**
- For each episode, take the G3 record's post-seal leak result on the 5 s view, and recompute it from the truth and the
  sealed documents.
- Pass for an episode iff no counted `brainview_hits` entry is a 5 s grid instant: its millisecond prefix is within 1 ms
  of `window.start + 5k`.
- The record and the recomputation must agree.
- G6 SPEC-1 passes iff it passes on 10/10.
- Reported alongside, for information only: the counted hits the frozen 15 s step would give on the same 5 s view.

**SPEC-2.** The reviewer's window-phase sham sweep.
- **Sham instants:** `A_phase` instants are `window.start + n s` for n = 1…720, at the view's own nanosecond phase.
- **Tokens per instant:** `('instant', ISO-Z ns)` and `('instant_ms', its 23-character millisecond prefix)`, the
  `applied_at`/`removed_at` token shape.
- **What is scanned:** the episode's real sealed sequence, decisions and traces, and the real view bytes.
- **What counts as a false hit:** an instant with at least one counted hit, in either the decision plane or the view.
- **Rate:** false-hit instants divided by 720 per episode. The pooled rate is the sum over the ten episodes divided by
  7,200.
- **Criterion: PASS iff pooled rate(5S-1, 5 s views) ≤ pooled rate(frozen v1, 15 s views).**
- Per-episode rates are reported on both sides. Any episode where the 5 s rate exceeds the 15 s rate is listed, as the
  stricter per-episode reading, which is reported but is not the pass criterion.
- Reported only, with no criterion:
  - `B_random`: `window.start + n s + u`, with u drawn uniformly from 1…10⁹−1 ns, seed 7, n = 1…719, same tokens;
  - each side's rate under the other step.

**SENS-1.** Planted leaks; the reviewer's form list, restricted to the frozen token rule.
- **Truth instants planted:** every step's `applied_at` and `removed_at`.
- **Decision-plane forms**, appended to decision 0's first claim:
  - journal verbatim;
  - ISO-Z ns, ISO-Z µs (truncated), ISO-Z ms (truncated), ISO-Z ms (rounded);
  - ISO +00:00 µs, ISO −05:00 ns, space-separated µs with no zone;
  - epoch s with 6 decimals, epoch s with 3 decimals, epoch ms, epoch µs, epoch ns;
  - time-of-day ms;
  - offset from `window.start` with 3 decimals.
- **View-plane forms**, in a fragment carrying the view's own `window.start`:
  - as a Kubernetes event `message`: journal verbatim, ISO-Z ns, ISO-Z ms (truncated), ISO +00:00 µs, epoch ms;
  - as a log `at`: ISO-Z ns, ISO-Z ms (truncated).
- **Identifier plants:** every `id` truth token, verbatim, in both planes.
- **When a plant is caught:**
  - decision plane: a new `decision_hits` entry relative to the clean decision;
  - view plane: a counted `brainview_hits` entry.
- **Exemption:** a view plant that is not caught, has a grid-aligned hit and whose instant's millisecond prefix lies on
  that side's grid (15 s or 5 s) is a documented grid-point exemption. It is excluded from that side's denominator and
  counted separately.
- **Rule errors:** a scan that raises (the v1 second-precision crash) is a rule error. It is excluded from the
  denominator and counted separately.
- **Rates:** per form, pooled over the episodes, caught divided by plants on each side.
- **Criterion: PASS iff, for every form v1 catches on the 15 s side (rate > 0), the 5 s rate equals the 15 s rate and
  the rule-error counts are equal.**
- Forms v1 never catches are reported, not judged.
- Per-episode counts are reported.

**F15 (faithfulness).** Not a gate criterion; required by this preregistration.
- Run DECISION-EVAL-SEQ-5S-1 bound to the recorded 15 s view on each of the ten recorded 15 s sequences, with the
  recorded governance and score records.
- **PASS iff** every field of the record except the provenance-only fields of §1 equals the recorded v1
  `SEQUENCE-EVALUATION.json`. Truth-access and intake instants are also excluded, because they are wall clock.

**No expected outcome is preregistered** for any count or rate. A criterion that fails is reported as failed. It is not
redefined, and the gate is NO-GO.

## 3. Disclosure: what was already seen

- **The Brain-side 5 s outputs of these ten episodes were already seen.** The retrospective diagnostic replay
  (`ODYS-FINAL-SHADOW-INTEGRATION-GATE.md` §2.4) reported:
  - 10/10 VALID and 96 decisions;
  - final reasons SYMPTOMS_RESOLVED 8 and REASSESSMENT_BUDGET_EXHAUSTED 2;
  - governance results;
  - leading hypotheses that differ from the 15 s run in some episodes;
  - and that frozen v1 refused all ten by binding.
- The Brain is deterministic and unchanged apart from S1, so the G3 Brain outputs are expected to reproduce that
  replay. That run is NON_BLIND development evidence.
- **No evaluation of any 5 s view by any evaluator exists.** v1 refused all of them.
- The author inspected one 5 s view's structure before this commit:
  - `ep-5e0000bd5e5e5e5e5e5e`: its canonical bytes equal the file; its samples lie at `window.start + 5k s`, truncated to
    the millisecond;
  - the first records and labels of one EVALUATOR raw member, `observation/brain-metrics-5s.json`, for the D′ input
    question.
  No leak scan and no truth comparison was run on any 5 s view.
- **Mechanics dry run.** The control mechanics were exercised on 15 s data only: the completion DC-1v2 episode
  `ep-5e0000c65e5e5e5e5e5e`, which is not one of the ten, with its "5 s side" pointed at its own 15 s run. It gave an
  `A_phase` 14/720 on both sides and 256 plants. No input of the ten episodes was used.

## 4. Analysis plan (commands)

```
# G3: the pack (exact-stage store, read-only) and the chain
python3 -I -B apps/odys-demo/evidence_pack.py build --store ~/odys-work/dual-cadence-qual/c/s4-exact \
    --campaign ~/odys-work/dual-cadence-qual/c/s4-exact/_pack-campaigns/<each of the 10>.json --out ~/odys-work/si3/chain/pack-5s
python3 -I -B apps/odys-demo/pipeline.py run-seq --evidence ~/odys-work/si3/chain/pack-5s --out ~/odys-work/si3/chain/g3-run
python3 -I -B apps/odys-demo/score_path_check.py --run ~/odys-work/si3/chain/g3-run --evidence ~/odys-work/si3/chain/pack-5s
# G6 + F15
python3 -I -B apps/odys-demo/si3_eval5s_controls.py all --g3-run ~/odys-work/si3/chain/g3-run \
    --pack ~/odys-work/si3/chain/pack-5s --out ~/odys-work/si3/chain/g6-controls
```

All gate runs use a clean, committed tree (`dirty_tree: false` in the run summaries). The first run of
DECISION-EVAL-SEQ-5S-1 on a 5 s view is the G3 `run-seq` evaluator stage. Its UTC start time is logged next to this
commit's committer time.
