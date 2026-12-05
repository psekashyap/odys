# Compound recovery evaluator, DC-1 v2 extension

Contract `odys.factory.v2.compound-recovery.dc1v2.v1`, revision `r1`. Status: **PROPOSED, not adopted.** Until the operator
adopts it, nothing credits a DC-1 v2 recovery.

Revision r1 supersedes r0 (`CONTRACT_SHA256` `1cfa5fd60addeb33b5e5a22a7ff37fc1e2715ca4c25f03e953609ec1388b1253`, merged
at eaf8628, never adopted). It addresses independent review 1
(a private record, not in this repository; NO BLOCKER): MINOR-3, MINOR-4, NIT-7 and
MINOR-8 (section 8).

This is a FACTORY diagnostic recovery crediting rule. It is not QUALIFY qualification and never sets training eligibility.

## 1. Why a separate module

The adopted evaluator, `ops/factory/v2/evaluator/compound_recovery.py`, is `odys.factory.v2.compound-recovery.v1` revision
r2. Its adoption record (`approved/EVAL-COMPOUND-RECOVERY-V1.ADOPTED.json`) pins its bytes and credits IC-2v2, DC-2v2 and
QW-1v2. Its scenario table does not list `V2-DC-1:F02>F01/v2`. Editing r2 would void that adoption, so this extension is a new
module, `ops/factory/v2/evaluator/compound_recovery_dc1.py`. It has its own contract id, its own `CONTRACT_SHA256` and its
own adoption record, `approved/EVAL-COMPOUND-RECOVERY-DC1V2.ADOPTED.json`.

**How it reuses r2 without changing r2** (`compound_recovery_dc1.py:138-160`, `_base()`):

1. It reads r2's bytes.
2. It refuses unless they hash to the pinned `BASE_MODULE_SHA256`.
3. It executes exactly those bytes, with no second read, into a private module object. That object is never put in
   `sys.modules`, and it is never the object that `import compound_recovery` returns.
4. In that private object only, it replaces `CONTRACT`, `CONTRACT_SHA256`, `KEYS` and `module_sha256` with this contract's.

r2's checks read the module-level `CONTRACT` when they run. So all ten r2 checks run unchanged against the DC-1 v2 row,
exactly as r2 runs them for DC-2v2. The real r2 module keeps its state, and the tests prove this (section 5).

## 2. Hashes (this revision)

| Item | sha256 |
|---|---|
| `CONTRACT_SHA256` (canonical JSON of `CONTRACT`, r1) | `ce7a7b977531f6d1e2afafc58b85e3909c51e3452fb6f55d2c694d778db9b998` |
| r0 `CONTRACT_SHA256` (superseded, never adopted) | `1cfa5fd60addeb33b5e5a22a7ff37fc1e2715ca4c25f03e953609ec1388b1253` |
| `evaluator/compound_recovery_dc1.py` (module, r1) | `27569255a40fbcaca955f86c9bc5da1116b21bc2da376abf61a481522dd0b5f1` |
| `evaluator/compound_recovery.py` (r2 base, pinned `BASE_MODULE_SHA256`) | `658969710867ee06448d0d2af626bd54a2b7ac4a51c64fbd30d9db6d4e4798a1` |
| r2 `CONTRACT_SHA256` (pinned `BASE_CONTRACT_SHA256`) | `d1301d440292d67f7107f8cc95ce0ed69904b6865d40d89f86eb3d7a26a47d07` |
| `evaluator/seal.py` | `a4cccd93423045a90ddc7b9c80c7a1df5898a0c00c481a3e9f525953ce6cb089` |
| `executor_config.py` (the gate verifier `verify_gate_file`) | `427d2592da5134712d85aa46a0032130c63453dff7d3af25a414625a60f3846a` |
| `rules/f02_lane.py` (downgrade-only cross-check; recorded, not bound) | `8055032e296189f35d9428df73ffb92e4f254b533b483d83af329f4d281f65fb` |
| `operator/ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh` (r1) | `a2e7a4aa5ece5487165ba611866d67d45b6ce4dbc2e125aa216ff7bd4bfe9fba` |
| fixture gate file `pre-injection-gate.json` | `23f14579b4862dd444f9cea6bd125bef0abbdb1993485d43507af948ade29275` |

## 3. Contract

**Scope: exactly one scenario.**

| Field | Value |
|---|---|
| Scenario | `V2-DC-1:F02>F01/v2` (planner key `DC-1v2`) |
| Executor token | `E4/v11` (shape E4, `scenario_version` 11) |
| Relationship | `causal_chain` |
| Members, in order | `F-SERVICE-LATENCY` (cause), then `F-POD-CRASH` (effect) |
| Distinct services | required; the `f02_path_a.DC1_CONTRACT` relationship refuses the same service |

The following values are copied from r2: phase policy (`arena.phase-policy.v1` and its digest), post-cause offset (20 s),
clearance/journal equality, deferral values, out-of-contract cases, effect member (`CONTROLLER_RECONCILE`) and manifest
schema. Release: `af2ad14de90c1f50373dfe4e690ef00fc12aecec`, the Path A release candidate that implements the gate.

**Verdict rule** (the r2 rule): FAIL on any explicit contradiction. Otherwise INCONCLUSIVE on any missing, unknown or
OUT_OF_CONTRACT evidence. Otherwise PASS. No public function raises on bad input.

**The binding** (`binding_from_record`, `:443-470`) is r2's binding plus three fields from the plan and one from the record:

- `gate_sha256` and `gate_path`, from `PLAN.json experiment.files["pre-injection-gate.json"]`;
- `release_revision`, from `PLAN.json release.revision`;
- r1: `presign_retry_bound`, the D-2 pre-signed K that the planner binds into the spec's F02 step
  (`target.dc1_presign.retry_bound`, `planner.dc1_presign` / `f02_lane.dc1_presign`), read from the lifecycle record's steps.

The three plan fields are read from the same plan bytes whose sha256 the binding carries. A plan that changed in between gives no gate
pin, which makes CR-GATE INCONCLUSIVE.

## 4. Checks (file:line)

The ten r2 checks run unchanged on the private copy, in `evaluator/compound_recovery.py` at r2:

| Check | r2 lines | What it checks for DC-1 v2 |
|---|---|---|
| CR-SEAL | `:408-419` | The stage is re-verified against its seal pin (`seal.verify_structure`). |
| CR-BINDING | `:211-246`, `:421-425` | The scenario is in this contract (anything else FAILs), with token `E4/v11`, `causal_chain`, ordered members `[F-SERVICE-LATENCY, F-POD-CRASH]` on distinct services, a planned episode id and a plan sha256. |
| CR-IDENTITY | `:428-468` | The sealed `STAGE-SUMMARY.json` `plan_sha256` equals the planned plan. There is exactly one manifest, with the planned episode and seed, `(E4/v11, E4, 11)`, and exactly those two members in order. |
| CR-TIMESTAMPS | `:479-484` | Every instant is strict RFC 3339. |
| CR-POLICY | `:344-403`, `:486-488` | The pinned release policy and digest, and the phase bounds. |
| CR-MEMBERS | `:490-546` | Exactly the two member journals. Both are applied, removed (`cleared_at` equals `removed_at`) and OBSERVED on their bound targets. The effect journal's recovery mode is `CONTROLLER_RECONCILE`. A missing cause removal is a FAIL (cause not removed). |
| CR-RELATION | `:548-570` | Members are applied in order inside the window. The effect is applied while the cause is still active (`applied_b < removed_a`). |
| CR-RECOVERY-A | `:572-592` | The cause is RECOVERED from its own clearance (the release's cause recovery). |
| CR-RECOVERY-B | `:594-677` | F01 anchor `AFTER_CAUSE_REMOVAL`, recovery start exactly at cause removal + 20 s (earlier is premature and FAILs), no deferral, and the anchored confirmation rule (`:278-314`). |
| CR-AGGREGATE | `:679-697` | Both members RECOVERED, and the manifest decision and diagnostics agree. |

**The one new check, CR-GATE**, is in `evaluator/compound_recovery_dc1.py:209-289` (`_gate_problems`) and `:167-206`
(`_consistency_problems`, r1). It is applied in `_evaluate` (`:325-343`). It runs whenever CR-SEAL passed. It re-verifies the seal and reads the sealed manifest
`pre_injection_gate` record, the one `dataset/manifest_gate.go` validates and arena-gate `gateManifest` writes at af2ad14.

| Condition | Result | Line |
|---|---|---|
| The plan stages no 64-hex gate pin | INCONCLUSIVE | `:217` |
| The plan names no release | INCONCLUSIVE | `:220` |
| The plan's release is not af2ad14 | FAIL | `:222` |
| r1 (MINOR-4): manifest `provenance.source_revision` absent or empty | INCONCLUSIVE | `:232` |
| r1 (MINOR-4): `source_revision` is not exactly `af2ad14de90c1f50373dfe4e690ef00fc12aecec` (any suffix, including the fixture generator's `-SCRATCH-HARNESS` test-only marker, is refused) | FAIL | `:234` |
| r1 (MINOR-4): `provenance.source_modified` is true | FAIL | `:236` |
| The manifest has no `pre_injection_gate` (an ungated run) | INCONCLUSIVE | `:239` |
| Gate schema is not `arena.factory.pre-injection-screen.v1` | FAIL | `:244` |
| Gate sha256 is not the plan's staged pin | FAIL | `:246` |
| K is not an integer >= 1 | FAIL | `:249` |
| No screen record | INCONCLUSIVE | `:252` |
| `record.retry_bound` is not K | FAIL | `:256` |
| Verdict is `SCREEN_REFUSED` | FAIL | `:259` |
| Any other verdict (not `SCREEN_ADMITTED`) | INCONCLUSIVE | `:262` |
| Admitted with an `unavailable_cause` | FAIL | `:264` |
| Projection or ceiling is not numeric | INCONCLUSIVE | `:267` |
| Not `projected < ceiling <= 300` | FAIL | `:269` |
| r1 (MINOR-3): `metric` is not `internal_http_rps` (absent: INCONCLUSIVE) | FAIL | `:172-173` |
| r1 (MINOR-3): no `baseline_median_rps` | INCONCLUSIVE | `:176` |
| r1 (MINOR-3): B is not finite and > 0 | FAIL | `:178` |
| r1 (MINOR-3): `projected_rps` differs from B x A x K x stress (relative tolerance 1e-9) | FAIL | `:182` |
| r1 (MINOR-3): the projection cannot be recomputed (A, stress or K not numeric) | INCONCLUSIVE | `:185` |
| r1 (MINOR-3): baseline window undated or invalid | INCONCLUSIVE | `:193` |
| r1 (MINOR-3): baseline window ends before it starts | FAIL | `:195` |
| r1 (MINOR-3): the episode interval is undated | INCONCLUSIVE | `:197` |
| r1 (MINOR-3): baseline window outside [episode_start, episode_end] | FAIL | `:199` |
| r1 (MINOR-3): baseline window ends after the first member application (the screen must precede injection) | FAIL | `:202` |
| r1 (MINOR-3): manifest K differs from the D-2 pre-signed K, when the record binds one | FAIL | `:205` |
| The staged gate file does not re-verify (`executor_config.verify_gate_file`: pin, canonical bytes, floors) | INCONCLUSIVE | `:276` |
| The record's (ceiling, A, stress) differs from the staged gate (as `f02_lane` review r1 NIT-3) | FAIL | `:279` |

When none of these apply, `rules/f02_lane.gate_evidence(run_dir, episode, compound=True, gate_sha256=pin)` must also report
no problem, otherwise the result is INCONCLUSIVE (`:284-288`). This cross-check can only downgrade a verdict, which is why
`f02_lane.py` is recorded in every result but not bound by the adoption.

**Governance:**

- `adoption_status` (`:346-410`) applies r2's record rules: every path component is a real directory or regular file
  (symlinks are refused), plus the schema, decision, contract id, revision and sha, `approver_is_human` true, a non-empty
  approver, a valid `adopted_at`, and `scenarios == [V2-DC-1:F02>F01/v2]`.
- It also requires `module_sha256`, `base_module_sha256`, `seal_module_sha256` and `gate_module_sha256` to equal the bytes
  on disk now. Separately, the base on disk must equal the pinned r2; r1 (NIT-7) reports that mismatch in its own words
  (`:406-408`: "the base evaluator compound_recovery.py on disk hashes to X, not the pinned adopted r2 Y").
- `credit` (`:413-427`) credits only on PASS AND adoption.
- `credit_record` (`:473-485`) does what r2's does.
- The module only opens files read-only (`'rb'`), as a test asserts. It never writes an adoption.

**Wiring.** Only DC-1v2 handling changed:

- `campaign.classify` (`campaign.py:330-347`): a VALID, OBSERVED DC-1v2 record is PASS only when the aggregate recovery is
  RECOVERED and `compound_recovery_dc1.credit_record` credits it. r1 (NIT-7): a credited PASS carries the reason
  "DC-1v2 recovery recovery credited under <contract> r1 (<sha12>)". When the extension is adopted but does not credit, the
  INCONCLUSIVE reason names this evaluator and its reason, not the stale Path A note. When it is not adopted, the unchanged
  Path A `recovery_credit` text is printed, plus this evaluator's reason.
- `factory_cli.family_status` (`factory_cli.py:937-945`, `:958-965`): a DC-1v2 episode is LIVE only on the aggregate
  RECOVERED AND credit. It also reports `compound_recovery` (contract, revision, adoption, per-episode verdict). r1 (NIT-7):
  `recovery_credit` is `compound_recovery_dc1.recovery_credit_text` (`:430-440`): "CREDITED under ... for <episodes>" when
  any episode is credited, "credited only on a PASS ..." when adopted with none credited, and otherwise the bound Path A
  text plus "the extension ... exists but is NOT adopted". `f02_path_a.DC1_CONTRACT` itself is not edited.
- `factory_cli.scorecard` (`factory_cli.py:340-345`): a DC-1v2 scorecard carries this contract's `compound_recovery`
  section.

`f02_path_a.DC1_CONTRACT` (bound by the D-2 lift) and r2 are not edited.

## 5. Tests and evidence

**`ops/factory/v2/tests/test_v2_compound_recovery_dc1v2.py`: 48 tests at r1** (37 at r0, plus the r1 classes `Review1` (8)
and `Review1Script` (3)). On the r0 tree (69e094c), 12 of the 48 fail: the 8 `Review1` tests, the 3 `Review1Script` tests, and
`test_campaign_classify_dc1v2_needs_pass_and_adoption` (which now requires the NIT-7 credited reason). r0 test results at r0: Before the change, all 37 fail: the module did not
exist, so the import fails. With only the module, script, doc and fixtures added and the wiring left at `202c629`, these
four still fail:

- `test_campaign_classify_dc1v2_needs_pass_and_adoption`
- `test_family_status_dc1v2_needs_pass_and_adoption`
- `test_scorecard_reports_the_dc1v2_claim`
- `test_docs_record_the_current_shas`, when the doc is absent

**r2 is unchanged** (`R2Unchanged`):

- The bytes of `compound_recovery.py` are `6589...98a1`, and r2's `CONTRACT_SHA256` is `d1301d44...`.
- The value and object of r2's `CONTRACT`, plus its `CONTRACT_SHA256`, `KEYS`, adoption path and `module_sha256`, are
  identical before and after a DC-1 v2 evaluation, adoption and credit.
- r2's verdicts on its own fixtures are identical before and after: IC-2v2 PASS, DC-2v2 PASS, QW-1v2 PASS, DC-2v2 premature
  FAIL.
- No private module is registered.
- r2 still refuses DC-1 v2, and the extension refuses r2's scenarios.
- The r2 adoption record and the DC-1 v2 adoption record are independent of each other.

Also run, unchanged and passing:

- `test_v2_compound_recovery_eval.py` (r2): 56
- `test_v2_patha_control_plane.py`: 29
- `test_v2_patha_r1.py`: 12
- `test_v2_campaign.py`: 19
- `test_v2_compounds_v2.py`: 15

**Fixtures** (`ops/factory/v2/tests/fixtures/compound_recovery_dc1v2/PROVENANCE.json`) are REAL output of the af2ad14 Go
harness. The source is an extracted archive of af2ad14 `arena/`. The generator is the scratch test
`zz_scratch_dc1v2_fixture_test.go.txt`, run with local go1.22.12, `GOPROXY=off GOFLAGS=-mod=readonly` and the read-only
module cache. The runner ran with `PreInjectionGate` (the F02-MTA-1 floor screen, K = 2) and a screen probe, and each
manifest went through the release `dataset.Write` / `Validate`, including `validatePreInjectionGate`.

| Fixture | Run | Verdict |
|---|---|---|
| `dc1v2_pos` | Admitted at 160.75 rps against 300 | PASS |
| `dc1v2_neg_premature` | | FAIL, CR-RECOVERY-B |
| `dc1v2_neg_cause_not_removed` | | FAIL, CR-MEMBERS (cause not removed) |
| `dc1v2_neg_gate_refused` | `ErrScreenRefused` at 643 rps, nothing injected | FAIL, CR-GATE |
| `dc1v2_neg_gate_absent` | Ungated E4/v11 | INCONCLUSIVE, CR-GATE only |
| `dc1v2_neg_wrong_token_e4v4` | E4 v4 | FAIL, CR-IDENTITY |

The tests DERIVE the factory-run provider refs (`target/svc-cart`, `target/svc-orders`), because the fake world writes
`kubernetes/...` and `workload-control/...`. r1: they also DERIVE `provenance.source_revision`. The REAL fixtures carry the
generator's test-only marker `af2ad14...-SCRATCH-HARNESS`; `stage()` asserts that marker and rewrites it to the exact
revision. The evaluator never accepts the marker: a verbatim fixture FAILs CR-GATE. They write a SYNTHETIC `PLAN.json` and `STAGE-SUMMARY.json`. Other negatives are
SYNTHETIC single-field edits: pin mismatch, wrong release, K = 0, K mismatch, projection >= ceiling, ceiling > 300,
unavailable cause, an unknown verdict, a record screened with another A, an altered staged gate, a lane cross-check
downgrade, the anchor, the 20 s offset, members, an extra journal, policy, aggregate and seal.

## 6. Review checklist

- [ ] `compound_recovery.py` and `seal.py` are byte-identical to their adopted shas (`git diff 202c629 --
      ops/factory/v2/evaluator/compound_recovery.py ops/factory/v2/evaluator/seal.py` is empty).
- [ ] `_base()` executes only the bytes it hashed, refuses any other sha, and never registers or mutates the real r2 module.
- [ ] The DC-1 v2 scenario row equals `planner.COMPOUNDS['DC-1v2']`, `f02_path_a.DC1_ID` and `RELEASE_REVISION`.
- [ ] The CR-GATE FAIL/INCONCLUSIVE split follows the r2 convention: contradiction is FAIL, missing is INCONCLUSIVE.
- [ ] Adoption binds the contract, this module, r2, `seal.py` and `executor_config.py`, and nothing writes the record.
- [ ] The wiring changes only DC-1v2 crediting, and every other scenario is byte-identical (the r2, campaign and compounds
      tests pass unchanged).
- [ ] The fixture provenance and the scratch-test sha match `PROVENANCE.json`.
- [ ] The script pins equal section 2.

## 7. Adoption steps (operator only)

(r1: the script adopts revision r1 only; r0 is never adopted.)

1. Review this document and the diff of branch `eval-dc1v2`, then merge it into the checkout at `~/odys`. An agent never
   merges or pushes it.
2. Run `bash ~/odys/ops/factory/v2/operator/ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh` yourself. The script then:
   - recomputes the contract, module, base, seal and gate shas, and refuses unless they equal the pins;
   - asks for your name and an explicit decision: exactly `ADOPT`, or your own full text that contains the contract sha256;
     anything else is refused (r1, MINOR-8);
   - refuses a symlinked or non-directory `approved/` (lstat), then writes
     `~/factory-store/approved/EVAL-COMPOUND-RECOVERY-DC1V2.ADOPTED.json` once, mode 0444 (`O_EXCL | O_NOFOLLOW`);
   - prints `adoption_status: adopted True`, and exits non-zero with `NOT ADOPTED` when the post-write adoption_status says
     otherwise (r1, MINOR-8).

   It never touches the r2 record. `ODYS_FACTORY_STORE` and `ODYS_REPO` override the store and checkout, for a scratch-store
   test only.
3. From then on, `campaign.classify`, `family_status` and `scorecard` credit a DC-1 v2 recovery only on this evaluator's
   PASS. Any later byte change to the extension, r2, `seal.py` or `executor_config.py` voids the adoption automatically.

The script was tested on scratch stores only. Some of these are automated in `Review1Script`:

- an empty name is refused;
- an empty decision, `yes` or a lowercase `adopt` is refused;
- a decision text containing the contract sha is accepted;
- `ADOPT` writes a 0444 record and reports adopted True;
- a second run is refused (write-once);
- a symlinked `approved/` is refused, and nothing is written through it;
- a checkout with a modified module is refused.

The post-write NOT ADOPTED exit is unreachable once every pin matches, so it is asserted from the script text.

## 8. Revision r1 (independent review 1)

| Finding | Change |
|---|---|
| MINOR-3 | CR-GATE checks the record's internal consistency: metric, B finite and > 0, projected == B x A x K x stress, and a baseline window inside the episode and before the first injection. It also checks K against the D-2 pre-signed K when one is bound. |
| MINOR-4 | The manifest `provenance.source_revision` must be exactly af2ad14, and `source_modified` must not be true. The fixture marker is DERIVED away in the tests only. |
| NIT-7 | The classify and family_status texts say when the adopted extension credits a recovery, and the base-sha problem has its own text. `f02_path_a.DC1_CONTRACT` is not edited. |
| MINOR-8 | The script requires exactly `ADOPT` or a decision text containing the contract sha, exits non-zero when the post-write status is not adopted, and refuses a symlinked `approved/`. |

## Rebinding to 72427b7 (F02-PATHA-DC1V2-REBIND-72427B7.md)

`GATE_RELEASE` is now 72427b7 (`72427b77eb70b2c86df32ba21b2e254eab12db0c`). The gate, harness and dataset source are identical
to af2ad14's, and this evaluator was never adopted on af2ad14. Current identities, which supersede the af2ad14 values above
for adoption:

| Item | sha256 |
|---|---|
| CONTRACT_SHA256 (dc1v2.v1 r1, rebound) | `6ab14c547fbb3573057fd8c699b995c43255df7aa467a60f88379114e6e5c89c` |
| module `evaluator/compound_recovery_dc1.py` | `c45f5b92718b0c456807f7e7634bb56b5dfb82d0a00c15dfc93e009e9cc47e81` |
| base r2 module `evaluator/compound_recovery.py` (unchanged) | `658969710867ee06448d0d2af626bd54a2b7ac4a51c64fbd30d9db6d4e4798a1` |
| `evaluator/seal.py` (unchanged) | `a4cccd93423045a90ddc7b9c80c7a1df5898a0c00c481a3e9f525953ce6cb089` |
| `executor_config.py` gate verifier (unchanged) | `427d2592da5134712d85aa46a0032130c63453dff7d3af25a414625a60f3846a` |
| adoption script `ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh` | `f60ca5ee2582b5616d524be034260e8e1e39577ed57af460e4da5ee08356bfaf` |

## Revision r2: rebinding to f38adc38 (branch `factory-catalog-f02-dc1-rebind`, NOT adopted)

- **Gate releases:** `GATE_RELEASES = (72427b7…, f38adc38…)`, and `GATE_RELEASE` is the last of them. The gate, E4/v11 harness
  and manifest sources are object-identical at both revisions (`catalog.RELEASE_BINDINGS` `source_identity`, verified with
  `git rev-parse`).
- **Checks:** the plan's release and the manifest `provenance.source_revision` must each be one of them, and must equal each
  other.
- **72427b7 episodes:** they evaluate exactly as under r1.
- **Adoption:** r1 stays adopted under its own record (`approved/EVAL-COMPOUND-RECOVERY-DC1V2.ADOPTED.json`, contract
  `6ab14c54…`). That record never credits r2. r2 needs its own human adoption, `approved/EVAL-COMPOUND-RECOVERY-DC1V2-R2.ADOPTED.json`,
  through `ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh` (now pinned to r2).

| Item | sha256 |
|---|---|
| CONTRACT_SHA256 (dc1v2.v1 r2) | `62beda95ee60c4a4e3002ad3f5ebedf33d1bcff307fb7249b40ccf269e854098` |
| superseded r1 CONTRACT_SHA256 (adopted, kept) | `6ab14c547fbb3573057fd8c699b995c43255df7aa467a60f88379114e6e5c89c` |
| module `evaluator/compound_recovery_dc1.py` (r2) | `2383f2beb08706f96645261fb5002f8b766f987f06c11a493a45aa019f18bc83` |
| base r2 module `evaluator/compound_recovery.py` (unchanged) | `658969710867ee06448d0d2af626bd54a2b7ac4a51c64fbd30d9db6d4e4798a1` |
| base r2 CONTRACT_SHA256 (unchanged) | `d1301d440292d67f7107f8cc95ce0ed69904b6865d40d89f86eb3d7a26a47d07` |
| `evaluator/seal.py` (unchanged) | `a4cccd93423045a90ddc7b9c80c7a1df5898a0c00c481a3e9f525953ce6cb089` |
| `executor_config.py` gate verifier (unchanged) | `427d2592da5134712d85aa46a0032130c63453dff7d3af25a414625a60f3846a` |
| adoption script `ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh` (r2) | `7b3907b6ba6261c63a759f5088968add7ee3348faf7c6a37d0dd16d07100d3a3` |

### r2 amended by the 3f5b8d5f port (branch `factory-port-3f5b8d5f`, NOT adopted)

- **What changed:** r2 was never adopted, so it is amended in place. `GATE_RELEASES` now also lists the consolidated
  candidate `3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53`, whose gate, harness and manifest sources are object-identical.
- **Old releases:** 72427b7 and f38adc38 remain only so that their sealed evidence still evaluates. New launches are bound
  to `rules/f02_path_a.RELEASE_REVISION`, which is 3f5b8d5f.
- **Superseded values:** the r2 values above (`62beda95…`, `2383f2be…`, `7b3907b6…`) are replaced by the current values in
  the table below.

| Item | sha256 |
|---|---|
| CONTRACT_SHA256 (dc1v2.v1 r2, amended) | `60feb42105ccc4e8d5217403aa5ed6dee9f93f7088740e2fbf59b91501358142` |
| module `evaluator/compound_recovery_dc1.py` | `06fc4491551cc97cd2a8c97a803552d8f23cf4cebdc789dbb308e51cfd799625` |
| base r2 module / base contract / `seal.py` / `executor_config.py` | unchanged: `65896971…` / `d1301d44…` / `a4cccd93…` / `427d2592…` |
| adoption script `ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh` | `1e474c2ee05799d88a424d6c41dd819efe3660efbf9db0d0767f51018ec5b392` |

## Credit is the evaluator's own result (no adoption record), and no source is pinned

The operator adoption gate is removed from both evaluators. `credit()` in `evaluator/compound_recovery.py` (r2: IC-2v2,
DC-2v2, QW-1v2) and in `evaluator/compound_recovery_dc1.py` (DC-1v2) credits recovery exactly when the evaluator's verdict
is PASS. No `approved/*.ADOPTED.json` record is read, and `adoption_status()` no longer exists. `family_status` still
credits only on that PASS together with the independent aggregate recovery (RECOVERED).

The DC-1 v2 extension pins no source (Rule 6). `BASE_MODULE_SHA256` is gone. So are the module, base, `seal.py`,
`executor_config.py` and `f02_lane.py` source hashes that an adoption used to bind. The extension still executes r2's source
as a private module object. It refuses unless that object's contract is the r2 contract content it extends
(`BASE_CONTRACT_SHA256`), which is a hash of data. Its own `CONTRACT` no longer embeds a module hash or an adoption entry, and
its results record no source hash. The hashes in the earlier sections are history.

| Item | sha256 |
|---|---|
| CONTRACT_SHA256 (dc1v2.v1 r2, no adoption gate, no source pin) | `534e476506819544236ae33f6d99bd83a9af1fb66e21f87171b0369dc716d89d` |
| base r2 CONTRACT_SHA256 (`BASE_CONTRACT_SHA256`, unchanged) | `d1301d440292d67f7107f8cc95ce0ed69904b6865d40d89f86eb3d7a26a47d07` |
