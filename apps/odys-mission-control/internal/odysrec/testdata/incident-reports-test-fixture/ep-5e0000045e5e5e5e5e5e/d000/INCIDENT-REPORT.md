## Summary

At 2026-01-01T00:05:21Z ODYS opened incident inc-test-rev2-0001 in episode ep-5e0000045e5e5e5e5e5e [ev:ev-1]. Its first decision, decision 0 after a DETECTION trigger, ended INSUFFICIENT_EVIDENCE [ev:decision:record]. The leading hypothesis is that svc-001 returns server errors on its own endpoints, with confidence 0.45, evidence grade WEAK [ev:ev-1]. No action was selected [ev:decision:record].

## Impact

- The suspected component is svc-001, with an ERROR_RATE symptom [ev:ev-1].
- Its 5xx ratio rose from 0.0 to 0.22 after 10:10:44Z [ev:ev-1].
- The strongest signal is a rollout of svc-001 within 180s of the onset, with weight 6.0 [ev:ev-2].
- The errors are x22 relative to baseline, as a bad rollout would cause, with weight 4.0 [ev:ev-1].

## Timeline

- 2026-01-01T00:04:50Z svc-001 rolls out, with the deploy risk MEDIUM [ev:ev-2].
- 2026-01-01T00:05:21Z the symptoms begin and the incident is opened [ev:ev-1].
- 2026-01-01T00:05:26Z decision 0 records INSUFFICIENT_EVIDENCE [ev:decision:record].
- 2026-01-01T00:05:51Z the reassessment at decision 1 reaches RECOMMEND [ev:recovery:outcome].
- 2026-01-01T00:06:21Z the reassessment at decision 2 reaches RECOMMEND [ev:recovery:outcome].

## Likely root cause

The leading hypothesis is ERROR_RATE at svc-001, the service failing on its own endpoints, with posterior 0.45 [ev:ev-1]. The confidence stays at 0.45 because it rests on the evidence alone, with no model scores to corroborate it [ev:ev-1]. The competing explanation, that the new svc-001 rollout introduced the errors, is unresolved at posterior 0.35 [ev:ev-1].

## Evidence

- The 5xx ratio of svc-001 rose from 0.0 to 0.22 after 10:10:44Z [ev:ev-1].
- Deployment svc-001 scaled a new ReplicaSet at 10:10:44Z [ev:ev-2].
- The errors start in the own server spans of svc-001, not in its downstream calls [ev:ev-3].
- The latency of datastore d0 did not change across the incident, so the datastore is not involved [ev:ev-4].
- Governance allowed the decision with no disposition [ev:governance:verdict].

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
