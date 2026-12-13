# Evaluation

This page describes how ODYS judges an experiment and an observer's response to it, what has been measured, and what
cannot be claimed. In short: the method is implemented and tested on synthetic fixtures in this repository; the live
runs of 2026-12-07 to 2026-12-11 on one cloud VM are summarised in [LIVE-VALIDATION.md](LIVE-VALIDATION.md), with their
sealed evidence kept outside this repository; earlier lab episodes exist only as private records; and no result here
is a detection rate or a qualified scientific finding.

## The experiment and evaluation lifecycle

```mermaid
flowchart TB
  subgraph RUN["1. Episode on the lab"]
    direction LR
    A["odys run<br/>on a cluster<br/>ODYS created"]:::human --> B["Plan and<br/>admission<br/>safety policy,<br/>host gate"]:::core
    B --> C["Isolated world<br/>from a seed;<br/>traffic, healthy<br/>baseline"]:::writer
    C --> TS["Truth sealed<br/>before the fault"]:::truth
    TS --> E["Bounded fault<br/>guard every 15 s"]:::writer
    E --> F["Fault removed,<br/>cleanup verified,<br/>world destroyed"]:::writer
    F --> H[("Sealed stage<br/>SHA256SUMS")]:::writer
    E -. "live lane" .-> LO["Live remediation loop<br/>Brain, governance;<br/>in mode auto the<br/>Engine acts once"]:::exp
  end

  subgraph POST["2. After the seal: offline, read-only on the sealed stage"]
    direction LR
    P["Evidence pack<br/>verifies the<br/>archive"]:::core
    P --> BS["Brain-safe plane<br/>models, Brain,<br/>governance;<br/>decisions sealed"]:::core
    P --> TR["Evaluator plane<br/>ground truth"]:::truth
    BS --> EV["Independent<br/>evaluation"]:::truth
    TR -- "read only after<br/>the decisions<br/>are sealed" --> EV
    EV --> Q["Episode science<br/>Q1: did it work?<br/>Q2: usable as<br/>a sample?"]:::truth
    Q -.-> X["QUALIFY protocol<br/>not adopted:<br/>Q2 is REFUSE"]:::planned
  end
  RUN --> POST

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef truth fill:#fdecec,stroke:#c53030,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  classDef exp fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c,stroke-dasharray:5 3
  classDef private fill:#f1ebfa,stroke:#6b46c1,color:#1a202c,stroke-dasharray:5 3
  classDef planned fill:#f4f4f4,stroke:#8a8a8a,color:#4a4a4a,stroke-dasharray:5 3
  style RUN fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
  style POST fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
```

1. **Admission.** The Factory admits one scenario at a time against the catalog, the safety policy and the host gate,
   on a cluster that ODYS created. There is no approval step ([SAFETY.md](SAFETY.md#who-can-start-an-experiment)).
2. **Isolation.** The executor generates the world from its seed, deploys it into its own namespace, drives traffic
   and records a healthy baseline in the same world.
3. **Truth sealed before the fault.** The episode's truth record is sealed before the fault is injected.
4. **Bounded fault and observation.** The fault runs within its bounds while the guard checks the world every 15
   seconds. During `odys run` the live lane writes Brain-safe views, and the live remediation loop
   (`apps/odys-cli/live_loop.py`) runs the Brain and governance on them while the episode runs; in mode `auto` the
   connector Engine executes at most one governed action ([SAFETY.md](SAFETY.md#the-executor)).
5. **Removal and cleanup.** The executor removes the fault, checks recovery, cleans up and destroys the world. The stage
   is sealed with a `SHA256SUMS` list.
6. **Two planes.** After the seal, the evidence pack splits the episode into Brain-safe views and the evaluator's
   truth. Models, Brain and governance run on the Brain-safe views only, and their decisions are sealed.
7. **Independent evaluation.** Only then does the evaluator read the truth, and then it runs the post-seal leakage
   check ([LEAK-VERDICT-V2](#leak-verdict-v2)).
8. **Episode science.** Each episode gets two separate answers: did the experiment work, and may it be used as a
   scientific sample.

## Fixed episode timing

Every Factory episode uses the same timing, whatever the mode or scenario, so the schedule never tells the Brain whether
a remediation may run. The arena harness owns these numbers (`arena/internal/episodeharness`); the Python mirrors are
`factory/executed_recovery.py`, `factory/planner.py`, `factory/family_inputs.py` and `apps/odys-cli/live_loop.py`.

| Quantity | Value |
|---|---|
| Live view cadence | 15 s |
| Fault onset | drawn in [180 s, 240 s] after the window starts |
| Detection allowance | 120 s |
| HIGH approval TTL | 300 s |
| Evaluation window | 180 s, measured from the end of the action |
| Fault backstop | onset + 600 s (120 + 300 + 180), unless an ODYS remediation cleared the fault first |
| Approval budget | the earlier of the request's expiry and onset + 420 s (backstop less the evaluation window) |
| Recovery tail after the backstop | at least 180 s |
| Capture window | 1,020 s (17 min) = 240 + 600 + 180 |

An executed action's recovery is credited only when the action's end plus 180 s falls at or before the backstop.

The approval budget is decided by the evaluator (`factory/decision_eval_executed.py`), which reads the onset and the
backstop from the sealed truth. The live loop cannot see the onset. It stops waiting at the incident's `opened_at`
+ 420 s, which is never earlier than onset + 420 s. When the two disagree the evaluator's answer stands: an approval
the loop accepted after onset + 420 s earns no credit.

## What the evaluators measure

The evaluator, `factory/decision_eval.py`, is separate from the Brain: nothing in it is read by Brain-side code, and
it refuses to write where Brain-side code reads. It writes `eval-seq/SEQUENCE-EVALUATION.json` and
`<episode>/SCORECARD.json` per episode, and `CAMPAIGN-SCORECARD.json` over a campaign
(`python3 -I -B factory/decision_eval.py episode RUN/EP` or `campaign DIR`).

Our own source files are not hash-pinned. A change to how results are judged shows in the commit history, and every
record embeds the commit that produced it. Content hashes are kept for data and evidence: sealed episodes, decisions,
the truth-access ledger, model artifacts and build manifests.

| Measure | Meaning |
|---|---|
| Future information | every view pointer a decision cites is timestamped at or before its data cutoff |
| Evidence fidelity | each cited item is in the sealed view; a model score counts only if it was admissible at the cutoff |
| Component, mechanism, root cause | whether the decision names the faulted component and mechanism; a refuted hypothesis earns no credit |
| Confidence calibration | whether stated confidence matches the outcome |
| Phase-aware action | whether a recommended action fits the fault's phase; an action after the symptom resolved counts against it |
| Governance compliance | the decision against its recorded governance verdict |
| Detection | time from the fault's onset to the Brain's first detection, at the resolution of the timestamps |
| Recovery | actual against hypothetical recovery; the Brain is never credited with the Factory's own fault removal |
| Leakage | whether any evaluator-private token appears in the Brain's input, output or governance verdicts ([LEAK-VERDICT-V2](#leak-verdict-v2), `factory/post_seal_leakage.py`) |

The evaluator refuses to score when a seal does not verify, or when the truth was read for that episode at or before
the time the decisions were sealed. Every truth access is appended to `TRUTH-ACCESS.jsonl` before the truth is read
(`TRUTH_READ_BEFORE_SEAL` otherwise). An episode whose lifecycle is not VALID, or whose journal instants do not parse,
is `NOT_EVALUABLE`. The live remediation loop's record of an episode (`LIVE-LOOP.json`) is a separate input: the
evaluator seals its intake before it reads the truth, then scores the loop's decisions, executions, approvals and their
recovery apart from the sequence (`eval-seq/LIVE-EVALUATION.json`, `factory/decision_eval.py`).

## LEAK-VERDICT-V2

The post-seal leakage verdict (`factory/post_seal_leakage.py`, rule `LEAK-VERDICT-V2`, schema
`odys.post-seal-leakage.v2`) answers one question per evaluated episode: did anything the Brain must never know reach
what it read or what it wrote? The evaluator runs it as its seventh step, after the decisions are sealed and after it
has read the truth through the access gate, and writes the record to `eval-seq/POST-SEAL-LEAKAGE.v2.json`, bound to
the sequence evaluation beside it.

The tokens it searches for come from the episode's fault journal and lifecycle record: identifiers (fault id,
idempotency key, provider reference, world owner, recovery mode and intent, fault parameter names, experiment id, spec,
content and seal SHA-256, seed and family name), the journal instants at full precision, and the applied and removed
instants at millisecond precision.

| Plane | What is scanned | Rule |
|---|---|---|
| O1, Brain output | the sealed sequence, decisions and traces | identifiers as whole tokens; instants and millisecond prefixes as substrings; nothing excused |
| O2, governance | each decision's governance verdict | the same rule; in addition every decision must have its verdict, bound by digest to `SEQUENCE-GOVERNANCE.json` and to its entry in the verified, hash-chained governance ledger (coverage `VERIFIED`) |
| View, Brain input | the sealed Brain view the sequence is bound to, as raw bytes and as every decoded JSON key and string | identifiers and full-precision instants as in O1; the applied and removed instants also by truncation: a view timestamp matches when its fraction equals the truth instant rounded down or up to 3 to 9 digits, or when it has the same second and the same first 6 fraction digits |

Two kinds of view match are reported but not counted. A match within 1 ms of the view's scrape grid (every 15 s or
5 s from the window start) is `GRID_ALIGNED`, because every metric series has a sample there. A timestamp that only
shares the truth instant's millisecond is `EXCUSED_COINCIDENCE`. A full-precision journal instant with no
sub-millisecond digit (the whole-second fault backstop and recovery deadlines) that lies on that grid and occurs in the
view only as the exact, unescaped value of metric sample times (`metrics[].samples[].at`), in the raw bytes and in the
decoded reading alike, is also `GRID_ALIGNED` (`instant_grid_aligned`): that sample time follows from the window and the
step, which the Brain reads anyway. The same instant anywhere else in the view (a key, a log, span or event time, a
message, a sample value, a window bound, an escaped spelling) or off the grid is still counted.

The verdict is `LEAK` when any counted match exists, `NOT_VERIFIED` when there is none but the governance coverage of
a sequence with decisions is not verified, and `PASS` otherwise; `ok` is true only for `PASS`. In the evaluator, `LEAK`
fails the episode and `NOT_VERIFIED` makes it `NOT_EVALUABLE`. Mission Control accepts a bundle's verdict only when it
binds to the same episode, evaluation, sequence and view, and then lets it decide; `ok:false` refuses the export, and a
v2 verdict can never clear a hit in the Brain's output that the recorded evaluation found
([SECURITY-MODEL.md](../apps/odys-mission-control/docs/SECURITY-MODEL.md)).

## Earned model authority

Each model stream version the Brain fuses (M1, M3, M4) holds one level: `SHADOW` (recorded only) or `ADVISE` (raises
confidence and appears in explanations, reports and root-cause ranking; the committed default). The contract also
defines `ACT_LOW`, but in v1 nothing honours it: the Brain and governance cap every stream at ADVISE (one constant,
`AUTHORITY_CAP` in `contracts/odys_contracts.py`), so no model stream is ever the basis of an action. No model ever
triggers a HIGH action. M2 and M5 are not fused by the Brain, so no level applies to them, and they are excluded from
promotion.

Only the evaluator changes a level (`factory/model_authority.py evaluate`), from verified campaign scorecards, one step
per evaluation, with thresholds in `factory/policy/model-authority-policy.json`: at least 30 fault and 30 healthy
episodes, a 95 % Wilson lower bound on window precision of at least 0.9, a 95 % Poisson upper bound of at most 0.5
false incidents per healthy hour, and a median detection delay no worse than the rules'. Values may only be made
stricter.

**Promotions are report-only in v1.** The evaluator computes every promotion, but never writes it into the levels file.
It records `WOULD_PROMOTE` in `<work root>/MODEL-AUTHORITY-CHANGES.jsonl` with the step (`from`, `to`), the episodes it
counted and the metrics that justify it. **Demotions apply**, because they only lower authority: a stream drops to
SHADOW when more than half of its records abstain or a record is invalid, and one level on drift (more than 10 % of
healthy windows scored anomalous) or a worse scorecard (precision, false incidents, or a detection delay worse than the
rules'). A new model version starts at SHADOW, and with report-only promotions it stays there in an evaluator work root until the committed default (`apps/odys-models/MODEL-AUTHORITY.json`) is regenerated. Every assessment is appended to the change log with its metrics and
evidence. The Brain reads only `{stream, model_version, level}`, once per campaign, from a pinned copy (`brain.py
authority-pin`).

**Fresh evidence.** An episode counts toward a (would-be) promotion of a version only when all of these hold:
1. its world was generated after the version was frozen: the scorecard's `world_generated_at` is later than the
   inventory stream's `frozen_at`. If either time is missing or malformed, the episode does not count
   (`FRESHNESS_UNKNOWN`); a world generated at or before the freeze is `WORLD_BEFORE_FREEZE`. No time is guessed.
2. its world is outside the version's declared training worlds (`TRAINING_WORLD`, `UNKNOWN_WORLD`);
3. it was never counted before.

Today neither time is recorded: the bundle inventory has no `frozen_at` for M1, M3 or M4, and no scorecard carries its
world's generation time. Writing both, together with `training_worlds`, at packaging is planned for a later version. Until then no episode
counts toward a promotion, and the change log says why.

Every model version must declare its training worlds in the bundle's model metadata,
`research/manifests/SIX-STREAM-INVENTORY.json` under the model root: each entry of `streams` carries

```json
"training_worlds": ["<world_bundle_sha256>", "..."]
```

a non-empty list of distinct lowercase 64-hex `world_bundle_sha256` values, the group key of the world-group split
(`arena.day9.world-group-split.v1`) of the groups the version was fitted on. The model runtime reads it through
`apps/odys-models/odys_models/inventory.py` and scores the same without it. A version whose list is missing, empty or
malformed is never (would never be) promoted (`TRAINING_WORLDS_UNDECLARED`); it keeps its level, and can still be
demoted on model health, drift or a worse scorecard. Demotion needs neither the declaration nor the times.

**Counted once.** An episode is its `episode_id`, assigned when the episode ran. Its scorecard's path, its bytes and its
world digest are not part of it, so a re-evaluated scorecard, a copied campaign directory or a changed world record is
the same episode. Seen twice in one evaluation it is `DUPLICATE_EPISODE`; cited by an earlier verdict of the version
(`WOULD_PROMOTE`, a demotion) it is `CITED_BEFORE`. Each reported promotion step therefore needs its own evidence, one
bad campaign demotes a version once, never again on the same evidence, and a demoted version can recover only through
fresh evidence.

Provenance checks on the levels file:
- **Write order.** The evaluator appends its stamped change entries, each carrying `authority_after_sha256`, durably
  first, and only then replaces the levels file.
- **One lock.** The evaluator holds `<work root>/MODEL-AUTHORITY.lock` exclusively for a whole evaluation; the pin reads
  the log and the levels file under it, shared. Concurrent evaluations serialize, and a pin never sees the state between
  an append and its replace. Either side waits at most 30 s, then refuses (the campaign runs SHADOW).
- **Pinning.** `brain.py authority-pin` pins the runtime file only when every line of the change log is a stamped entry
  naming a hex `authority_after_sha256`, the last line is complete, and the file's sha256 equals the last entry's
  `authority_after_sha256`. With no evaluator file at all, it pins the committed default. An existing pin is reused only
  as a regular read-only file with the sha256 the campaign record names.
- **SHADOW, never the default.** If evaluator state exists and the campaign cannot pin it, the campaign runs every
  stream SHADOW. It never falls back to the more permissive default, which a campaign uses only when no evaluator state
  exists at all.
- **Governance.** Governance checks a `MODEL_AUTHORITY` action basis against the campaign record that pipeline `run-seq`
  hands it by argument and that campaign's own read-only pin, then refuses it: model authority is capped at ADVISE in
  v1. Nothing in the caller's environment names a campaign record.
- **Write location.** The evaluator refuses to write where the Brain's input guard cannot read.

These checks catch torn, edited and hand-written files. They do not prove where a pin came from: the change-log stamp
is an unkeyed content hash, so a process running as the same user with write access to the work root could write a
matching levels file and log entry. Stronger pin provenance checks are planned for a later version. In v1 this cannot let a model
act, because every stream is capped at ADVISE whatever the pinned file says.

## Episode science

`factory/tools/episode_science.py` keeps two questions apart. It recomputes nothing: each criterion reads a
field an earlier tool sealed, is PASS only on positive recorded evidence, and is MISSING when evidence is absent or
conflicting, which can never become PASS.

| Question | Answers | Meaning |
|---|---|---|
| Execution validity ("Q1") | `VALID`, `INVALID`, `INDETERMINATE` | did the experiment work: composed from the sealed lifecycle verdict, cleanup, evidence and telemetry quality |
| Scientific admissibility ("Q2") | `ADMIT`, `REFUSE`, with reasons | may the episode be used as a scientific sample |

`ADMIT` requires a valid episode, a prospective registration, blind evaluation and an adopted qualification
protocol. The protocol (`factory/science_policy.py`) is proposed, not adopted, and no frozen qualification
contract exists (`factory/tools/qualify_readiness.py`), so every episode today is `REFUSE`. Refusal reasons include an
unregistered randomization, non-blind evaluation, a missing healthy control and timing side channels. Training
eligibility is recorded separately (`factory/tools/dataset_provider.py`); no episode is eligible, and no model is trained on
any.

Q1 and Q2 run for every `odys run` campaign, once every scenario has been launched and after the last episode's
post-seal (`apps/odys-cli/episode_science_step.py`). They cover every episode that reached the runner, valid or invalid,
in whichever cluster store it ran. The step reads the stores through a temporary read-only view, runs in its own process
group with a time limit, stops when a hold file or STOP latch appears, and never changes the campaign's result: when a
part fails, the affected episodes are recorded as `MISSING`, never `VALID` or `ADMIT`. It writes
`<post-seal root>/<campaign id>/episode-science/`: `EPISODE-SCIENCE-STEP.json` (each episode's Q1 and Q2),
`science/EPISODE-SCIENCE-RECORDS.jsonl` (the full records) and private, redacted tool logs. Mission Control shows it in
the evaluator view for the episodes whose post-seal records it verified. The step runs while the run still holds the
clusters' writer locks, so other locked commands wait for it (up to about 20 minutes). The campaign record keeps the step's
status, path and Q1/Q2 counts under `episode_science`. `odys run --resume <id>` runs the step again when it was
interrupted, stopped or timed out, or when that resume launched an episode or ran an episode's post-seal again. A step
that ended `MISSING` (for example, a tool timed out) is final and is not retried by a resume that changes nothing.

## Verified in this repository

Measured on 2026-11-27 on the first public export (commit 6669b64), in a fresh clone with an empty home directory,
offline after setup, with refusing stand-ins for `kubectl`, `docker` and `kind`. The counts have not been measured
again on the current tree, whose test set differs; [DEVELOPMENT.md](DEVELOPMENT.md#the-test-runner) shows how to
run the checks. A later `./odys check --profile export` run on the lab host on 2026-12-10, in a shell with the
operator's settings sourced and while tracked files were being edited, was not green: 15 items, 9 PASS, 6 FAIL
([LIVE-VALIDATION.md](LIVE-VALIDATION.md), "Recorded runs before release, 2026-12-10, first set").

| Check | Result |
|---|---|
| Factory contracts: release proof, safety policy, admission, lifecycle, campaign | 286 tests pass |
| Governance and the remediation connector | 156 tests pass |
| Brain decisions and their independent evaluation, post-seal leakage | 335 tests pass (4 declared unavailable) |
| Episode science, requalification and replay on small fixtures | 194 tests pass (1 declared unavailable) |
| Mission Control: API contracts, record verification, origin separation, leak scans | 384 tests pass (2 declared unavailable, 29 declared skips that need root or private inputs) |
| Arena module: world generation, Brain-safe projection and leakage, episode harness, guard bridge | 5,736 tests |
| Mission Control demonstration | 45 synthetic records verified by the servers, 0 refused |

These results show that the implementation behaves as its tests specify: blinding, sealing, governance, evaluation
rules and record verification on synthetic fixtures and recorded test data. They are not measurements of detection
quality, and passing tests are not evidence of reliability in production. Model scores in this repository are
development-validation numbers only.

## Private records

The lab evidence behind the following statements is private: sealed episodes, their post-seal outputs, and the model
artifacts. None of it can be re-derived from this repository. They are listed as the history before the live runs of
2026-12-07 to 2026-12-11, not as results. Those later runs are recorded in [LIVE-VALIDATION.md](LIVE-VALIDATION.md): 46
episode rows, with at least one VALID episode for each of the 14 scenarios.

| Record | What it shows | What it does not show |
|---|---|---|
| A live campaign on an earlier Factory release planned 14 scenarios, launched 9 and stopped itself on a guard breach | 8 episodes were valid experiments, 1 was invalid; every launch ran under the guard and verified cleanup, and under the approval chain of that time, which has since been removed | anything about the 5 scenarios that never launched, or about the current release |
| Episode science on those 9 episodes and one earlier pilot | 9 valid, 1 invalid; all 10 refused as scientific samples | a detection rate: 9 valid episodes, retrospective and not blind |
| Replays of the 9 valid episodes (8 from the campaign, 1 from the pilot) with a later version of the code | the same decisions, scores and evaluations reproduced from the sealed stage | identical seals: every record embeds the commit and time that produced it |
| One pilot launch on an earlier release with live observation | that the live lane and the observer produced records | any result: those records are unevaluated and labelled `LIVE_NOT_VERIFIED` |

In every one of these episodes all Brain decisions were OBSERVE, the executor was never constructed, and every
recovery was the experiment removing its own fault.

## What cannot be claimed

- No detection rate, accuracy, precision or MTTD. A single measured detection delay is not a mean time to detect.
- No blind result and no qualified dataset.
- No remediation rate. ODYS executed actions in live episodes and some recoveries were credited
  ([LIVE-VALIDATION.md](LIVE-VALIDATION.md)), but each is a single live run on one host. A SHADOW recommendation is not
  an executed recovery.
- No model accuracy. Model numbers are development-validation only, and a SHADOW score is not evidence that the model
  is right.
- No statement about production outages. Every fault was simulated in a disposable world.
- No statement that a 200-service world was operated. Generating a 200-service specification is not running one; the
  largest world operated live had 84 services ([SCALE.md](SCALE.md)).

## Reproducing

| You have | You can re-establish | Command |
|---|---|---|
| this repository | the behaviour described above, on synthetic fixtures | `./odys check --profile export` |
| this repository, Go and Node | the Mission Control demonstration | `./odys demo` |
| sealed lab evidence and its post-seal outputs (private) | the recorded results, as new records | `./odys replay`, `./odys evaluate science`, `./odys report --ledger` |
| a Linux host with Docker and kind | new episodes; they produce new evidence and reproduce nothing | `./odys up`, then `./odys run` ([QUICKSTART.md](QUICKSTART.md#odys-run)) |
