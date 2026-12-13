# ODYS record contracts

The record formats that the model streams, the Brain, governance, the evaluators and Mission Control exchange. Each
contract is a JSON Schema in `schemas/` plus cross-field rules in `odys_contracts.py`; the schema alone is not enough
for a record to be valid. Mission Control carries a Go port of the same rules, parity-tested against records generated
here.

| Contract | Schema | Produced by | Read by |
|---|---|---|---|
| Model features | `odys.model.features.v1` | `apps/odys-models` (from a Brain-safe view only) | model scoring, Mission Control |
| Model score or abstention | `odys.model.score.v1` | `apps/odys-models` | Brain, evaluators, Mission Control |
| Decision | `odys.decision.v2` | `apps/odys-brain` | governance, evaluators, Mission Control |
| Investigation trace | `odys.investigation.trace.v1` | `apps/odys-brain` | evaluators, Mission Control |
| Decision sequence | `odys.decision.sequence.v1` | `apps/odys-brain` | evaluators, Mission Control |

Other formats stay where they are defined: the Brain-safe view `arena.brainview.v1` (`arena/internal/brainview`), the
connector API (`factory/connector/`), the Factory interface records (`factory/iface/`) and Mission
Control's API schemas (`apps/odys-mission-control/api/`).

## Rules the contracts enforce

- **Blinding.** A feature record cannot be label-aligned, truth-derived or phase-aligned, and a decision cannot record
  that it accessed the truth: these fields are constant `false` in the schemas.
- **SHADOW only.** Every score has `mode: SHADOW`. A decision's mode is `OBSERVE` or `SHADOW`; automatic recovery
  cannot be expressed.
- **Honest abstention.** A stream either scores with a hash-verified artifact or is `NOT_SCOREABLE` with a reason. A
  threshold appears only where one was fitted, and a verdict must follow from the score, threshold and direction.
- **Explicit missingness.** A feature is either present, with the JSON pointers of its sources, or missing, with a
  reason. The sample interval it reports must be the real one.
- **Evidence-linked decisions.** Every trigger, hypothesis and explanation claim cites evidence items that exist in
  the decision, and each item names its source by hash and JSON pointer. At most one action is selected; a
  recommendation needs a policy result of `ALLOWED`, and a refusal needs a reason.
- **Bounded, read-only investigation.** Every query is `read_only: true`, rounds and queries stay within budget, the
  decision binds the sealed trace by hash, and its posteriors equal the trace's last update.
- **Sequences.** Decisions are indexed from 0, their cutoffs strictly increase, each names the previous decision's
  hash, and reassessments stay within the fixed schedule and horizon.
- **Action vocabulary.** `restart`, `scale`, `rollback`, `load_shed`, `escalate`, `terminate_db_connections`: the
  connector's action list, so a decision reaches the connector policy unchanged.
- **Seals.** `content_sha256` is the SHA-256 of the canonical JSON of the record without its `seal` field. A seal
  shows that a record was not changed by accident and binds records to each other; it is not a signature.

## Score admission

`score_admission` and `select_scores` are the one gate that the Brain, the evaluators and Mission Control apply before
a score may be cited in a decision. A refused score is listed in the decision's `inputs.rejected_scores` with one of
these reasons:

| Reason | Meaning |
|---|---|
| `SEAL_INVALID`, `SCHEMA_OR_RULES_INVALID` | not a valid sealed record |
| `UNBOUND` | the score does not name the view, episode, subject and window it depends on |
| `VIEW_MISMATCH`, `EPISODE_MISMATCH`, `SUBJECT_MISMATCH` | bound to another view, episode or subject |
| `WINDOW_OUTSIDE_VIEW` | its window lies outside the view |
| `FUTURE_DATA` | it ends, or was observed, after the decision's cutoff |
| `STALE` | older than the allowed age, when one is given |
| `DATA_STATE_INCOMPATIBLE` | another data state: a synthetic score never enters a replayed or live decision |
| `ARTIFACT_UNVERIFIED` | claims a score without a verified artifact |
| `EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE` | scored under an experimental evidence class, which is never decision evidence |

A score is evidence only for its own subject. The binding states what a score depends on, and the producer must make
it true: a score computed from the view truncated at the cutoff must equal the full-view score.

## Evidence classes

`odys.model.score.v1` has an optional `parity_evidence` field. It is present only when a stream scored under an
evidence class other than golden-vector parity with the training environment. The one such class,
`M5_SHADOW_COMPUTATIONAL_PARITY`, covers the two fitted-formula streams: synthetic computational agreement with an
independent reference, SHADOW only, with stated limitations. Consumers must show the class and its limitations and
must not present such a score as golden-verified.

## Versioning

New fields are added as optional in the schema, with their rule in `odys_contracts.py`, so every existing record
stays valid. A change that would invalidate existing records is a new contract version (`.v1` to `.v2`), and the old
version is kept.

## Use

```bash
python3 -I contracts/odys_contracts.py check <record.json> [<trace.json>]   # VALID, or the list of problems
python3 -I contracts/odys_contracts.py seal <record.json>
python3 -I -B contracts/test_contract_admission.py
```

`examples/` holds example records. Every value is synthetic except the stream identity, artifact hash, threshold and
abstention reason in `score.not-scoreable.json`, which are those of the first real stream. `examples/build_examples.py --check` rebuilds them and compares; it
needs the private model inventory.
