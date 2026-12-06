"""Generates incident-reports-test-fixture/: the odys.incident-report.v1 records of the SYNTHETIC revision-2 episode
(records/rev2-synthetic, governance/rev2-synthetic), written by apps/odys-reports/incident_report.py with a FAKE provider
(no network, no real key): decision 0 is shown as the fake narrator's grounded text, decision 1's text is rejected by the
grounding check (the template is shown and the rejection recorded), decision 2's provider call fails (the template).

    python3 -I -B apps/odys-mission-control/internal/odysrec/testdata/gen_incident_reports.py [OUT]

OUT defaults to incident-reports-test-fixture/ beside this script (the reports/<episode>/ tree of a post-seal output).
"""
import json
import os
import shutil
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..'))
sys.path[:0] = [os.path.join(REPO, 'apps', 'odys-reports'), os.path.join(REPO, 'apps', 'odys-reports', 'tests')]
import fixture  # noqa: E402
import incident_report as ir  # noqa: E402

FAKE_KEY = 'sk-fake-fixture-not-a-key'

NARRATIVE_D0 = """## Summary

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
"""

UNGROUNDED_D1 = """## Summary

svc-001 failed after a bad deploy with confidence 0.93 [ev:ev-1]. The team should roll it back [ev:ev-9].
"""


class FakeNarrator:
    """An Anthropic-shaped answer per decision: d0 the grounded narrative, d1 an ungrounded one, d2 an HTTP 529."""

    def __call__(self, url, headers, body, timeout):
        req = json.loads(body)
        rec = json.loads(req['messages'][0]['content'].split('\n', 1)[1])
        i = rec['decision']['index']
        if i == 2:
            return 529, json.dumps({'type': 'error', 'error': {'type': 'overloaded_error'}}).encode()
        text = NARRATIVE_D0 if i == 0 else UNGROUNDED_D1
        return 200, json.dumps({'model': req['model'], 'stop_reason': 'end_turn', 'usage': {'input_tokens': 6120, 'output_tokens': 980},
                                'content': [{'type': 'text', 'text': text}]}).encode()


def generate(out):
    work = tempfile.mkdtemp(prefix='odys-ir-fixture-')
    try:
        home = os.path.join(work, 'home')
        os.makedirs(home)
        ps = fixture.build(os.path.join(work, 'post-seal', 'campaign-fixture'), evaluator=False)
        env = {'HOME': home, 'XDG_CACHE_HOME': os.path.join(home, '.cache'), 'ANTHROPIC_API_KEY': FAKE_KEY}
        step = ir.generate(ps, fixture.EP, env=env, home=home, transport=FakeNarrator())
        shutil.rmtree(out, ignore_errors=True)
        shutil.copytree(os.path.join(ps, 'reports'), out)
        for d, _, files in os.walk(out):
            os.chmod(d, 0o755)
            for f in files:
                os.chmod(os.path.join(d, f), 0o644)
        return step
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == '__main__':
    target = sys.argv[1] if len(sys.argv) > 1 else os.path.join(HERE, 'incident-reports-test-fixture')
    s = generate(target)
    print(json.dumps({k: s[k] for k in ('status', 'shown', 'llm_statuses')}, sort_keys=True))
