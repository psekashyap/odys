"""Generates incident-reports-test-fixture/: the odys.incident-report.v1 records of the SYNTHETIC revision-2 episode
(records/synthetic-incident, governance/synthetic-incident), written by apps/odys-reports/incident_report.py with a FAKE provider
(no network, no real key) and a fixed clock, so it is deterministic: decision 0 is shown as the fake narrator's grounded
text, decision 1's text is rejected by the strict grounding check (four of its sentences fail: the template is shown and
each failing sentence is recorded), decision 2's provider call fails (the template). The
narrator writes only the narrative sections; an accepted narrative is shown followed by the template's Actions taken and
rejected, Recovery and Open questions (template.compose).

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
"""

UNGROUNDED_D1 = """## Summary

The decision 1 of episode ep-5e0000045e5e5e5e5e5e ended with the outcome RECOMMEND, with confidence 0.8 [ev:decision:record]. The svc-001 rollout most likely caused the errors, so a rollback of svc-001 is the safest path [ev:ev-1, ev:ev-2].

## Impact

The 5xx ratio of svc-001 rose from 0.0 to 0.22 [ev:ev-1]. About 22% of the requests to svc-001 failed [ev:ev-1].

## Timeline

At 10:10:44 PST the Deployment svc-001 scaled a new ReplicaSet [ev:ev-2]. The decision 1 was decided at 2026-01-01T00:05:56Z [ev:decision:record].

## Likely root cause

The decision 1 recorded confidence 0.8 [ev:decision:record].

## Evidence

The governance verdict was REFUSED, with disposition none [ev:governance:verdict]. The payments service was not involved [ev:ev-4].
"""

# The records' times: a fixed clock, so a regeneration writes the same fixture (REPORT-STEP.json's pid is set to 0 too).
FIXED_CLOCK = 1798761600.0     # 2027-01-01T00:00:00Z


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
        step = ir.generate(ps, fixture.EP, env=env, home=home, transport=FakeNarrator(), clock=lambda: FIXED_CLOCK)
        shutil.rmtree(out, ignore_errors=True)
        shutil.copytree(os.path.join(ps, 'reports'), out)
        step_file = os.path.join(out, fixture.EP, 'REPORT-STEP.json')
        with open(step_file) as f:
            step = dict(json.load(f), pid=0)
        with open(step_file, 'w') as f:
            f.write(json.dumps(step, indent=1, sort_keys=True) + '\n')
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
