## Summary

Incident inc-test-rev2-0001 of episode ep-5e0000045e5e5e5e5e5e: decision 1 (SCHEDULED_REASSESSMENT) at data cutoff 2026-01-01T00:05:51Z reached the outcome RECOMMEND with the action rollback deployment/svc-001. The leading hypothesis is that the new svc-001 rollout introduced the errors, with confidence 0.8 (MODERATE) [ev:ev-1, ev:ev-2, ev:ev-3]. The Brain summarised it as: SYNTHETIC TEST FIXTURE, errors began with the svc-001 rollout and stay local to it, recommend rollback, SHADOW, never executed.

## Impact

- The incident was opened at 2026-01-01T00:05:21Z [ev:ev-1].
- Suspected component: svc-001 (BAD_DEPLOY) [ev:ev-1, ev:ev-2, ev:ev-3].
- Signal: a rollout of svc-001 started within 180s before onset or after it (weight 6.0) [ev:ev-2].
- Signal: own regression, errors x22 relative to baseline, as a bad rollout would cause (weight 4.0) [ev:ev-1].
- The selected action has a blast radius of 1 service(s) and 1 pod(s).

## Timeline

- 2026-01-01T00:00:00.987654321Z the evidence window starts.
- 2026-01-01T00:04:50Z rollout of svc-001, with the deploy risk MEDIUM [ev:ev-2].
- 2026-01-01T00:05:21Z onset of the symptoms.
- 2026-01-01T00:05:21Z the incident is opened [ev:ev-1].
- 2026-01-01T00:05:51Z data cutoff of decision 1.
- 2026-01-01T00:05:56Z decision 1, with the outcome RECOMMEND.
- 2026-01-01T00:06:21Z data cutoff of the later decision 2, trigger SCHEDULED_REASSESSMENT, with the outcome RECOMMEND [ev:recovery:outcome].

## Likely root cause

The leading hypothesis is that the new svc-001 rollout introduced the errors, mechanism BAD_DEPLOY at svc-001, with posterior 0.8 [ev:ev-1, ev:ev-2, ev:ev-3]. The decision's confidence is 0.8, evidence grade MODERATE, basis EVIDENCE_ONLY [ev:ev-1, ev:ev-2, ev:ev-3].
- Hypothesis h-errors, svc-001 returns server errors on its own endpoints, is SUPPORTED with posterior 0.15 [ev:ev-1, ev:ev-2].
- Hypothesis h-db, datastore d0 slowness causes the errors, is REFUTED with posterior 0.05 [ev:ev-4].

## Evidence

- METRIC: svc-001 5xx ratio rose from 0.0 to 0.22 after 10:10:44Z [ev:ev-1].
- K8S_STATUS: Deployment svc-001 scaled a new ReplicaSet at 10:10:44Z [ev:ev-2].
- TRACE: errors originate in svc-001 server spans, not in its downstream calls [ev:ev-3].
- METRIC: datastore d0 latency unchanged across the incident [ev:ev-4].
- GOVERNANCE_VERDICT: governance verdict REFUSED, disposition none [ev:governance:verdict].
- RECOVERY_OUTCOME: connector not submitted, sequence final reason REASSESSMENT_BUDGET_EXHAUSTED, as ODYS observed after this decision [ev:recovery:outcome].
- Claim: errors began when the new ReplicaSet started [ev:ev-1, ev:ev-2].
- Claim: the datastore is not involved [ev:ev-4].

## Actions taken and rejected

- Candidate action rollback on deployment/svc-001, status SELECTED.
- Candidate action restart on deployment/svc-001, status REJECTED (a restart keeps the faulty revision).
- Gate MODEL_HEALTH: NOT_APPLICABLE; no M1/M3/M4 score record was admitted at the cutoff.
- Gate TELEMETRY_HEALTH: PASS; the newest metric sample of svc-001 is 15 s before the cutoff [ev:ev-1].
- Gate ROLLOUT: PASS; deploy risk MEDIUM, a rollout shortly before the onset, its image is not identified, rollout of svc-001 to revision 7 to an unidentified image at 2026-11-14T10:10:44.000Z, 16 s before the onset [ev:ev-2].
- The Brain's policy check: ALLOWED; SYNTHETIC test pre-check.
- Governance verdict: REFUSED (no disposition, mode SHADOW) on rollback deployment/svc-001 [ev:governance:verdict].
- Refused by APPROVAL_REQUIRED: rollback is approval-required, connector APPROVAL_FLOOR, 'rollback', 'load_shed', no human approval was supplied [ev:governance:verdict].
- Execution: NEVER, C0 is not implemented, OBSERVE/SHADOW only [ev:governance:verdict].

## Recovery

- Expected effect: rollback deployment/svc-001 addresses BAD_DEPLOY at svc-001, expected, HTTP 5xx ratio svc-001 back inside the baseline band.
- Evaluation window 2026-01-01T00:05:51Z to 2026-01-01T00:11:51Z: the expected effect holds when no monitored signal is outside its baseline band at two consecutive reassessment cutoffs, every 30 s, within 360 s of the cutoff.
- No connector answer was recorded: nothing was executed for this decision [ev:recovery:outcome].
- The Brain reassessed at later cutoffs: decision 2 RECOMMEND [ev:recovery:outcome].
- The sequence ended with REASSESSMENT_BUDGET_EXHAUSTED [ev:recovery:outcome].
- A measured recovery is not proof that an action caused it; ODYS credits no action with it.

## Open questions

- Gate MODEL_HEALTH is NOT_APPLICABLE: no M1/M3/M4 score record was admitted at the cutoff.
- Model health is NO_MODEL_EVIDENCE: no M1/M3/M4 score record was admitted at the cutoff.
- 10 model score record(s) were not admitted at this cutoff.
