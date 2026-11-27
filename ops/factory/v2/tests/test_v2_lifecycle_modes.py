"""Focused offline tests for the P2C mode-aware lifecycle gate (lifecycle.Run(execution_mode=...)).
FakeBackend and fixtures come from test_v2_core; admission records are produced by the real admission.admit. No cluster.

  python3 -I -B ops/factory/v2/tests/test_v2_lifecycle_modes.py
"""
import copy
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import admission, common, lifecycle, remediation, safety_policy  # noqa: E402
import test_v2_core as core  # noqa: E402
import test_v2_admission_modes as am  # noqa: E402

CONTRACT = {'id': 'V2-SC-1', 'families': ['F06'], 'compound': {}}
ALL_VERIFIED = [{'id': k, 'status': 'VERIFIED'} for k in admission.EXECUTION_SAFETY_PREREQUISITES]


def restamp(rec):
    return common.stamp({k: v for k, v in rec.items() if k != 'content_sha256'})


class LifecycleModeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name
        self.e, self.p = core.env(), core.small_profile()
        self.spec = core.mk_spec(self.e, self.p)
        self.n = 0

    def tearDown(self):
        self.tmp.cleanup()

    def admit(self, mode, spec=None, env=None, contract=CONTRACT, authorization='auto', **kw):
        s = spec or self.spec
        return admission.admit(env or self.e, self.p, s, am.auth(s) if authorization == 'auto' else authorization, contract,
                               mode=mode, approved_root=self.d, store=self.d, **kw)

    def run_(self, execution_mode, adm, env=None, backend=None, stop=False, spec=None):
        self.n += 1
        b = backend or core.FakeBackend()
        rd = os.path.join(self.d, 'run%d' % self.n)
        r = lifecycle.Run(spec or self.spec, rd, b, lambda sealed: {'verdict': 'ACCEPT'}, remediation.Policy(),
                          execution_mode=execution_mode)
        if stop:
            open(os.path.join(rd, 'STOP'), 'w').close()
        rec = r.execute(env or self.e, adm)
        events = [json.loads(line) for line in open(os.path.join(rd, 'EVENTS.jsonl'))]
        self.assertTrue(lifecycle.verify_log(os.path.join(rd, 'EVENTS.jsonl'))['ok'])
        return r, rec, b, events

    def assert_refused(self, execution_mode, adm, *reason_parts, env=None):
        r, rec, b, ev = self.run_(execution_mode, adm, env=env)
        self.assertEqual(rec['outcome'], 'REFUSED')
        self.assertEqual(b.calls, [], 'a refused run never calls the backend (no baseline, inject or cleanup)')
        gate = rec['admission_gate']
        self.assertEqual(gate['status'], 'REFUSED')
        self.assertEqual(gate['checked_by'], 'lifecycle.Run._admission_gate')
        for part in reason_parts:
            self.assertTrue(any(part in x for x in gate['reasons']), (part, gate['reasons']))
        self.assertEqual([e for e in ev if e['kind'] == 'ADMISSION_GATE'][0]['status'], 'REFUSED')
        return rec

    # 1 legacy
    def test_legacy_unchanged(self):
        r, rec, b, ev = self.run_(None, core.ADMIT)
        self.assertEqual(rec['outcome'], 'COMPLETE')
        self.assertEqual(b.calls[0], 'baseline')
        self.assertEqual(b.calls[-1], 'cleanup')
        self.assertNotIn('execution_mode', rec)
        self.assertNotIn('admission_gate', rec)
        self.assertNotIn('execution_mode', ev[0])
        self.assertFalse(any(e['kind'] == 'ADMISSION_GATE' for e in ev))
        self.assertEqual(rec['phases']['ADMISSION'], {'status': 'ADMISSIBLE', 'admission_sha256': 'a' * 64})
        r, rec, b, ev = self.run_(None, {'verdict': 'RESOURCE_BLOCKED'})
        self.assertEqual((rec['outcome'], b.calls), ('REFUSED', []))
        self.assertIsNone(r.execution_mode)

    # 2 QUALIFY needs a matching mode decision
    def test_qualify_runs_with_matching_record(self):
        adm = self.admit('QUALIFY')
        self.assertEqual(adm['mode_decision']['execution_admission'], 'ADMISSIBLE')
        r, rec, b, ev = self.run_('QUALIFY', adm)
        self.assertEqual(rec['outcome'], 'COMPLETE')
        self.assertEqual(b.calls[0], 'baseline')
        self.assertEqual(b.calls[-1], 'cleanup')
        g = rec['admission_gate']
        self.assertEqual((g['status'], g['execution_mode'], g['admission_sha256'], g['reasons']),
                         ('ADMISSIBLE', 'QUALIFY', adm['content_sha256'], []))
        self.assertEqual(rec['execution_mode'], 'QUALIFY')
        self.assertEqual(ev[0]['execution_mode'], 'QUALIFY')
        gate_ev = [e for e in ev if e['kind'] == 'ADMISSION_GATE'][0]
        self.assertEqual((gate_ev['admission_sha256'], gate_ev['status']), (adm['content_sha256'], 'ADMISSIBLE'))

    def test_qualify_refuses_legacy_or_other_mode_record(self):
        self.assert_refused('QUALIFY', self.admit(None), 'no mode_decision')
        self.assert_refused('QUALIFY', self.admit('FACTORY'), "is for 'FACTORY'")

    # 3 QUALIFY keeps research blockers
    def test_qualify_preserves_research_blockers(self):
        adm = self.admit('QUALIFY', contract=None)
        self.assertEqual(adm['verdict'], 'SCIENTIFICALLY_UNSUPPORTED')
        self.assert_refused('QUALIFY', adm, 'QUALIFY waives nothing')
        forged = copy.deepcopy(adm)
        forged['mode_decision']['execution_admission'] = 'ADMISSIBLE'
        self.assert_refused('QUALIFY', restamp(forged), 'disagrees with the re-projection', 'QUALIFY waives nothing')
        forged = copy.deepcopy(adm)
        forged['verdict'] = forged['mode_decision']['legacy_verdict'] = 'ADMISSIBLE'
        forged['mode_decision']['execution_admission'] = 'ADMISSIBLE'
        self.assert_refused('QUALIFY', restamp(forged), 'is not the verdict its causes imply')

    # 4 FACTORY without execution safety
    def test_factory_without_safety_refuses(self):
        adm = self.admit('FACTORY', contract=None)
        self.assertEqual(adm['mode_decision']['execution_safety']['verdict'], 'NOT_VERIFIED')
        rec = self.assert_refused('FACTORY', adm, "execution_safety.verdict is 'NOT_VERIFIED'",
                                  'no trusted runtime guard/release verifier')
        self.assertEqual(rec['admission_gate']['trusted_execution_safety'], 'NOT_VERIFIED')

    # 5 FACTORY with a verified policy but NOT_VERIFIED runtime guard
    def test_factory_runtime_guard_not_verified_refuses(self):
        store = os.path.join(self.d, 'v2store')
        with mock.patch.object(safety_policy, 'V2_ROOT', store):
            pol = am.adopted_policy(self.e, store)
            adm = self.admit('FACTORY', safety_policy_record=pol, safety_store=store)
        st = {p['id']: p['status'] for p in adm['mode_decision']['execution_safety']['prerequisites']}
        self.assertEqual(st['safety_policy'], 'VERIFIED')
        self.assertEqual(st['runtime_guard_binding'], 'NOT_VERIFIED')
        self.assert_refused('FACTORY', adm, "execution_safety.runtime_guard_binding is 'NOT_VERIFIED'")

    # 6 fabricated VERIFIED record
    def test_fabricated_verified_record_refuses(self):
        adm = copy.deepcopy(self.admit('FACTORY'))
        md = adm['mode_decision']
        md.update(execution_admission='ADMISSIBLE', blocking_causes=[], blockers_by_category={},
                  execution_safety={'schema': common.schema('execution-safety'), 'verdict': 'VERIFIED',
                                    'prerequisites': copy.deepcopy(ALL_VERIFIED)},
                  consumed_by_lifecycle=True)
        forged = restamp(adm)
        self.assertTrue(common.verify_stamp(forged))
        rec = self.assert_refused('FACTORY', forged, 'lifecycle re-projection without untrusted safety claims',
                                  'admission-record safety claims are not trusted')
        g = rec['admission_gate']
        self.assertEqual((g['claimed_execution_admission'], g['claimed_execution_safety'], g['trusted_execution_safety']),
                         ('ADMISSIBLE', 'VERIFIED', 'NOT_VERIFIED'))
        # every claimed check passes except the trust boundary itself
        self.assertEqual(len(g['reasons']), 2, g['reasons'])

    def test_fabricated_from_scratch_refuses(self):
        rec = {'schema': common.schema('admission'), 'verdict': 'ADMISSIBLE', 'causes': [],
               'spec_sha256': core.specmod.spec_sha256(self.spec), 'environment_sha256': self.e['content_sha256'],
               'mode_decision': {'schema': common.schema('mode-admission'), 'mode': 'FACTORY',
                                 'execution_admission': 'ADMISSIBLE', 'legacy_verdict': 'ADMISSIBLE',
                                 'execution_safety': {'verdict': 'VERIFIED', 'prerequisites': copy.deepcopy(ALL_VERIFIED)}}}
        self.assert_refused('FACTORY', common.stamp(rec), 'admission-record safety claims are not trusted')

    # 7 binding to spec and environment
    def test_wrong_spec_or_environment_refuses(self):
        other = core.mk_spec(self.e, self.p, seed=8)
        self.assert_refused('QUALIFY', self.admit('QUALIFY', spec=other), 'admission binds spec')
        adm = self.admit('QUALIFY')
        e2 = core.env(n_nodes=3)
        self.assert_refused('QUALIFY', adm, 'admission binds environment', 'the signed spec binds another', env=e2)
        unstamped = {k: v for k, v in self.e.items() if k != 'content_sha256'}
        self.assert_refused('QUALIFY', adm, 'unstamped or its stamp is invalid', env=unstamped)
        tampered = dict(self.e, context='other')
        self.assert_refused('QUALIFY', adm, 'unstamped or its stamp is invalid', env=tampered)

    # 8 integrity of the record
    def test_invalid_stamp_refuses(self):
        adm = self.admit('QUALIFY')
        edited = copy.deepcopy(adm)
        edited['causes'] = []
        edited['decided_at'] = '2000-01-01T00:00:00Z'
        self.assert_refused('QUALIFY', edited, 'stamp missing or invalid')
        nostamp = {k: v for k, v in adm.items() if k != 'content_sha256'}
        self.assert_refused('QUALIFY', nostamp, 'stamp missing or invalid')
        for junk in (None, [], 'ADMISSIBLE', {'verdict': 'ADMISSIBLE'}):
            for m in lifecycle.EXECUTION_MODES:
                self.assert_refused(m, junk)

    # 9 operation mode
    def test_wrong_or_invalid_mode(self):
        self.assert_refused('FACTORY', self.admit('QUALIFY'), "is for 'QUALIFY'")
        for bad in ('factory', 'AUTO', '', 'SHADOW', True):
            with self.assertRaises(ValueError):
                lifecycle.Run(self.spec, os.path.join(self.d, 'bad'), core.FakeBackend(), lambda s: {}, remediation.Policy(),
                              execution_mode=bad)
        r, rec, b, ev = self.run_('QUALIFY', self.admit('QUALIFY'))
        with self.assertRaises(lifecycle.ModeLocked):
            r.execution_mode = 'FACTORY'
        self.assertEqual(r.execution_mode, 'QUALIFY')
        with self.assertRaises(lifecycle.ModeLocked):
            r.factory_auto_remediation = False

    # 10 STOP and cleanup unchanged
    def test_stop_and_cleanup_unchanged(self):
        for m in lifecycle.EXECUTION_MODES:
            r, rec, b, ev = self.run_(m, self.admit(m), stop=True)
            self.assertEqual((rec['outcome'], b.calls), ('STOPPED', ['cleanup']), m)
        r, rec, b, ev = self.run_('QUALIFY', self.admit('QUALIFY'), backend=core.FakeBackend(fail_at='observe'))
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(b.calls[-1], 'cleanup')
        self.assertNotIn('remediate', b.calls)

    def test_factory_never_reaches_backend_in_any_variant(self):
        variants = [self.admit('FACTORY'), self.admit('FACTORY', contract=None), self.admit('FACTORY', authorization=None)]
        for adm in variants:
            r, rec, b, ev = self.run_('FACTORY', adm)
            self.assertEqual(rec['outcome'], 'REFUSED')
            self.assertEqual(b.calls, [])
            self.assertFalse(any(e['kind'] == 'PHASE_ENTER' and e['phase'] in ('BASELINE', 'FAULT_INJECTION') for e in ev))


if __name__ == '__main__':
    unittest.main(verbosity=2)
