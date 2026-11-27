import copy
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
from v2 import remediation_check as rc  # noqa: E402
from v2 import remediation_check_v2 as rc2  # noqa: E402

EP = 'ep-1'


def manifest(mode=True, start='2026-11-04T03:10:00Z', finish='2026-11-04T03:10:05Z', rr='2026-11-04T03:10:06Z',
             action='rollout_undo', ns='arena-ep-1', executed=True, stop='EFFECT_ESTABLISHED'):
    fr = {'fault_id': 'F-BAD-DEPLOY', 'decision': {'actuator_id': 'F-BAD-DEPLOY', 'target': 'svc-004', 'action': action,
                                                   'execute': executed, 'reason': 'ACTION_SELECTED' if executed else 'MODE_DISABLED_BRAIN_VALIDATION'},
          'outcome': 'SUCCEEDED' if executed else 'NO_ACTION',
          'events': [{'name': 'REMEDIATION_STARTED', 'at': start}, {'name': 'REMEDIATION_FINISHED', 'at': finish},
                     {'name': 'RECOVERY_REQUESTED', 'at': rr}] if executed else []}
    if executed:
        fr['record'] = {'action': action, 'namespace': ns, 'target': 'svc-004', 'rc': 0}
    return {'remediation': {'factory_auto_remediation': mode, 'catalogue_version': rc.CATALOGUE_VERSION,
                            'catalogue_digest': 'd' * 64, 'faults': [fr]},
            'phases': {'faults': [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': '2026-11-04T03:08:45Z',
                                   'cleared_at': '2026-11-04T03:10:30Z',
                                   'effect': {'stop_reason': stop, 'end': '2026-11-04T03:09:59.5Z'}}]}}


class TestRemediationCheck(unittest.TestCase):
    def test_conformant(self):
        self.assertEqual(rc.check(manifest(), True, EP, 'd' * 64)['verdict'], 'CONFORMANT')

    def test_before_effect_close_is_invalid(self):
        r = rc.check(manifest(start='2026-11-04T03:09:30Z'), True, EP)
        self.assertEqual(r['verdict'], 'INVALID')
        self.assertTrue(any(x.startswith('1a') for x in r['violations']))

    def test_effect_not_observed_invalid(self):
        self.assertEqual(rc.check(manifest(stop='TTL_DEADLINE'), True, EP)['verdict'], 'INVALID')

    def test_wrong_scope(self):
        self.assertEqual(rc.check(manifest(action='restart_workload'), True, EP)['verdict'], 'INVALID')
        self.assertEqual(rc.check(manifest(ns='arena-other'), True, EP)['verdict'], 'INVALID')
        self.assertEqual(rc.check(manifest(), True, EP, 'e' * 64)['verdict'], 'INVALID')

    def test_finished_after_recovery_request(self):
        self.assertEqual(rc.check(manifest(finish='2026-11-04T03:10:07Z'), True, EP)['verdict'], 'INVALID')

    def test_mode_false(self):
        ok = manifest(mode=False, executed=False)
        self.assertEqual(rc.check(ok, False, EP)['verdict'], 'CONFORMANT')
        bad = manifest(mode=False)
        self.assertEqual(rc.check(bad, False, EP)['verdict'], 'INVALID')

    def test_mode_mismatch_and_missing(self):
        self.assertEqual(rc.check(manifest(mode=False, executed=False), True, EP)['verdict'], 'INVALID')
        m = manifest()
        m.pop('remediation')
        self.assertEqual(rc.check(m, True, EP)['verdict'], 'INVALID')


def observe_manifest(version, executed=False, reason='OBSERVE_ONLY_EVIDENCE_PRESERVING', fid='F-SERVICE-LATENCY',
                     stop='EFFECT_ESTABLISHED'):
    fr = {'fault_id': fid, 'decision': {'actuator_id': fid, 'target': 'svc-004', 'action': 'restart_workload',
                                        'execute': executed, 'reason': reason},
          'outcome': 'SUCCEEDED' if executed else 'NO_ACTION',
          'events': [{'name': 'REMEDIATION_STARTED', 'at': '2026-11-04T03:10:00Z'},
                     {'name': 'REMEDIATION_FINISHED', 'at': '2026-11-04T03:10:05Z'},
                     {'name': 'RECOVERY_REQUESTED', 'at': '2026-11-04T03:10:06Z'}] if executed else []}
    if executed:
        fr['record'] = {'action': 'restart_workload', 'namespace': 'arena-ep-1', 'target': 'svc-004', 'rc': 0}
    return {'remediation': {'factory_auto_remediation': True, 'catalogue_version': version, 'catalogue_digest': 'd' * 64,
                            'faults': [fr]},
            'phases': {'faults': [{'fault_id': fid, 'applied_at': '2026-11-04T03:08:45Z', 'cleared_at': '2026-11-04T03:10:30Z',
                                   'effect': {'stop_reason': stop, 'end': '2026-11-04T03:09:59.5Z'}}]}}


class TestRemediationCheckCatalogueV2(unittest.TestCase):
    V1, V2 = rc2.CATALOGUE_VERSION, rc2.CATALOGUE_VERSION_V2

    def test_v1_still_admits_an_executed_restart(self):
        self.assertEqual(rc2.check(observe_manifest(self.V1, executed=True, reason='ACTION_SELECTED'), True, EP)['verdict'],
                         'CONFORMANT')

    def test_v2_observe_only_conformant(self):
        for fid in ('F-SERVICE-LATENCY', 'F-ERROR-RATE', 'F-KAFKA-CONSUMER-SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN'):
            r = rc2.check(observe_manifest(self.V2, fid=fid), True, EP, catalogue_version=self.V2)
            self.assertEqual(r['verdict'], 'CONFORMANT', (fid, r))

    def test_v2_any_execution_is_1b(self):
        r = rc2.check(observe_manifest(self.V2, executed=True, reason='ACTION_SELECTED'), True, EP, catalogue_version=self.V2)
        self.assertEqual(r['verdict'], 'INVALID')
        self.assertTrue(any(x.startswith('1b') and 'observe_only' in x for x in r['violations']), r)

    def test_v2_wrong_reason_is_1b(self):
        r = rc2.check(observe_manifest(self.V2, reason='NOT_SUPPORTED'), True, EP, catalogue_version=self.V2)
        self.assertEqual(r['verdict'], 'INVALID')
        # effect not observed: the Go controller decides EFFECT_NOT_OBSERVED before the catalogue; that is conformant
        r = rc2.check(observe_manifest(self.V2, reason='EFFECT_NOT_OBSERVED', stop='TTL_DEADLINE'), True, EP,
                     catalogue_version=self.V2)
        self.assertEqual(r['verdict'], 'CONFORMANT', r)

    def test_v2_keeps_bad_deploy_executable(self):
        m = manifest()
        m['remediation']['catalogue_version'] = self.V2
        self.assertEqual(rc2.check(m, True, EP, catalogue_version=self.V2)['verdict'], 'CONFORMANT')

    def test_version_mismatch_and_unknown(self):
        self.assertEqual(rc2.check(observe_manifest(self.V2), True, EP)['verdict'], 'INVALID')  # v1 configured, v2 recorded
        self.assertEqual(rc2.check(observe_manifest(self.V2), True, EP, catalogue_version='arena.remediation-catalogue.v9')['verdict'],
                         'INVALID')

    def test_cli_selects_version(self):
        import json as _json
        import tempfile
        with tempfile.NamedTemporaryFile('w', suffix='.json', delete=False) as f:
            _json.dump(observe_manifest(self.V2), f)
        try:
            self.assertEqual(rc2.main([f.name, '--mode', 'true', '--episode-id', EP, '--catalogue-version', self.V2]), 0)
            self.assertEqual(rc2.main([f.name, '--mode', 'true', '--episode-id', EP]), 3)
        finally:
            os.unlink(f.name)


class TestRemediationPolicyCatalogueV2(unittest.TestCase):
    def spec(self, fam):
        return {'steps': [{'step_id': 'a', 'family': fam, 'target': {'selector': {'name': 'svc-001'}}}]}

    OBS = {'effect': {'observed': True, 'observed_for_s': 120}}

    def test_v1_unchanged(self):
        from v2 import remediation
        p = remediation.Policy()
        self.assertEqual(p.cat['version'], remediation.CATALOGUE_VERSION)
        self.assertNotIn('observe_only', p.cat)
        self.assertEqual(p.decide(self.spec('F02'), self.OBS, True)['action'], 'restart_workload')

    def test_v2_observe_only(self):
        from v2 import remediation
        p = remediation.Policy(catalogue_version=remediation.CATALOGUE_VERSION_V2)
        self.assertEqual(p.cat['observe_only'], ['F02', 'F03', 'F07', 'F08'])
        self.assertNotEqual(p.cat['sha256'], remediation.catalogue()['sha256'])
        for fam in ('F02', 'F03', 'F07', 'F08'):
            d = p.decide(self.spec(fam), self.OBS, True)
            self.assertIsNone(d['action'], d)
            self.assertEqual(d['reason'], remediation.OBSERVE_ONLY_REASON)
            self.assertEqual(d['observe_only'][0]['action'], 'restart_workload')
            self.assertIs(d['observe_only'][0]['execute'], False)
        self.assertEqual(p.decide(self.spec('F06'), self.OBS, True)['action'], 'rollout_undo')
        self.assertEqual(p.decide(self.spec('F02'), self.OBS, False)['reason'], 'MODE_DISABLED_BRAIN_VALIDATION')
        with self.assertRaises(ValueError):
            remediation.Policy(catalogue_version='odys.factory.v2.remediation-catalogue.v9')


class TestRemediationCheckV2IsAV1Superset(unittest.TestCase):
    """remediation_check_v2 under the default v1 catalogue decides exactly as the reviewed checker."""

    def test_same_verdicts_as_v1(self):
        for m in (manifest(), manifest(start='2026-11-04T03:09:30Z'), manifest(action='restart_workload'),
                  manifest(mode=False, executed=False), manifest(mode=False)):
            for mode in (True, False):
                self.assertEqual(rc.check(copy.deepcopy(m), mode, EP), {k: v for k, v in rc2.check(copy.deepcopy(m), mode, EP).items()
                                                                         if k != 'catalogue_version'})


if __name__ == '__main__':
    unittest.main()
