## Summary

At 2026-01-01T00:05:21Z ODYS opened incident inc-test-rev2-0001 in episode ep-5e0000045e5e5e5e5e5e. Its first decision, decision 0 after a DETECTION trigger, ended INSUFFICIENT_EVIDENCE: the Brain suspects that svc-001 is returning server errors from its own endpoints, but its confidence is only 0.45 (WEAK) [ev:ev-1]. No action was selected.

## Impact

- svc-001 is the suspected component, with an ERROR_RATE symptom [ev:ev-1].
- Its 5xx ratio rose from 0.0 to 0.22 after 10:10:44Z [ev:ev-1].
- The strongest signal is a rollout of svc-001 within 180s of the onset, with weight 6.0 [ev:ev-2].
- The errors are x22 relative to baseline, as a bad rollout would cause, with weight 4.0 [ev:ev-1].

## Timeline

- 2026-01-01T00:04:50Z svc-001 rolls out, with the deploy risk MEDIUM [ev:ev-2].
- 2026-01-01T00:05:21Z the symptoms begin and the incident is opened [ev:ev-1].
- 2026-01-01T00:05:26Z decision 0 records INSUFFICIENT_EVIDENCE.
- 2026-01-01T00:05:51Z the reassessment at decision 1 reaches RECOMMEND [ev:recovery:outcome].
- 2026-01-01T00:06:21Z the reassessment at decision 2 reaches RECOMMEND [ev:recovery:outcome].

## Likely root cause

The leading hypothesis is ERROR_RATE at svc-001, the service failing on its own endpoints, with posterior 0.45 [ev:ev-1]. The confidence stays at 0.45 because it rests on the evidence alone, with no model scores to corroborate it [ev:ev-1]. The competing explanation, that the new svc-001 rollout introduced the errors, is unresolved at posterior 0.35 [ev:ev-1].

## Evidence

- The 5xx ratio of svc-001 rose from 0.0 to 0.22 after 10:10:44Z [ev:ev-1].
- Deployment svc-001 scaled a new ReplicaSet at 10:10:44Z [ev:ev-2].
- The errors start in the own server spans of svc-001, not in its downstream calls [ev:ev-3].
- Datastore d0 latency did not change across the incident, so the datastore is not involved [ev:ev-4].
- Governance allowed the decision with no disposition [ev:governance:verdict].

## Actions taken and rejected

- Two actions were candidates and none was selected: a rollback of deployment/svc-001 and a restart of deployment/svc-001.
- The TELEMETRY_HEALTH gate passed: the newest svc-001 sample was 15 s before the cutoff [ev:ev-1].
- MODEL_HEALTH and ROLLOUT did not apply.
- Governance returned ALLOWED in mode SHADOW, and nothing was executed: C0 is not implemented [ev:governance:verdict].

## Recovery

- Nothing was executed for this decision, so there is no connector answer [ev:recovery:outcome].
- The Brain reassessed twice, at decisions 1 and 2, both RECOMMEND, and the sequence ended with REASSESSMENT_BUDGET_EXHAUSTED [ev:recovery:outcome].
- A measured recovery is not proof that an action caused it; ODYS credits no action with it.

## Open questions

- Did the svc-001 rollout introduce the errors? Hypothesis h-deploy is unresolved.
- Is datastore d0 involved at all? Hypothesis h-db is unresolved.
- No model score was admitted at the cutoff, and 18 records were not admitted, so model health was not assessed.
