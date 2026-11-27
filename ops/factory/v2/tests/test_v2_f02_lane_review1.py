"""The F02 lane fixes for independent review 1 (docs/factory-v2/reviews/F04-F02-ACTIVATION-INDEPENDENT-REVIEW-1.md findings 2,
3, 4, 6, 7, 9), written against the Path B lane API that exists on 76d7295, so each test fails there for the behaviour it pins.
Offline, stdlib unittest; temporary directories only; every adoption is an OFFLINE TEST FIXTURE.

  cd ops/factory && python3 -B v2/tests/test_v2_f02_lane_review1.py
"""
import json
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import admission, campaign as cm, common, factory_cli as fc  # noqa: E402
from v2.rules import f02_lane as L  # noqa: E402
import test_v2_f02_lane as tl  # noqa: E402

UID = tl.UID
ENV = {'cluster': {'uid': UID}}


class Review1(tl.Lab):
    def setUp(self):
        super().setUp()
        self.full()

    def launches(self):
        return sorted(n for n in os.listdir(L._dir(self.d)) if n.startswith('LAUNCH-'))

    def test_f2_public_cli_and_campaign_paths_see_the_adopted_lane(self):
        """Finding 2: the catalogue no longer blocks an adopted F02 lane, and factory_cli.admission_preview hands admission the
        same F02 inputs factory_episode.run does (on 76d7295 it passed none: INADMISSIBLE a.F02-LANE.store)."""
        self.assertEqual(cm.catalogue('odys-factory.test', None, self.d)['f02']['blocked'], [])
        self.assertTrue(cm.catalogue('odys-factory.test', None, None)['f02']['blocked'], 'no store: unchanged')
        p = self.plan()
        pp = tl.put(os.path.join(p['run_dir'], 'PLAN.json.preview'), json.dumps(p))
        seen = {}

        def admit(*a, **k):
            seen.update(k)
            return {'mode_decision': {'execution_admission': 'AUTHORIZATION_REQUIRED', 'blocking_causes': []}}
        lab = {'policy': {}, 'store': self.d, 'release': {}}
        r = fc.admission_preview(lab, ENV, self.spec(), pp, admit=admit)
        self.assertEqual(r['status'], 'VERIFIED')
        inp = (seen.get('family_inputs') or {}).get('F02')
        self.assertIsInstance(inp, dict)
        self.assertEqual(inp['store'], self.d)

    def test_f6_production_inputs_through_the_preview_and_real_admission(self):
        """Finding 6: the production inputs (admission_inputs over the plan) through the public preview into the REAL
        admission.check_held_family give no F02 cause for the adopted lane."""
        p = self.plan()
        pp = tl.put(os.path.join(p['run_dir'], 'PLAN.json.preview'), json.dumps(p))
        f02 = {}

        def admit(env, prof, spec, auth, contract, **k):
            f02['causes'] = admission.check_held_family(spec['steps'][0], {'F02': []}, None, k.get('family_inputs'),
                                                        k.get('approved_root'), mode=k.get('mode'))
            return {'mode_decision': {'execution_admission': 'AUTHORIZATION_REQUIRED', 'blocking_causes': []}}
        fc.admission_preview({'policy': {}, 'store': self.d, 'release': {}}, ENV, self.spec(), pp, admit=admit)
        self.assertEqual(f02['causes'], [])

    def test_f3_a_stale_check_cannot_exceed_the_bound(self):
        """Finding 3: two launches racing on the same stale ledger view: the second is refused (seq-only O_EXCL name + flock)."""
        p1, p2 = self.plan(), self.plan()
        L.begin(self.d, self.approved, self.spec(1), p1, ENV)
        stale = ([], {}, [])
        with mock.patch.object(L, 'ledger', lambda *a, **k: stale), \
                mock.patch.object(L, 'launch_problems', lambda *a, **k: ('LANE', [])):
            with self.assertRaises(L.LaneRunRefused):
                L.begin(self.d, self.approved, self.spec(2), p2, ENV)
        self.assertEqual(len(self.launches()), 1)

    def test_f4_close_binds_the_launch_run_dir(self):
        """Finding 4: close() with another run dir than the LAUNCH record's records nothing."""
        p, other = self.plan(), self.plan()
        L.begin(self.d, self.approved, self.spec(1), p, ENV)
        with self.assertRaises(L.LaneRunRefused):
            L.close(self.d, self.approved, p['expected_episode']['episode_id'], self.stage(other))
        self.assertFalse([n for n in os.listdir(L._dir(self.d)) if n.startswith('CLOSE-')])

    def test_f4_a_broken_guard_chain_is_incomplete_evidence(self):
        """Finding 4: a guard ledger whose hash chain is broken (a tick rewritten, then re-sealed) never yields an observation."""
        p = self.plan()
        L.begin(self.d, self.approved, self.spec(1), p, ENV)
        rd = self.stage(p)
        st = os.path.join(rd, 'state')
        lines = open(os.path.join(st, 'GUARD-LEDGER.jsonl')).read().splitlines(True)
        lines[3] = lines[3].replace('"internal_http_rps":10.0', '"internal_http_rps":11.0')
        os.chmod(os.path.join(st, 'GUARD-LEDGER.jsonl'), 0o644)
        tl.put(os.path.join(st, 'GUARD-LEDGER.jsonl'), ''.join(lines))
        names = [ln.split(None, 1)[1].strip() for ln in open(os.path.join(st, 'SHA256SUMS')) if ln.strip()]
        tl.put(os.path.join(st, 'SHA256SUMS'), ''.join('%s  %s\n' % (common.sha256_file(os.path.join(st, n)), n) for n in names))
        c = L.close(self.d, self.approved, p['expected_episode']['episode_id'], rd)
        self.assertEqual((c['outcome'], c['observation']), ('EVIDENCE_INCOMPLETE', None))
        self.assertIn('hash chain', c['reasons'][0])

    def test_f7_the_lane_is_factory_only(self):
        """Finding 7: QUALIFY (and legacy, mode None) admission never takes the lane path."""
        p = self.plan()
        inp = {'F02': L.admission_inputs(self.d, self.spec(), p, ENV)}
        step = {'step_id': 'a', 'family': 'F02'}
        self.assertEqual(admission.check_held_family(step, {'F02': []}, None, inp, self.approved, mode='FACTORY'), [])
        for mode in ('QUALIFY', None):
            cs = admission.check_held_family(step, {'F02': []}, None, inp, self.approved, mode=mode)
            self.assertTrue(cs and not [c for c in cs if 'F02-LANE' in c['check']], (mode, cs))

    def test_f9_malformed_ledger_files_refuse_never_raise(self):
        """Finding 9: a list, a record without seq / episode id, a non-JSON file: problems, never exceptions."""
        os.makedirs(L._dir(self.d), exist_ok=True)
        for name, body in (('LAUNCH-01.json', '[1, 2]'), ('CLOSE-02.json', '{"schema": 1}'), ('LAUNCH-03.json', 'not json')):
            tl.put(os.path.join(L._dir(self.d), name), body)
        phase, why = L.launch_problems(self.d, self.approved, UID)
        self.assertTrue(why)
        self.assertEqual(cm.episode_readiness('F02', self.spec(), self.d, ENV), 'SAFETY_BLOCKED')
        with self.assertRaises(L.LaneRunRefused):
            L.begin(self.d, self.approved, self.spec(), self.plan(), ENV)
        self.assertTrue(L.status(self.d, self.approved, UID)['ledger_problems'])


if __name__ == '__main__':
    unittest.main()
