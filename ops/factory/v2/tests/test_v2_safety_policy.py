import copy
import json
import os
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
from v2 import common, contract_builder as cb, safety_policy as sp  # noqa: E402
from v2.smoke import f06_smoke  # noqa: E402

ENV = {'context': 'kind-arena-day9', 'cluster': {'uid': '5e5e0004-0000-4000-8000-5e5e00000004', 'kubernetes_version': 'v1.34.0',
                                                 'node_count': 3}}
FOREIGN = {'context': 'kind-big', 'content_sha256': 'ab' * 32,
           'cluster': {'uid': 'u-2', 'kubernetes_version': 'v1.35.0', 'node_count': 6}}


def write(path, data):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'wb') as f:
        f.write(data)


class Store(unittest.TestCase):
    """A store holding byte copies of the real r3 records when present, else synthetic files plus patched shas."""
    def setUp(self):
        self.td = tempfile.TemporaryDirectory()
        self.store = self.td.name
        real = os.path.expanduser('~/day9-ops/factory-v2')
        self.patched = {}
        for rel, key in ((sp.R3['record'], 'sha256'), (sp.R3['go'], 'go_sha256')):
            src = os.path.join(real, rel)
            if os.path.isfile(src) and common.sha256_file(src) == sp.R3[key]:
                os.makedirs(os.path.dirname(os.path.join(self.store, rel)), exist_ok=True)
                shutil.copyfile(src, os.path.join(self.store, rel))
            else:
                write(os.path.join(self.store, rel), b'synthetic ' + rel.encode())
                self.patched[key] = common.sha256_file(os.path.join(self.store, rel))
        for rel in sp.R3_EVIDENCE:
            write(os.path.join(self.store, rel), b'review')
        self._old, self._root = dict(sp.R3), sp.V2_ROOT
        sp.R3.update(self.patched)
        sp.V2_ROOT = self.store

    def tearDown(self):
        sp.R3.clear()
        sp.R3.update(self._old)
        sp.V2_ROOT = self._root
        self.td.cleanup()


class TestCurrent(Store):
    def test_valid_and_equals_reviewed_constants(self):
        p = sp.current_environment_policy()
        self.assertEqual(sp.validate(p), [])
        L = sp.effective_limits(p)['limits']
        for m, v in cb.GUARD_V4_CEILINGS.items():
            self.assertEqual(L['guard.ceilings.' + m], v)
        for k, v in f06_smoke.HOST_GATE.items():
            self.assertEqual(L['host_gate.' + k], v)
        self.assertEqual(L['host_gate.mem_available_min_gib'], f06_smoke.MEM_FLOOR_GIB)
        self.assertEqual(L['wallclock.gate_a_max_s'], f06_smoke.STEP_TIMEOUT_S['gate_a'])
        self.assertEqual(L['wallclock.episode_max_s'], f06_smoke.STEP_TIMEOUT_S['episode'])
        self.assertEqual(L['wallclock.gate_a_gap_min_s'], f06_smoke.GATE_A_GAP_S)
        self.assertEqual(L['wallclock.gate_a_gap_max_s'], f06_smoke.GATE_A_GAP_MAX_S)
        self.assertEqual((L['guard.floors.mem_available_min_gib'], L['guard.floors.disk_free_min_gib']), (4, 12))

    def test_admissible_here_only(self):
        p = sp.current_environment_policy()
        self.assertEqual(sp.live_admissible(p, ENV, self.store), [])
        self.assertTrue(any('cluster_uid' in w for w in sp.live_admissible(p, FOREIGN, self.store)))
        self.assertTrue(any('store is required' in w for w in sp.live_admissible(p, ENV, None)))

    def test_rebound_or_weakened_or_forged_refused(self):
        p = sp.current_environment_policy()
        p['environment'] = sp.fingerprint(FOREIGN)                     # M-1 re-bound
        self.assertTrue(any('r3 environment' in w for w in sp.live_admissible(p, FOREIGN, self.store)))
        w = sp.current_environment_policy()                              # M-1 weakened by reference
        w['limits']['host_gate']['mem_available_min_gib']['value'] = 10
        w['limits']['guard']['ceilings']['ingress']['value'] = 30.0
        self.assertTrue(any('departs from r3' in x for x in sp.live_admissible(w, ENV, self.store)))
        f = sp.candidate_policy(ENV, {'mem_total_gib': 62})              # M-1 forged candidate
        f.update(status='ADOPTED', adoption={'kind': 'BY_REFERENCE', 'record': sp.R3['record'], 'sha256': '5'},
                 validation={'verdict': 'PASS', 'evidence': []})
        why = sp.live_admissible(f, ENV, self.store)
        self.assertTrue(any('exactly V2-SC-1 r3' in x for x in why))
        self.assertTrue(any('no evidence' in x for x in why))

    def test_record_adoption(self):
        c = sp.candidate_policy(FOREIGN, {'mem_total_gib': 256})
        c['status'] = 'ADOPTED'
        ev = os.path.join(self.store, 'reports', 'ENVELOPE.json')
        write(ev, b'{}')
        c['validation'] = {'verdict': 'PASS', 'evidence': [{'path': 'reports/ENVELOPE.json', 'sha256': common.sha256_file(ev)}]}
        rv = os.path.join(self.store, 'reports', 'REVIEW-SP.md')
        write(rv, b'VERDICT: NO BLOCKER\n')
        review = {'path': 'reports/REVIEW-SP.md', 'sha256': common.sha256_file(rv)}

        def adopt(name, body, mode=0o444):
            rec = os.path.join(self.store, 'approved', name)
            write(rec, json.dumps(body).encode())
            os.chmod(rec, mode)
            c['adoption'] = {'kind': 'RECORD', 'record': 'approved/' + name, 'sha256': common.sha256_file(rec)}
        adopt('A1.json', {'decision': 'ADOPT_SAFETY_POLICY', 'policy_sha256': 'x', 'review': review})
        self.assertTrue(any('does not adopt this profile' in w for w in sp.live_admissible(c, FOREIGN, self.store)))
        adopt('A2.json', {'decision': 'ADOPT_SAFETY_POLICY', 'policy_sha256': sp.policy_sha256(c), 'review': review}, 0o644)
        self.assertTrue(any('writable' in w for w in sp.live_admissible(c, FOREIGN, self.store)))
        adopt('A3.json', {'decision': 'ADOPT_SAFETY_POLICY', 'policy_sha256': sp.policy_sha256(c)})
        self.assertTrue(any('NO BLOCKER review' in w for w in sp.live_admissible(c, FOREIGN, self.store)))
        adopt('A4.json', {'decision': 'ADOPT_SAFETY_POLICY', 'policy_sha256': sp.policy_sha256(c), 'review': review})
        self.assertEqual(sp.live_admissible(c, FOREIGN, self.store), [])     # D-m1: satisfiable (no circularity)
        self.assertTrue(any('cluster_uid' in w for w in sp.live_admissible(c, ENV, self.store)))
        with tempfile.TemporaryDirectory() as other:
            self.assertTrue(any('not the V2 root' in w for w in sp.live_admissible(c, FOREIGN, other)))


class TestGuardPin(unittest.TestCase):
    """The shipped guard is v5; the historical r3 profile keeps the guard v4 it adopted (never re-labelled)."""
    V5 = '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69'
    V4 = 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102'

    def test_shipped_v5_and_historical_r3_v4(self):
        self.assertEqual((sp.GUARD_PIN, sp.R3_GUARD_PIN), (self.V5, self.V4))
        r3 = sp.current_environment_policy()['limits']['guard']['pin_sha256']
        self.assertEqual((r3['value'], r3['provenance']), (self.V4, 'ADOPTED_RECORD'))
        c = sp.candidate_policy(FOREIGN, {'mem_total_gib': 256})
        pin = c['limits']['guard']['pin_sha256']
        self.assertEqual((pin['value'], pin['provenance']), (self.V5, 'DECLARED'))
        self.assertIn('guard_v5_def010.py', pin['source'])
        self.assertEqual(sp.validate(c), [])
        self.assertEqual(sp.compare(c, sp.current_environment_policy())['guard.pin_sha256'], 'DIFFERENT')
        # every other inherited guard limit is unchanged from r3
        self.assertEqual(c['limits']['guard']['ceilings'], {k: dict(v, provenance='V1_REFERENCE', source='inherited from ENV-KIND-ARENA-DAY9-S1: ' + v['source'])
                                                            for k, v in sp.current_environment_policy()['limits']['guard']['ceilings'].items()})


class TestValues(unittest.TestCase):
    def test_nan_inf_pin_refused(self):
        for k, v in (('guard.ceilings.internal', float('nan')), ('guard.ceilings.internal', float('inf')),
                     ('guard.pin_sha256', 'bdaf7c99'), ('host_gate.auto_recover', 0), ('host_gate.nodes_ready', 3.0)):
            p = sp.current_environment_policy()
            ks = k.split('.')
            d = p['limits']
            for x in ks[:-1]:
                d = d[x]
            d[ks[-1]]['value'] = v
            self.assertTrue(sp.validate(p), (k, v))

    def test_tighten_and_weaken(self):
        p = sp.current_environment_policy()
        e = sp.effective_limits(p, {'guard.ceilings.internal': 250.0, 'host_gate.mem_available_min_gib': 55})
        self.assertEqual(set(e['tightened']), {'guard.ceilings.internal', 'host_gate.mem_available_min_gib'})
        for req in ({'guard.ceilings.internal': 300.1}, {'host_gate.mem_available_min_gib': 45}, {'host_gate.nodes_ready': 2},
                    {'wallclock.episode_max_s': 4000}, {'wallclock.gate_a_gap_min_s': 60}, {'host_gate.balloon_kb_max': 1},
                    {'guard.pin_sha256': 'f' * 64}, {'not.a.limit': 1}, {'guard.ceilings.ingress': True},
                    {'guard.ceilings.internal': float('nan')}, {'guard.ceilings.internal': -1.0},
                    {'guard.ceilings.internal': float('-inf')}, {'host_gate.balloon_kb_max': -1},
                    {'host_gate.mem_available_min_gib': float('inf')}, {'wallclock.gate_a_gap_min_s': 2000},
                    {'guard.ceilings.ingress': 0.0}, {'host_gate.auto_recover': True}):
            with self.assertRaisesRegex(sp.PolicyRefused, 'PLANNER_MAY_NOT_WEAKEN'):
                sp.effective_limits(p, req)

    def test_invariants_closed(self):
        p = sp.current_environment_policy()
        p['invariants'] = [i for i in p['invariants'] if i != 'single_kubernetes_writer']
        self.assertTrue(any('closed list' in w for w in sp.validate(p)))

    def test_candidate_never_live_and_compare(self):
        c = sp.candidate_policy(FOREIGN, {'mem_total_gib': 256, 'disk_total_gib': 1000},
                                {'guard.ceilings.internal': {'value': 900.0, 'source': 'operator declaration X'}})
        self.assertEqual(sp.validate(c), [])
        L = sp.effective_limits(c)['limits']
        self.assertEqual((L['host_gate.nodes_ready'], L['host_gate.mem_available_min_gib'], L['guard.ceilings.internal']),
                         (6, 205, 900.0))
        with tempfile.TemporaryDirectory() as d:
            why = sp.live_admissible(c, FOREIGN, d)
        self.assertTrue(any('CANDIDATE' in w for w in why))
        cmp = sp.compare(c, sp.current_environment_policy())
        self.assertEqual((cmp['guard.ceilings.internal'], cmp['host_gate.mem_available_min_gib'], cmp['host_gate.nodes_ready']),
                         ('WEAKER', 'STRICTER', 'DIFFERENT'))
        self.assertEqual(c['limits']['guard']['ceilings']['ingress']['provenance'], 'V1_REFERENCE')


class TestBuilderB1(unittest.TestCase):
    """Review B-1: a caller can never raise a ceiling; only an admissible policy record changes the reference."""
    def test_policy_ceilings_key_ignored_and_candidate_refused(self):
        import inspect
        src = inspect.getsource(cb.build)
        self.assertNotIn("safety.get('policy_ceilings')", src)
        self.assertIn('live_admissible(spol, environment,', src)     # D-M1: the contract's own environment
        self.assertIn('min(GUARD_V4_CEILINGS[m], v)', src)            # D-m1: clamp to the compiled guard
        with self.assertRaises(sp.PolicyRefused):
            sp.contract_safety(sp.candidate_policy(FOREIGN, {'mem_total_gib': 256},
                                                   {'guard.ceilings.ingress': {'value': 30.0}}), FOREIGN, tempfile.gettempdir())


if __name__ == '__main__':
    unittest.main()
