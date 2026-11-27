"""C4 tools/world_search_v2.py: refusal classification (histogram resolution is not infeasibility), inherited labels, and a tiny
offline run over a synthetic release-judged world line (no ~/day9-ops input, no cluster, no process).

  cd ops/factory && nice -n 19 python3 -I -B v2/tests/test_v2_world_search_v2.py
"""
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), 'tools'))
import world_search_v2 as ws  # noqa: E402

RES = ('INFEASIBLE (STATISTICAL_POWER): pre_injection.p95_rel_delta: power 0.000 < 0.800 at the minimum effect 0.0375 s (threshold 0.01547 s, '
       'resolution bias bound 0.0375 s); post_recovery.p95_rel_delta: power 0.000 < 0.800 at the minimum effect 0.0375 s (threshold 0.01513 s, '
       'resolution bias bound 0.0375 s)')
POW = 'INFEASIBLE (STATISTICAL_POWER): effect.F03.target_non2xx_ratio_delta: power 0.41 < 0.800 at the minimum effect 0.01 (n 120)'


def world(k=0, c=0):
    t = {'service': 'svc-005', 'slot': '', 'expected_rps': 10.0, 'min_caller_timeout_ms': 1000, 'worst_call_latency_ms': 20}
    return {'regime': 'small_sparse', 'verdict': 'ELIGIBLE', 'k': k, 'c': c, 'seed': 1906743329 + c, 'lam': 1.4, 'A': 20.0,
            'safe_peak_milli_rps': 4600, 'service_count': 19, 'world_bundle_sha256': 'e' * 64,
            'targets': {'F01': [t], 'F03': [t], 'F05': [dict(t, slot='ds-1')]}}


class TestClassify(unittest.TestCase):
    def test_resolution_is_not_infeasible(self):
        r = {'status': 'REFUSED', 'refusal': {'class': ['STATISTICAL_POWER'], 'refusals': [{'class': 'STATISTICAL_POWER', 'detail': RES}]}}
        self.assertEqual(ws.classify(r), 'REFUSED: histogram resolution')
        r = {'status': 'REFUSED', 'refusal': {'class': ['STATISTICAL_POWER'], 'refusals': [{'class': 'STATISTICAL_POWER', 'detail': RES + '; ' + POW}]}}
        self.assertEqual(ws.classify(r), 'REFUSED: STATISTICAL_POWER')  # a genuine power shortfall is never relabelled
        self.assertEqual(ws.classify({'status': 'CONTRACT'}), 'CONTRACT')
        new = ('INFEASIBLE (STATISTICAL_POWER): pre_injection.p95_rel_delta: power 0.000 < 0.800 at 0.0244 s (threshold 0.001728 s, '
               'full-width interpolation bias bound 0.075 s, se1 0.000835)')
        ok = new.replace('bias bound 0.075 s', 'bias bound 0.02 s')
        cls = {'class': ['STATISTICAL_POWER']}
        self.assertEqual(ws.classify({'status': 'REFUSED', 'refusal': dict(cls, refusals=[{'detail': new}])}), 'REFUSED: histogram resolution')
        self.assertEqual(ws.classify({'status': 'REFUSED', 'refusal': dict(cls, refusals=[{'detail': ok}])}), 'REFUSED: STATISTICAL_POWER')
        self.assertEqual(ws.inherited(None, 'F01', 'unseen')['verdict'], 'NOT_IN_V1_SEARCH')


class TestPlannedBuckets(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()   # a scratch attempt ledger: never the production run/attempts
        self.ledger = os.path.join(self.tmp.name, 'attempts')

    def tearDown(self):
        self.tmp.cleanup()

    def test_resolution_refusal_becomes_a_contract_or_a_genuine_refusal_on_the_planned_world(self):
        """Planning counterfactual: the same world and target, V1 buckets vs the world planned with I5 latency_buckets."""
        from v2 import science_policy as sp
        from v2.families import registry
        w = world()
        tgt = w['targets']['F03'][0]
        out = {}
        for le in (ws.V1_LE, ws.FINE_LE):
            (wp, m, slot), why = ws.world_inputs('small_sparse', w, 'F03', tgt, le)
            self.assertIsNone(why)
            ad = registry.ADAPTERS['F03']
            moves = {'target_non2xx_ratio_delta': 'increase'}
            fr = ad.i2_record(wp, requires={'workload_kinds': ['deployment'], 'rbac': [], 'technology': [], 'runtime_control': True},
                              target_eligibility={'rule': 'test', 'eligible': [{'service': tgt['service'], 'slot': None, 'kind': 'kubernetes'}],
                                                  'excluded': []},
                              signals=[{'metric': 'target_non2xx_ratio_delta', 'role': 'effect', 'direction': 'increase', 'series': 'target'}],
                              observable_signals=['metrics'],
                              mechanism={'description': 'error injection', 'moves': moves, 'params': ws.MECH['F03']},
                              quiescence={'queue': False, 'datastore': False, 'rules': None})
            r = ws.cli.build_contract(wp, m, fr, sp.default_policy(), ws.BOUNDS, ws.planning('F03', 'small_sparse', w, fr), ws.AT['freeze'],
                                      ws.AT['derived'], signer='test', identity={'campaign_id': 'T', 'cluster_uid': 'u'},
                                      **ws.ledger_kw(self.ledger))
            out[len(le)] = ws.classify(r)
            if le is ws.FINE_LE:
                self.assertEqual(ws.wpl.planned_bounds(wp), ws.PLANNED_LB['bounds_s'])
        self.assertEqual(out[len(ws.V1_LE)], 'REFUSED: histogram resolution')
        self.assertNotEqual(out[len(ws.FINE_LE)], 'REFUSED: histogram resolution')   # a contract or a genuine refusal


class TestLedgerGuard(unittest.TestCase):
    def test_the_production_ledger_is_refused(self):
        import inspect
        params = inspect.signature(ws.cli.build_contract).parameters
        if 'test_ledger_root' not in params and 'ledger_root' not in params:   # an A without an attempt ledger: nothing to pass
            self.assertEqual(ws.ledger_kw(None), {})
            return
        with self.assertRaises(SystemExit):   # the production ledger and anything under the production run root
            ws.ledger_kw(ws.PRODUCTION_LEDGER)
        with self.assertRaises(SystemExit):
            ws.ledger_kw(os.path.join(ws.PRODUCTION_RUN, 'scratch'))
        with self.assertRaises(SystemExit):   # no root at all
            ws.ledger_kw(None)
        with tempfile.TemporaryDirectory() as d:   # A's current API: C4 is never the operator CLI -> test_ledger_root
            kw = ws.ledger_kw(os.path.join(d, 'attempts'))
            self.assertEqual(list(kw), ['test_ledger_root' if 'test_ledger_root' in params else 'ledger_root'])
            self.assertNotIn('production_ledger', kw)


class TestRun(unittest.TestCase):
    def test_tiny_offline_matrix(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 'WORLDS.jsonl')
            with open(p, 'w') as fh:
                fh.write(json.dumps(world()) + '\n')
            mx = ws.run(p, None, 1, os.path.join(d, 'attempts'))
        self.assertEqual(sorted({k.split('|')[1] for k in mx['cells']}), sorted(ws.CLASSES))
        c = mx['cells']['F01|small_sparse']
        self.assertEqual(c['worlds'], 1)
        self.assertTrue(set(c['outcomes']) <= {'CONTRACT', 'REFUSED: histogram resolution'} or any(k.startswith('REFUSED') for k in c['outcomes']))
        self.assertIn('NO ELIGIBLE WORLD', ''.join(mx['cells']['F01|large_dense']['outcomes']))
        self.assertIn('no F07 target', ''.join(mx['cells']['F07|small_sparse']['outcomes']))
        self.assertTrue(all(r['buckets'] in ('V1', 'PLANNED latency_buckets (I5)') for r in mx['rows']))
        self.assertEqual(set(mx['summary']), {'v1_buckets', 'planned_latency_buckets'})
        self.assertTrue(all(x.startswith(('GENERIC', 'FAMILY_MODULE')) for x in c['i2_source']), c['i2_source'])


if __name__ == '__main__':
    unittest.main()
