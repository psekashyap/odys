# LEAK-VERDICT-V2 preregistration: a separately versioned post-seal leakage verdict

Branch `odys/si3-leakv2`, from `odys/si3-prerelease` @ `e9a53ca0`. Pre-release gate P5 (`SI3-PRE-RELEASE-GATES.md`).
Offline only. This document is committed **before** the new verdict is run on any of the ten genuine episodes, and before
its implementation is written. Any later change to it is a dated amendment at the end of this file, disclosed in the
handover; the text above the amendments is never edited.

Rule id: **`LEAK-VERDICT-V2`**. Record schema: **`odys.post-seal-leakage.v2`**. Summary schema:
**`odys.post-seal-leakage.v2.summary`**.

## 0. Disclosure: what is already known

- On the recorded G3 chain run (`~/odys-work/si3/chain/g3-run/`, DECISION-EVAL-SEQ-5S-1), 4 of the 10 genuine
  episodes have `leakage_post_seal.ok: false`. On each, every counted hit is in the Brain's input view
  (`pack-5s/brain/<ep>.brainview-5s.json`), of token kind `instant_ms`, and nothing is counted in the Brain's output.
- Per episode, the number of view locations holding the matched millisecond prefix:
  `ep-5e000037…` 2, `ep-5e0000af…` 2, `ep-5e0000c0…` 3, `ep-5e000108…` 1.
  Seven are OpenTelemetry span `start` times and one is a workload log `at`.
- The traced hits are in the non-author gate report `~/odys-work/si3/gates/chain/GATES-CHAIN.md`, section "Leak-hit
  trace (every counted hit)". That report records that each hit is a millisecond-prefix match against a
  nanosecond-precision application timestamp, and is never the instant itself (`value_is_token_exactly` false).
  It also records that 2.89 such coincidences were expected by chance, and 4 were observed.
  That table is evaluator-private and is not copied here. This document holds no truth value.
- **Before this commit the author read:** the frozen evaluator source, DECISION-EVAL-SEQ-5S-1, the Mission Control
  scanner and export code, the producer code that writes journal instants (Go `time.Time`, RFC 3339 with nanoseconds
  and trailing zeros trimmed), `SI3-CHAIN.md`, `SI3-EVAL-5S-PREREGISTRATION.md` and the GATES-CHAIN trace section.
- **The author did not:** read any truth record of the ten episodes, read any byte of their views, or run any code on
  them.

## 1. What changes, and what does not

- **Unchanged, byte for byte:** `decision_eval.py`, `decision_eval_seq.py`, `brain_scorecard.py` (evaluator v1) and
  `decision_eval_seq_5s.py` (DECISION-EVAL-SEQ-5S-1). The new module imports them and refuses to load if any of their
  sha256 differ from the pins below.
  - `decision_eval.py` `6ca8d549e12f53b8f2e64eb6e46e5b4d94fbc11acc0c334841fd13f3ab1d6e95`
  - `decision_eval_seq.py` `fe0dfd3a74330f7945b4d3120b7ef4065fbeaf28762a9f11aa1b61e758d980f7`
  - `brain_scorecard.py` `c72d4ebbb2d6c56a1009af34d560696ea8501761edea3226d0b7fb7cc5b3af37`
  - `decision_eval_seq_5s.py` `56f2b06d771f64cde85d0118aebae56e06d45b5cf5897cef277332bdd199b642` (base `e9a53ca0`)
- **Unchanged recorded outputs.** The recorded `SEQUENCE-EVALUATION.json` and its `leakage_post_seal` are never
  overwritten, relabelled or re-stamped. The new verdict is a separate file written **beside** it:
  `<run>/<ep>/eval-seq/POST-SEAL-LEAKAGE.v2.json`.
- **The one rule change** is how truth *instants* are matched inside the Brain's **input view**. Identifiers, the
  full-precision instants, and everything in the Brain-side **output** keep the existing rule.
- **Same tokens.** The token set is exactly the frozen truth loader's `leakage_tokens` (v1
  `brain_scorecard._truth_tokens` via `decision_eval.truth_from_records`). No token is added or removed.

## 2. Planes and members

### 2.1 Input view (the new rule applies here only)

- **Member:** exactly one file, the sealed BrainView the evaluated sequence was made on and that the recorded
  evaluation scanned. For a 5S-1 evaluation that is the file whose sha256 equals `view_binding.bound_sha256` (=
  `scanned_view_sha256`). For a v1 evaluation, it is the file whose sha256 equals the sequence's `brainview_sha256`
  and the truth loader's `brainview_sha256`.
- **Scanned as raw file bytes**, as v1 does.

### 2.2 Brain-side output (existing rule, unchanged)

- **O1, the v1 set:** the canonical JSON (`common.canonical`) of `{"sequence", "decisions", "traces"}` built from
  the evaluator's sealed intake copies (`SEQUENCE.v1.json`, `dNNN.DECISION.v2.json`, `dNNN.TRACE.v1.json`). These are
  exactly the bytes v1 scans. Mission Control checks that they equal the Brain's own records at export.
- **O2, the governance verdicts:** the canonical JSON of the list of the episode's governance verdicts
  (`governance-seq/dNNN/VERDICT.json`, index order; an absent index is `null`). These are lane D's verdicts on the
  Brain's decisions and reach the Brain partition. v1 does not scan them. V2 scans them with the unchanged v1 rule.
  This adds coverage and never removes a hit.
- **Not in the chain's scan (as in v1):** model scores and features (lane B inputs to the Brain, computed from the
  view), the connector records (`CONNECTOR.json`, evaluator class) and runner sidecars (never exported). Mission
  Control's own pre-seal truth-token scan of the Brain partition covers the exported ones. It is unchanged.

## 3. Token kinds (frozen, from the truth loader)

| Kind | Tokens | Output rule (O1, O2) | Input-view rule |
|---|---|---|---|
| `id` | journal fault id, idempotency key, provider ref, world owner id, recovery mode and intent, experiment id, spec sha256, EPISODE content sha256, seal sha256, seed, family name, fault parameter names (6 characters or more; the mechanism enum excluded) | v1: whole token, `(?<![A-Za-z0-9_])tok(?![A-Za-z0-9_])` | **unchanged** (v1) |
| `instant` | every journal `applied_at`, `removed_at`, `deadline`, `recovery_deadline`, `last_progress_at`, as recorded | v1: byte substring | **unchanged** (v1) |
| `instant_ms` | `applied_at[:23]`, `removed_at[:23]` | v1: byte substring (millisecond prefix; it therefore matches every longer truncation and every longer timestamp sharing it) | **replaced by the truncation family, §4** |

In the output planes no grid classification applies, as in v1: every hit counts.

## 4. The input-view rule for the truncation family

The truth instants it covers are the journal `applied_at` and `removed_at` of every step. These are the instants v1
matches at millisecond prefix.

**Notation.**
- A truth instant is written `S[.G]<zone>`. `S` is the 19 characters `YYYY-MM-DDTHH:MM:SS`, `G` is its fractional
  digits (0 to 9 of them, trailing zeros trimmed by the producer), and the zone is ignored. v1's prefix match also
  ignores everything after the millisecond digit.
- `T` is the instant in integer nanoseconds: `S` read as UTC, plus `G` right-padded with zeros to 9 digits.
- **A view timestamp** is every match of `S'\.(\d+)` in the view bytes, where `S'` is a 19-character
  `YYYY-MM-DDTHH:MM:SS` and the digit run `F` is maximal (the next byte is not a digit). Nothing is required before
  `S'`, and whatever follows `F` (zone, quote, anything) is ignored.
- `V` is the view timestamp in nanoseconds: `S'` as UTC, plus the first 9 digits of `F` right-padded with zeros.
  `X` is the digits of `F` after the ninth.
- For a precision `k`, `u = 10^(9−k)` ns. `floor_k(T) = T − (T mod u)`, and `ceil_k(T)` = `floor_k(T)` when
  `T mod u = 0`, else `floor_k(T) + u`.

**A view timestamp is a truncation-family hit of `T` when either clause holds:**

- **(A) rounding at millisecond to nanosecond precision.** `X` is empty or all zeros, and there is a `k` in 3…9 with
  `V = floor_k(T)` or `V = ceil_k(T)`.
  - This covers every truncation and every rounding direction (toward or away from zero) of `T` to 1 ms, 100 µs,
    10 µs, 1 µs, 100 ns, 10 ns and 1 ns.
  - It holds whatever the digit count: zero padding (`.120000Z`) and producer trimming (`.12Z`) spell the same value.
  - It also holds whatever zone suffix or delimiter follows.
  - `k = 9` is exact equality with the full-precision instant.
- **(B) microsecond prefix.** `S' = S`, `F` has at least 6 digits, and the first 6 digits of `F` equal the first 6
  digits of `G` right-padded with zeros.
  - This is v1's prefix rule, moved from millisecond to microsecond precision.
  - It catches every truncation of 6 to 9 digits even when other digits follow it with no delimiter, and any copy
    that agrees with `T` to the microsecond.

**What is no longer counted in the view, and only this:** a view timestamp that agrees with `T` to the millisecond,
but whose sub-millisecond digits:
- are not those of any rounding of `T` at 1 ms to 1 ns, and
- do not agree with `T` to the microsecond.

That is the class of all four known hits. For a nanosecond-precision timestamp that agrees to the millisecond, the
chance of a microsecond agreement is 10⁻³, and the chance of equalling one of the 14 roundings is about 1.4·10⁻⁵.

**Grid classification**, the analogue of v1/5S-1's: a truncation-family hit is classified **`GRID_ALIGNED`**
(reported, not counted) when both hold:
- `V` has no sub-millisecond digits (`V mod 10⁶ = 0` and `X` is all zeros);
- `V` lies within 1 ms of the scrape grid of the bound view: `off = (V − W) mod step`, `min(off, step − off) < 1 ms`.
  Here `W` is the view's `window.start` (the fallback is exactly v1's), and `step` is 5 s for `BRAIN_5S` and 15 s
  for `FACTORY_72427B7`.

The test is on the view's own value, never on the truth instant. Any hit with sub-millisecond digits, and every
`id` or `instant` hit, is counted.

**Second-precision truth instants** (`G` empty): the `instant` token (exact, unchanged) and the truncation family
both apply. `T` has zero fractional digits, so clause (A) matches only a copy equal to `T`, such as `.000Z`, and
clause (B) matches a timestamp in the first microsecond of that second. Unlike v1's grid check, V2 never raises on a
second-precision instant.

**Relation to the recorded verdict** (reported per episode; not enforced, because clause (A) can match a rounding
that carries into the millisecond digit, which v1 does not catch):
- every V2 truncation-family view hit of an instant with at least 3 fractional digits contains that instant's v1
  `instant_ms` token;
- every V2 `id` or `instant` view hit is a recorded `brainview_hits` entry.

## 5. The verdict

- **`ok` = true iff** all four are empty:
  - O1 hits;
  - O2 hits;
  - input-view `id` and `instant` hits;
  - counted input-view truncation-family hits.
- **Per episode.** One verdict per episode, with no pooling.
- **Enforced consistency.** The tool refuses, and writes no verdict, when:
  - the O1 hits (sorted token list) are not exactly the recorded `leakage_post_seal.decision_hits`; or
  - `tokens_checked` differs from the recorded value.
  The output-plane rule and data are v1's, so any difference means the inputs are not the evaluated ones.
- **Binding.** The record is stamped (`content_sha256`, `common.stamp`) and names:
  - **the recorded evaluation:** schema, `content_sha256`, file sha256, `evaluator_version`;
  - **its view binding**, copied from the evaluation and re-verified against the truth loader's sealed views and the
    scanned bytes: bound profile, cadence and sha256, `scanned_view_sha256`, `grid_step_s`, dataset-record sha256;
  - **the sequence** content sha256;
  - **truth:** `truth_seal`, `episode_json_sha256`, and the truth files' sha256 (equal to the evaluation's);
  - **the recorded verdict**, as read: `ok` and its hit counts per plane;
  - **this tool:** its sha256, the four frozen pins, and this document's path and sha256.
- **Truth access.** Truth is read only through the frozen ledger gate (`brain_scorecard._ledger_gate`, reader
  `post_seal_leakage_v2`). That gate appends to the episode's `TRUTH-ACCESS.jsonl` and refuses a read at or before the
  intake seal. The record is written once (`common.write_once`) under `eval-seq/`, which is evaluator-side.
- **Trace.** For every counted hit and every excused occurrence of a recorded `instant_ms` token, the record lists:
  - the JSON pointer(s) in the view;
  - the view timestamp's fractional digit count;
  - how many leading fractional digits it shares with `T`;
  - the clause, `k` and direction that matched, or `EXCUSED_COINCIDENCE`.
  These are evaluator-private, like v1's hit list.
- **Summary.** `run-seq` writes `evaluator/POST-SEAL-LEAKAGE-SUMMARY.v2.json`, with the per-episode `ok` and hit
  counts by plane and kind. `SUMMARY.brain.json` receives nothing.

## 6. Mission Control acceptance and combination

- **Source.** `odys:eval-seq/POST-SEAL-LEAKAGE.v2.json`, already EVAL by the `odys:eval-seq/**` rule. It is copied
  into the evaluator partition with the other lane D files and read by both the exporter and the evaluator server.
- **Accepted only with:**
  - schema exactly `odys.post-seal-leakage.v2`;
  - `rule_version` exactly `LEAK-VERDICT-V2`;
  - a verifying content stamp;
  - the episode id;
  - the same evaluation (schema, `content_sha256` and file sha256 of the `SEQUENCE-EVALUATION.json` in the source);
  - the same view binding as that evaluation (for a v1 evaluation: the episode's 15 s view, step 15);
  - the dataset-record sha256;
  - the truth seal and the EPISODE.json sha256;
  - a boolean `ok`.
  Anything else present at that path refuses the episode. It is never ignored, and it never falls back to the
  recorded verdict.

| Sequence evaluation | Recorded `leakage_post_seal` | V2 | Export | 5 s view (R-2) |
|---|---|---|---|---|
| absent | — | absent | as today: NOT_VERIFIED; a SEALED_EXPORT with ODYS records refuses (R-1) | withheld |
| absent | — | present | refused (a V2 verdict needs the evaluation it is bound to) | — |
| present | missing or malformed | any | `E_POST_SEAL_UNVERIFIED`, as today | — |
| present | ok:true | absent | as today: passes | as today |
| present | ok:false | absent | `E_POST_SEAL_LEAK`, as today | — |
| present | ok:true | ok:true | passes | covered iff the 5s.v1 evaluation is bound to that view (V2 has the same binding) |
| present | any | ok:false | `E_POST_SEAL_LEAK` | — |
| present | ok:false with `decision_hits` present and empty | ok:true | passes on V2; the recorded verdict is shown as recorded | as the row above |
| present | ok:false with `decision_hits` non-empty or absent | ok:true | refused as a contradiction (V2 keeps the output rule, so it cannot clear an output hit) | — |
| present | any | present but not accepted | refused | — |

- **No exemption for `ok:false` is added anywhere.**
- R-1 and R-2 are unchanged when V2 is absent.
- With V2 present, the 5 s view is unlocked only when:
  - the evaluation is a 5s.v1 evaluation bound to exactly that 5 s view (as today);
  - the dataset record names that view ARCHIVED (as today);
  - the V2 verdict is bound to that same evaluation and view, with `ok: true`.
- The pre-seal truth-token scan of the Brain partition is not changed. Its instant spellings end with the zone, so they
  are delimited.

## 7. Negative-test specification

A non-author writes these tests from this text. Each case runs on a clean base: one sequence, its evaluation and its
view, on which the clean V2 verdict is `ok: true`. Exactly one plant is added, and the planted record is re-sealed
wherever the binding requires it. A plant is **caught** when V2 is `ok: false`, with a counted hit of the planted kind
in the planted plane.

**Instants.** Use each sub-second truth instant, every step's `applied_at` and `removed_at`, including at least one
with 9 fractional digits and one whose trimmed form has fewer than 9.

- **N1, output, every truncation.** Plant each truncation of the instant to `k` = 3, 4, 5, 6, 7, 8 and 9 fractional
  digits, with the suffix `Z`, `+00:00` or none, and followed by a non-digit or by further digits.
  - Plant it in a decision (O1), in a trace (O1) and in a governance verdict (O2).
  - **Required: 100 % caught.**
- **N2, view, every truncation, delimited.** Plant the same truncations `k` = 3…9 in the view, as a complete JSON
  string value (`"<S>.<digits><suffix>"`, suffix `Z` or `+00:00`) and as a replacement of an existing timestamp
  value.
  - **Required: 100 % caught.**
- **N3, view, full precision.**
  - Plant the journal instant verbatim; the 9-digit fixed form; the trimmed form; and the `+00:00` form.
  - **Required: 100 % caught.**
- **N4, view, rounding.**
  - Plant `ceil_k(T)` for `k` = 3…8, for an instant where it differs from `floor_k(T)`, and zero-padded forms of
    `floor_k(T)`.
  - **Required: 100 % caught.**
- **N5, view, microsecond prefix, undelimited.**
  - Plant a timestamp whose first 6 to 8 fractional digits are `T`'s, followed by other digits.
  - **Required: 100 % caught.**
- **N6, identifiers.**
  - Plant every `id` token verbatim, as a whole token, in O1, O2 and the view.
  - **Required: 100 % caught.**
  - The v1 boundary is unchanged: a token embedded in a longer `[A-Za-z0-9_]` run is not a hit in any plane.
- **N7, specificity control, the excused class.**
  - Plant a view timestamp `S.<ms digits of T><d4…d9>` where `d4…d9` differ from `T`'s at the fourth fractional digit
    and are not any `ceil_k(T)`.
  - **Required:** not counted in the view (`EXCUSED_COINCIDENCE` in the trace), 100 %.
  - Plant the same string in O1 or O2. **Required: caught, 100 %** (the output rule is unchanged).
- **N8, grid.**
  - A millisecond-only view timestamp equal to `floor_3(T)`, where that value is on the bound grid: **`GRID_ALIGNED`,
    not counted.** Construct a fixture whose `window.start` places it there.
  - The same at a microsecond or finer spelling with non-zero sub-millisecond digits: **counted.**
  - In O1 or O2, any grid-aligned spelling: **counted.**
- **N9, second-precision truth instant.**
  - V2 must not raise.
  - The verbatim instant in the view is **caught**.
- **N10, binding refusals.**
  - V2 must refuse and write nothing on each of:
    - a supplied view whose sha256 is not the bound one;
    - an evaluation whose stamp does not verify;
    - O1 hits that differ from the recorded `decision_hits`;
    - truth files or seal that differ from the evaluation's;
    - a truth read at or before the intake seal.
  - In Mission Control, every row of the §6 table, on both the exporter and the evaluator server's bundle open, and
    each acceptance field of §6 altered alone.

## 8. Pass criteria for the run on the ten genuine episodes

**Inputs and output.**
- `run-seq` from this branch's committed source (`dirty_tree: false`) on `~/odys-work/si3/chain/pack-5s` (read-only).
- Output to the new root `~/odys-work/prerelease/leakv2/run/`.

**Per episode `e`** (each criterion judged per episode; the report gives the count of episodes meeting it, out of
10):

| # | Criterion |
|---|---|
| C1 | `e/eval-seq/POST-SEAL-LEAKAGE.v2.json` exists, its stamp verifies, and it is bound to that episode's `SEQUENCE-EVALUATION.json`, bound view, dataset record and truth seal |
| C2 | The O1 hits equal the new run's recorded `decision_hits` (enforced by the tool; a refusal is a failure of C1 and C2) |
| C3 | The new run's 5S-1 `leakage_post_seal` equals the recorded `g3-run` one: `ok`, `decision_hits`, `brainview_hits`, `brainview_grid_aligned`. Determinism of the unchanged evaluator on unchanged inputs |
| C4 | **If the recorded verdict is ok:false**, every recorded `brainview_hits` token is exactly one of: (i) excused, where every view occurrence of its millisecond prefix is in the excused class of §4 and is listed with its pointer, digit count and shared-digit count, and V2 counts no hit for it; or (ii) still counted, so the episode's V2 verdict is ok:false and Mission Control still refuses it. Both outcomes meet C4. A token with neither trace fails C4 |
| C5 | **If the recorded verdict is ok:true**, V2 is ok:true, or every new V2 hit is listed with its trace, so the episode refuses under V2. Both outcomes meet C5; an untraced difference fails it |
| C6 | The §4 relation to the recorded verdict holds, or each exception is listed |

**Run-level criteria** (no episode is pooled into another):
- **R1:** the recorded `g3-run` tree is byte-unchanged. The sha256 of every file, and the mode, size and path list, are
  taken before and after, and must be equal.
- **R2:** the pack is unchanged: the sha256 of every file, before and after.
- **R3:** nothing is written outside the new run root, this worktree and `~/odys-work/prerelease/leakv2/`.

**Outcomes are reported as they are.** No criterion requires any episode to become ok:true. The criterion is that each
known hit is traced and dispositioned truthfully, not that the four episodes pass.

## 9. Implementation placement (informative)

- `ops/factory/v2/post_seal_leakage_v2.py`: rule, CLI `verdict` and `summarize`, and pins.
- Its unit tests: `ops/factory/v2/tests/test_v2_post_seal_leakage_v2.py`.
- `apps/odys-demo/pipeline.py run-seq`: after each successful sequence evaluation it runs `verdict` on that episode
  (same view, scenarios and governance directory), then writes the V2 summary. All earlier command lines are
  unchanged.
- Mission Control: `internal/factoryeval` (source, parse and bind, the combination rule), `internal/export/factory.go`
  (read and gate), `internal/evalplane/factory.go` (bundle-open gate), and the fixture and tests. The Brain server
  never links `factoryeval`.

## Amendments

### A1, 2026-11-16, docs only (after the run; no change to rule, criteria or code)

This amendment was written after the run on the ten episodes. The run used source `20a0399e` and the document above as
committed in `cdb51674`. The ten records name that document's sha256 (`a02edcdd…`), and this amendment changes the
file's sha256.

1. **How to execute N9, and N2/N3 plants of short-fraction instants.** Plant these through the pure input-view
   function `post_seal_leakage_v2.scan_view(raw, view, tokens, instants, window_start, grid_step_s)`, not through
   `verdict`. `verdict` needs a recorded sequence evaluation, and the frozen evaluator (v1 and 5S-1) raises
   `ValueError` while scanning such a view, before it writes one. This is the inherited second-precision crash, which
   is unchanged here.
   The affected plants are:
   - a verbatim second-precision truth instant in the view;
   - more generally, any view plant containing the `[:23]` prefix of a truth instant with fewer than 3 fractional
     digits.
   For these plants, "caught" means a non-empty `instant_hits`, or a counted truncation-family hit. Every other case
   of §7 can be run end to end through `verdict`.
2. **Precision of the §0 disclosure.** Before the preregistration commit, the author also:
   - took the sha256 of every file of the recorded `g3-run` tree, and its mode, size and path list (criterion R1's
     before-hash);
   - loaded `pack-5s/evaluator/SCENARIOS.json` once and printed only its top-level key names.
   No truth record, view byte or hit value was read or printed. No verdict code existed or ran.

### A2, 2026-11-16: fail-closed governance coverage (O2), a status field, and Mission Control's display

This amendment was written after the first run (`~/odys-work/prerelease/leakv2/run/`, source `20a0399e`), which is
kept unchanged. It follows the coordinator's follow-up.

**What does not change:** the matching rule of §3–§4 (tokens, planes, the truncation family, grid classification),
the O1 equality refusal, the criteria C1–C6 and R1–R3, and the negative tests N1–N10.

**What it adds: an outcome for incomplete coverage.** In §2.2, O2 was "scanned when supplied". A sequence with
decisions whose governance verdicts were not all scanned could therefore be ok:true. That is now never possible.

1. **Coverage of O2.** For a sequence with at least one decision, `output_plane.o2.coverage` is `VERIFIED` only when
   all of the following hold. Otherwise it is `NOT_VERIFIED`, and the reasons are listed in `coverage_problems`.
   - A governance directory and the run's governance ledger (`_governance/GOVERNANCE-LEDGER.jsonl`, new CLI argument
     `--governance-ledger`) are supplied.
   - `SEQUENCE-GOVERNANCE.json` is a stamped `odys.governance.sequence.v1` record for this sequence, with exactly one
     row per decision.
   - Every decision `i` has `dNNN/VERDICT.json`, and:
     - its content stamp, computed without `content_sha256` and `ledger`, verifies;
     - its `decision_sha256` and `decision_id` are those of the evaluated decision;
     - its `content_sha256`, `ledger`, `decision_sha256` and `decision_id` equal row `i`;
     - its `ledger` names an entry of the ledger with the same `sha256`, kind `VERDICT`, the same verdict
       `content_sha256` and the same `decision_id`.
   - The ledger's hash chain verifies (`connector.engine.verify_audit`).
   - The record's `ledger_head` is an entry of that ledger.

   A sequence with no decisions is `NOT_APPLICABLE`. The record binds the governance sequence's `content_sha256` and
   file sha256, its `ledger_head`, and the ledger's sha256, entry count and chain head.
2. **Status.** The record carries `status`:
   - `LEAK` when any hit is counted, in any plane, whatever the coverage;
   - otherwise `NOT_VERIFIED` when the coverage is `NOT_VERIFIED`;
   - otherwise `PASS`.

   `ok` is exactly `status == PASS`. Before A2, `ok` was "no hit". After A2 it is "no hit, and complete governance
   coverage".
3. **Mission Control.** This adds to §6. A v2 verdict is accepted only if all of the following hold. Otherwise the
   episode is refused, as in §6.
   - Its `status` is one of `PASS`, `LEAK` or `NOT_VERIFIED`, and agrees with `ok`.
   - When ok:true, its O2 coverage is `VERIFIED` and bound to this source's verified `SEQUENCE-GOVERNANCE.json`: the
     same `content_sha256`, `ledger_head` and `sequence_id`. `NOT_APPLICABLE` is accepted only for a sequence with no
     decisions.

   A `NOT_VERIFIED` verdict refuses with `E_POST_SEAL_UNVERIFIED`; a `LEAK` with `E_POST_SEAL_LEAK`. The first run's
   records have no `status`, so Mission Control does not accept them.
4. **Evaluator panel.** `FactorySequenceEval.post_seal` and the web Evaluator view show both verdicts, each labelled
   with its version: the recorded `leakage_post_seal` (DECISION-EVAL-SEQ-v1 or DECISION-EVAL-SEQ-5S-1) and
   LEAK-VERDICT-V2. They also state which one governed the export. The Brain origin receives neither.
5. **Re-run.** O2 coverage and `status` change the verdict computation, so the ten episodes are run again into a new
   output root, `~/odys-work/prerelease/leakv2/run2/`. C1–C6 and R1–R3 apply to it unchanged. R1 and R2 also cover the
   first run's tree, which must stay byte-unchanged.

### A3, 2026-11-16: every start position (U1), and robustness fixes M2–M4 from the independent negative tests

This amendment follows the non-author negative tests (`~/odys-work/prerelease/leakv2-neg/LEAKV2-NEGATIVE-TESTS.md`).
It is a correction toward the text's intent, not a relaxation: no instant, token or clause is excused that was not
excused before.

**What does not change:** the matching rule of §3–§4, the criteria C1–C6 and R1–R3, and N1–N10. The first two runs
(`run`, `run2`) are kept unchanged.

1. **U1 (BLOCKER). Every start position.**
   - **The finding.** §4 defines a view timestamp as "every match of `S'\.(\d+)`". The implementation scanned each
     candidate second with non-overlapping `re.finditer`, which resumes after each match. So when a truth spelling is
     glued, with no delimiter, straight after another timestamp of the same second, the first timestamp's maximal digit
     run swallows the second one's year digits, and the truth spelling is never evaluated.
   - **What it missed:** the `+00:00` full-precision form of either instant, the fixed 9-digit form of an 8-digit
     instant, and `floor_3`, `floor_6` and `ceil_4`. Each of these is a hit under §4; all but `ceil_4` contain the v1
     millisecond prefix, so v1 counted them. Only the verbatim, trimmed and same-length spellings were still caught,
     through the unchanged `instant` byte-substring token.
   - **The reading made explicit.** "Every match" means a match at **every start position** of the view bytes,
     overlapping ones included. A timestamp whose `S'` begins inside the previous timestamp's digit run is evaluated
     on its own. Each match still takes the maximal digit run from its own start.
   - **The fix:** a zero-width lookahead scan, `(?=(S'\.([0-9]+)))`.
   - **Where else this was checked:** the output planes (O1, O2) and the identifier and full-instant matching use v1's
     `brain_scorecard._hits`, which tests existence (`in`, `re.search`) at every position and has no non-overlap
     issue. The pointer locator uses `re.search` per string. Nothing else in V2 iterates matches.
2. **M2. A refusal is never a crash.** The CLI now catches the frozen gate's base class `brain_scorecard.Refused`.
   Before, it caught only the `decision_eval.Refused` subclass, so `TRUTH_READ_BEFORE_SEAL` and
   `DECISION_SEALED_AFTER_TRUTH_ACCESS` crashed with rc 1. A refusal prints `{"refused": code, "detail": ...}`, exits
   with rc 3 and writes no verdict.
3. **M3. Unparseable governance input is NOT_VERIFIED, not a crash.**
   - A `VERDICT.json` that is not a JSON object, or a ledger line that is not a JSON object, is a coverage problem,
     with the reason recorded.
   - The bytes of an unparseable verdict are still scanned with the unchanged output rule. A hit in them makes the
     record `LEAK`.
4. **M4. The governance sequence is bound by every identity field it carries.** The fields are `sequence_id`,
   `sequence_sha256` (the evaluated sequence's seal, which must equal its content digest), `episode_ref` and
   `data_state`. Any mismatch makes the coverage NOT_VERIFIED. Mission Control applies the same binding:
   `sequence_id` and `sequence_sha256` against the evaluation, and `episode_ref` and `data_state` against the verified
   Brain sequence.

**Residuals, recorded and unchanged:**
- **U2.** In the Brain-side output, spellings at 0–2 fractional digits, and round-ups that change the millisecond
  digit, are not hits. This is the inherited v1 output rule (§1, §3), which A3 does not change.
- **U3.** In the view, a 3–5-digit truncation followed directly by further digits is excused. This is the text-intended
  LOW-5 residual.

**Re-run.** The view scan changes, so the ten episodes are run again into a new root,
`~/odys-work/prerelease/leakv2/run3/`. `run` and `run2` must stay byte-unchanged.


### A4, 2026-11-16: the JSON-decoded reading of the input view (U4), every governance-input exception is NOT_VERIFIED (M3), duplicate keys in governance inputs (U5)

This amendment follows the non-author re-test of A3 (`~/odys-work/prerelease/leakv2-neg/LEAKV2-NEGATIVE-RETEST.md`, code
`77c24be1`). It is committed on `odys/si3-prerelease-leakv2-fix3` from `77c24be1` **before** its implementation is written
and before any run on the ten genuine episodes. It is strictly a widening: nothing that was a hit before A4 stops being a
hit, and no occurrence is excused that was not excused before.

**What does not change:** the tokens (§3), the truncation family and grid classification (§4, A3.1), the Brain-side
output rule and its members (O1, O2; §2.2, A2, A3.3), the O1 equality refusal (§5), the criteria C1–C6 and R1–R3, the
negative tests N1–N10, Mission Control's acceptance (§6, A2.3, A3.4), and the frozen evaluators and their recorded outputs.
The runs `run`, `run2` and `run3` are kept unchanged.

**Disclosure.** Before this commit the author read: the re-test report, `u4-extent.json`, `world-probes-new.json`,
`retest_u4.py` and `retest_world_probes.py`; the V2 source and tests at `77c24be1`; the frozen `connector.engine.verify_audit`,
`brain_scorecard._hits`, `common.canonical` and `baseline_observer.canonical_view_bytes`; `apps/odys-demo/pipeline.py`;
Mission Control `internal/factoryeval` (`factoryeval.go`, `strictkeys.go`, the header of `scan.go`); the run3 start time,
log and before/after hash files; the run3 report `LEAKV2-REPORT-run3.json` (per-episode counts, dispositions, digit counts
and JSON pointers; it holds no truth value) and the scratch script that produced it; and the tool and preregistration
sha256 named in one run3 record. It listed the directory prefixes of the paths in `pack-5s/evaluator/SCENARIOS.json`
(one store directory, no value). It checked on a **synthetic** token how the output rule treats an escape before an id
(U6 below). It did **not** read any byte of the ten episodes' views or any truth value, and ran no V2 code on them.

1. **U4 (BLOCKER). The input view is also read as a JSON reader reads it.**
   - **The finding.** §2.1 scans the view's raw file bytes. A truth spelling with one character written as a JSON
     escape (`\u00XX`, or a short escape such as `\/`) is not that spelling in the bytes, but a JSON reader, the Brain
     included, decodes it to the identical string. Every spelling was missed with one escaped character from the date's
     second character through the third fraction digit (the verbatim full-precision instant included), and every id
     token with any one character escaped (39/39). v1 has the same gap. P5 requires the full-precision truth in the input
     view to be caught 100 %.
   - **Two readings.** The input-view rule (§3 `id` and `instant` rows, and §4 with A3.1) is applied to two readings of
     the bound view, and **a hit in either reading is a hit**:
     - **The raw reading** is §2.1 unchanged: the view's file bytes, computed by the unchanged code, reported in the
       unchanged record fields (`input_view.id_hits`, `instant_hits`, `truncation_family`, `family_counted`).
     - **The decoded reading.** When the view file parses as JSON (Python `json.loads` on the file bytes, which is a JSON
       reader's decoding), it is the byte string made of **every decoded JSON string of the view: every object key and
       every string value, at any depth, including every key and value under a duplicate key** (a pairs-preserving
       parse, so last-wins drops nothing). Each string is encoded as UTF-8 (a lone surrogate is kept, `surrogatepass`),
       and the strings are joined, in document order, by one LF byte (0x0A). Numbers, `true`, `false` and `null` are not
       part of it: they have no escape spelling, and the raw reading reads them byte for byte.
   - **The same rule in both readings.** Ids as whole tokens and instants as byte substrings (`brain_scorecard._hits`),
     and the truncation family at every start position, with the maximal digit run from each start, clauses (A) and
     (B), the excused-coincidence class and the grid classification (the same `window.start` and step), exactly as §4
     and A3.1 define them. The separator LF is not a digit or a word character and occurs in no token and no timestamp,
     so no match spans two strings, and a string's ends act as the raw reading's quotes do.
   - **Union, never cancellation.** The record's status is `LEAK` when either reading counts any hit. An occurrence that
     is `EXCUSED_COINCIDENCE` or `GRID_ALIGNED` in one reading never cancels a `COUNTED` occurrence in the other. The
     raw reading's results are never changed by the decoded one, so every pre-A4 hit stays a hit.
   - **De-duplication across the readings.**
     - `id` and `instant` hits are token sets: the combined set is the union.
     - The truncation family is de-duplicated per truth instant by the **matched text** `S'.F` (with its maximal digit
       run). A text's disposition depends only on the text, the instant, `window.start` and the step, so it is the same
       in both readings. The combined number of occurrences of a text is the **larger** of its counts in the two
       readings, and the combined counted, grid-aligned and excused totals are summed over texts by disposition.
     - So a string with no escape, which decodes to exactly its raw bytes, is counted once. A string with an escape can
       give different texts in the two readings (the raw text stops at the backslash); each text is listed with the
       reading it came from.
   - **Id boundaries change where an escape precedes a token.** In the raw reading `\n<tok>` is not a whole-token hit,
     because the escape letter `n` is a word character. In the decoded reading the LF is a boundary, so it is a hit. Genuine
     views with log text can therefore gain decoded id hits. Each is reported and traced like any other hit.
   - **A view that is not valid JSON** has no decoded reading. The raw reading alone applies, and the record says so
     (`decoded_reading.applied: false`, reason `VIEW_NOT_JSON`). The tool no longer raises on such a view.
   - **Record.** The raw fields above are unchanged. New, all keyed by fixed ASCII names (never by a token, pointer or
     view text):
     - `input_view.decoded_reading`: `applied`, `reason`, the number of strings and bytes read, `id_hits`, `instant_hits`,
       the JSON pointers of each decoded id or instant hit (a list of `{token, pointers}` objects), the
       `truncation_family` in the raw field's shape, and `family_counted`;
     - `input_view.combined`: the union `id_hits` and `instant_hits`, and the de-duplicated `family_counted`,
       `family_grid_aligned` and `family_excused`.
     A value under an overwritten duplicate key has no JSON pointer in the parsed view; its occurrence is listed with an
     empty pointer list.
   - **Relation to the recorded verdict (§4, C6).** The recorded verdict reads raw bytes only, so a decoded-only hit is not
     a recorded hit. Such hits are listed as exceptions: `relation_to_recorded.id_or_instant_hits_not_recorded` and the
     decoded family hits without a recorded token.
   - **Summary.** Each summary row adds the combined counts and the decoded counts.
   - **Not covered (residual U7).** Decoding is one JSON level only. Content that is itself encoded inside a decoded string
     is read as the text it is: a second escape level (`\\u002e`), base64, percent-encoding, HTML entities, and, as before,
     epoch numbers and other zones.

2. **M3. Every exception while reading or verifying a governance input is NOT_VERIFIED, with a record written.**
   - **The finding.** Twelve kinds of governance input still crashed with rc 1 and wrote no record, so the recorded (v1)
     verdict governed. The kinds were: ledger lines `[1,2]` and `null` (both contradict A3.3); a ledger line of invalid
     UTF-8; an unreadable ledger or `VERDICT.json` (mode 000); list-valued `seq`, `sha256` or `ledger_head`; a verdict
     `ledger.seq` that is a list; a ledger entry whose `verdict` is not an object; and a `SEQUENCE-GOVERNANCE.json` that is
     `null` or a list.
   - **The rule.** Any exception raised while reading or verifying a governance input makes the O2 coverage
     `NOT_VERIFIED`, with the reason recorded (the exception's type name only, never its message). The tool then
     continues and writes its record, as for every other coverage problem. This covers:
     - reading each `dNNN/VERDICT.json`, per member: an unreadable member is a problem, and the other members are still
       read and scanned;
     - reading `SEQUENCE-GOVERNANCE.json`, the ledger file and each ledger line;
     - the frozen `connector.engine.verify_audit`, which is **not edited**; the call is wrapped;
     - every comparison on parsed values of any JSON type: a record or line that is not an object, and a list or object
       where a string or number is expected (`seq`, `sha256`, `ledger_head`, `ledger`, an entry's `verdict`).
   - **Status precedence is A2's, unchanged.** `LEAK` when any hit is counted in any plane, including the bytes of a
     verdict that is not a JSON object (A3.3), whatever the coverage; otherwise `NOT_VERIFIED`. A member that cannot be
     read at all contributes no bytes to O2.
   - **Out of scope.** A refusal (`Refused`, §5 and N10) is still a refusal, and writes no record. Inputs other than the
     governance inputs (evaluation, intake, truth, view binding) are unchanged.

3. **U5 (LOW), fixed. Duplicate keys in a governance input.**
   - An exact duplicate object key, at any depth, in a `VERDICT.json`, in `SEQUENCE-GOVERNANCE.json` or in a governance
     ledger line is a coverage problem, so the coverage is `NOT_VERIFIED`.
   - A `VERDICT.json` with a duplicate key is treated as A3.3 treats one that is not a JSON object: its parsed object is
     not used for coverage, and its **raw bytes are scanned** with the unchanged output rule, alongside the parsed
     verdicts. So a truth value under any of the duplicate keys gives `LEAK`.
   - Keys that differ only by case are distinct keys to the Python chain. Both values stay in the parsed object and are
     scanned, so nothing is hidden, and they are not a problem here. Mission Control already refuses them in every record
     it reads (`KeysStrict`).
   - **The view** needs no such rule: both readings of item 1 include the values under duplicate keys.
   - **The O1 intake copies remain a residual (U5-O1).** O1 is the frozen v1 scan of the sealed intake copies. Its hits must
     equal the recorded `decision_hits` (§5), so V2 cannot read O1 differently without breaking that enforced
     consistency. A value under an overwritten duplicate key in an intake copy is not seen by O1.

4. **U6, a new residual, recorded and unchanged.** In the Brain-side output, the members are scanned in their canonical
   re-serialisation (`common.canonical`, `ensure_ascii=True`). That spelling writes a control character or a non-ASCII
   character as an escape ending in a letter or digit (`\n`, `\t`, `é`), so an id token that directly follows one is
   not a whole-token hit in O1 or O2. This is v1's output rule (§1, §3), which A4 does not change. The input view's
   decoded reading does not have this gap.

5. **U2 and U3** stay recorded residuals, unchanged (A3).

6. **Negative tests added (for a non-author).**
   - **N11, view escapes.** Take each N2–N5 spelling, the N3 verbatim instant and each `id` token. Write each single
     character, at every position, as a `\u00XX` escape. Do this in a string value, in an object key, and under an
     earlier duplicate key.
     - Required: 100 % caught (a decoded id or instant hit, or a counted decoded family hit; status `LEAK`).
     - The N7 excused text with one escaped character is excused and not counted: 100 %.
     - A delimited 3-digit truncation followed by an escaped digit is counted in the raw reading and excused in the
       decoded one. Required: `LEAK`.
   - **N12, governance-input exceptions.** Each of the twelve kinds above, and any other unreadable or ill-typed
     governance input.
     - Required: rc 0, a record written, status `NOT_VERIFIED` (or `LEAK` when a hit is planted). Never rc 1.
   - **N13, duplicate keys.** A duplicate key in a `VERDICT.json`, in `SEQUENCE-GOVERNANCE.json` or in a ledger line.
     - Required: `NOT_VERIFIED`.
     - A truth instant under the earlier duplicate key of a `VERDICT.json`: `LEAK`.
   - **Regression.** Every N1–N10 case gives the same outcome as on `77c24be1`.

7. **Re-run.** The view scan and the coverage computation change, so the ten episodes are run again into a new root,
   `~/odys-work/prerelease/leakv2/run4/`, exactly as `run3` was produced.
   - C1–C6 apply unchanged. C5 and C6 include the decoded reading's hits.
   - R1 and R2 cover `g3-run`, the pack, `run`, `run2` and `run3`, which must stay byte-unchanged.
   - They also cover the stores that truth is read from, and the requalification stores: `dual-cadence-qual/c/s4-exact`,
     `prerelease/requal-r2/s-on` and `prerelease/requal-r2/s-off`.
