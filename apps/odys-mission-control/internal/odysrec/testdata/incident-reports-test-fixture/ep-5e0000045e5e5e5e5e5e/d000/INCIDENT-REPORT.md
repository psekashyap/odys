## Summary

The decision 0 of episode ep-5e0000045e5e5e5e5e5e ended with the outcome INSUFFICIENT_EVIDENCE, with confidence 0.45 [ev:decision:record]. The 5xx ratio of svc-001 rose from 0.0 to 0.22 [ev:ev-1].

## Impact

The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1]. The errors originate in svc-001 server spans, not in its downstream calls [ev:ev-3].

## Timeline

The data cutoff of the decision 0 was reached at 2026-01-01T00:05:21Z [ev:decision:record]. The decision 0 was decided at 2026-01-01T00:05:26Z [ev:decision:record]. The Deployment svc-001 scaled a new ReplicaSet [ev:ev-2].

## Likely root cause

The leading hypothesis is not yet supported, with confidence 0.45 [ev:decision:record]. The errors began when the new ReplicaSet started [ev:ev-1, ev:ev-2].

## Evidence

The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1]. The Deployment svc-001 scaled a new ReplicaSet [ev:ev-2].
The errors originate in svc-001 server spans, not in its downstream calls [ev:ev-3]. The datastore d0 latency was unchanged across the incident [ev:ev-4]. The governance verdict was ALLOWED, with disposition none [ev:governance:verdict].

## Actions taken and rejected

- Candidate action rollback on deployment/svc-001, status CANDIDATE.
- Candidate action restart on deployment/svc-001, status CANDIDATE.
- Gate MODEL_HEALTH: NOT_APPLICABLE; no M1/M3/M4 score record was admitted at the cutoff.
- Gate TELEMETRY_HEALTH: PASS; the newest metric sample of svc-001 is 15 s before the cutoff [ev:ev-1].
- Gate ROLLOUT: NOT_APPLICABLE; no rollback proposed, no rollout evidence needed.
- Action basis: NONE; no non-escalate action is selected.
- Model authority: M1 (M1-RULES-V2-SC-CORE-N2R) at ADVISE; models never trigger a HIGH action.
- Models counted in the confidence: 0.
- The Brain's policy check: NOT_EVALUATED; no action proposed.
- Governance verdict: ALLOWED (no disposition, mode SHADOW) [ev:governance:verdict].
- Execution: NEVER, C0 is not implemented, OBSERVE/SHADOW only [ev:governance:verdict].

## Recovery

- Expected effect: no action is recommended, no change to the world is expected from this decision.
- Evaluation window 2026-01-01T00:05:21Z to 2026-01-01T00:11:21Z: the expected effect holds when no monitored signal is outside its baseline band at two consecutive reassessment cutoffs, every 30 s, within 360 s of the cutoff.
- No connector answer was recorded: nothing was executed for this decision [ev:recovery:outcome].
- The Brain reassessed at later cutoffs: decision 1 RECOMMEND; decision 2 RECOMMEND [ev:recovery:outcome].
- The sequence ended with REASSESSMENT_BUDGET_EXHAUSTED [ev:recovery:outcome].
- A measured recovery is not proof that an action caused it; ODYS credits no action with it.

## Open questions

- Hypothesis h-deploy (the new svc-001 rollout introduced the errors) is unresolved.
- Hypothesis h-db (datastore d0 slowness causes the errors) is unresolved.
- Gate MODEL_HEALTH is NOT_APPLICABLE: no M1/M3/M4 score record was admitted at the cutoff.
- Gate ROLLOUT is NOT_APPLICABLE: no rollback proposed, no rollout evidence needed.
- Model health is NO_MODEL_EVIDENCE: no M1/M3/M4 score record was admitted at the cutoff.
- 18 model score record(s) were not admitted at this cutoff.
