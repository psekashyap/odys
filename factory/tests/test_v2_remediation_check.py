import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))


class TestRemediationPolicyCatalogueV2(unittest.TestCase):
    def spec(self, fam):
        return {'steps': [{'step_id': 'a', 'family': fam, 'target': {'selector': {'name': 'svc-001'}}}]}

    OBS = {'effect': {'observed': True, 'observed_for_s': 120}}

    def test_v1_unchanged(self):
        from factory import remediation
        p = remediation.Policy()
        self.assertEqual(p.cat['version'], remediation.CATALOGUE_VERSION)
        self.assertNotIn('observe_only', p.cat)
        self.assertEqual(p.decide(self.spec('F02'), self.OBS, True)['action'], 'restart_workload')

    def test_v2_observe_only(self):
        from factory import remediation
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



if __name__ == '__main__':
    unittest.main()
