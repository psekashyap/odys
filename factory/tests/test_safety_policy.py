"""The Factory safety policy: one editable file, loaded by default (factory/safety_policy.py).

    python3 -I -B factory/tests/test_safety_policy.py

Held here: the committed default loads with no problem and equals the reviewed numbers; ODYS_SAFETY_POLICY names another
file; nothing adopts or approves a policy (no store, no record, no environment binding); the invariants are a closed list;
every value is checked (no NaN, infinity, wrong type or incoherent pair); a planner request only tightens; a contract never
raises a ceiling above the compiled guard's.
"""
import copy
import inspect
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
from factory import contract_builder as cb, safety_policy as sp  # noqa: E402

ENV = {'context': 'kind-odys-local', 'cluster': {'uid': '5e5e0004-0000-4000-8000-5e5e00000004', 'kubernetes_version': 'v1.34.0',
                                                'node_count': 3}}


def setv(p, dotted, value):
    d = p['limits']
    ks = dotted.split('.')
    for k in ks[:-1]:
        d = d[k]
    d[ks[-1]]['value'] = value
    return p


class Default(unittest.TestCase):
    def test_the_committed_default_loads_and_holds_the_reviewed_numbers(self):
        self.assertEqual(sp.path({}), sp.DEFAULT_PATH)
        p = sp.load(sp.DEFAULT_PATH)
        self.assertEqual(sp.problems(p), [])
        self.assertEqual(p['policy_id'], 'ODYS-DEFAULT')
        self.assertEqual(sorted(p['invariants']), sorted(sp.INVARIANTS))
        L = sp.effective_limits(p)['limits']
        self.assertEqual({k: L['host_gate.' + k] for k in ('disk_free_min_gib', 'mem_available_min_gib', 'nodes_ready')},
                         {'disk_free_min_gib': 6, 'mem_available_min_gib': 8, 'nodes_ready': 3})
        self.assertEqual(sp.ceilings(p), {'ingress': 3.0, 'internal': 300, 'retry': 30, 'cumulative': 120000, 'trace': 320000,
                                          'queue': 500})
        self.assertEqual((L['guard.floors.disk_free_min_gib'], L['guard.floors.mem_available_min_gib']), (12, 4))
        self.assertEqual((L['wallclock.episode_max_s'], L['wallclock.gate_a_max_s'], L['wallclock.gate_a_gap_min_s'],
                          L['wallclock.gate_a_gap_max_s']), (3599, 4196, 125, 1800))

    def test_odys_safety_policy_names_another_file_and_nothing_adopts_it(self):
        with tempfile.TemporaryDirectory() as d:
            p = sp.load()
            setv(p, 'host_gate.disk_free_min_gib', 20)
            f = os.path.join(d, 'mine.json')
            with open(f, 'w') as fh:
                json.dump(p, fh)
            self.assertEqual(sp.path({sp.ENV_PATH: f}), f)
            with mock.patch.dict(os.environ, {sp.ENV_PATH: f}):
                self.assertEqual(sp.effective_limits(sp.load())['limits']['host_gate.disk_free_min_gib'], 20)
            self.assertEqual(os.listdir(d), ['mine.json'], 'loading writes nothing: no adoption record, no store')
            with open(f, 'w') as fh:
                fh.write('{')
            with self.assertRaisesRegex(sp.PolicyRefused, 'not readable JSON'):
                sp.load(f)
            with self.assertRaisesRegex(sp.PolicyRefused, 'not readable JSON'):
                sp.load(os.path.join(d, 'absent.json'))
        for name in ('live_admissible', 'candidate_policy', 'current_environment_policy', 'adopt', 'GUARD_PIN', 'V2_ROOT'):
            self.assertFalse(hasattr(sp, name), '%s: no adoption or environment binding is left' % name)

    def test_the_policy_is_not_bound_to_a_cluster(self):
        p = sp.load()
        self.assertEqual(sp.contract_safety(p, ENV)['policy_record'], p)
        other = dict(ENV, cluster=dict(ENV['cluster'], uid='u-2', node_count=6))
        self.assertEqual(sp.contract_safety(p, other)['ceilings'], sp.contract_safety(p, ENV)['ceilings'])
        self.assertEqual(sp.fingerprint(ENV)['cluster_uid'], ENV['cluster']['uid'])
        self.assertEqual(sp.policy_sha256(p), sp.policy_sha256(copy.deepcopy(p)))


class Values(unittest.TestCase):
    def test_the_invariants_are_a_closed_list(self):
        p = sp.load()
        p['invariants'] = [i for i in p['invariants'] if i != 'single_kubernetes_writer']
        self.assertTrue(any('closed list' in w for w in sp.problems(p)))
        p = sp.load()
        p['invariants'].append('anything_goes')
        self.assertTrue(any('unknown invariants' in w for w in sp.problems(p)))

    def test_every_value_is_checked(self):
        for k, v in (('guard.ceilings.internal', float('nan')), ('guard.ceilings.internal', float('inf')),
                     ('guard.ceilings.internal', -1.0), ('guard.ceilings.ingress', True), ('host_gate.auto_recover', 0),
                     ('host_gate.nodes_ready', 3.0), ('host_gate.nodes_ready', 0), ('guard.ceilings.ingress', 0.0),
                     ('wallclock.episode_max_s', 0), ('wallclock.gate_a_gap_min_s', 2000)):
            with self.subTest(k=k, v=v):
                self.assertTrue(sp.problems(setv(sp.load(), k, v)), (k, v))
        p = sp.load()
        del p['limits']['guard']['ceilings']['queue']
        self.assertIn('limit guard.ceilings.queue missing', sp.problems(p))
        p = sp.load()
        p['limits']['guard']['ceilings']['queue'].pop('source')
        self.assertTrue(any('provenance/source' in w for w in sp.problems(p)))
        self.assertEqual(sp.problems({'schema': 'x'}), ['not a %s record' % sp.SCHEMA])
        self.assertEqual(sp.problems(None), ['not a %s record' % sp.SCHEMA])

    def test_a_planner_only_tightens(self):
        p = sp.load()
        e = sp.effective_limits(p, {'guard.ceilings.internal': 250.0, 'host_gate.mem_available_min_gib': 55})
        self.assertEqual(set(e['tightened']), {'guard.ceilings.internal', 'host_gate.mem_available_min_gib'})
        for req in ({'guard.ceilings.internal': 300.1}, {'host_gate.mem_available_min_gib': 5}, {'host_gate.nodes_ready': 2},
                    {'wallclock.episode_max_s': 4000}, {'wallclock.gate_a_gap_min_s': 60}, {'not.a.limit': 1},
                    {'guard.ceilings.ingress': True}, {'guard.ceilings.internal': float('nan')}, {'guard.ceilings.internal': -1.0},
                    {'host_gate.mem_available_min_gib': float('inf')}, {'wallclock.gate_a_gap_min_s': 2000},
                    {'guard.ceilings.ingress': 0.0}, {'host_gate.auto_recover': not p['limits']['host_gate']['auto_recover']['value']}):
            with self.subTest(req=req), self.assertRaisesRegex(sp.PolicyRefused, 'PLANNER_MAY_NOT_WEAKEN'):
                sp.effective_limits(p, req)

    def test_the_unreported_balloon_setting_defaults_to_refuse_and_only_tightens(self):
        p = sp.load()
        self.assertEqual(sp.effective_limits(p)['limits']['host_gate.balloon_unreported'], 'refuse', 'the committed default')
        del p['limits']['host_gate']['balloon_unreported']
        self.assertEqual(sp.problems(p), [])
        self.assertEqual(sp.effective_limits(p)['limits']['host_gate.balloon_unreported'], 'refuse', 'absent -> refuse')
        self.assertTrue(sp.problems(setv(sp.load(), 'host_gate.balloon_unreported', 'yes')))
        self.assertTrue(sp.problems(setv(sp.load(), 'host_gate.balloon_unreported', True)))
        admit = setv(sp.load(), 'host_gate.balloon_unreported', 'admit')
        self.assertEqual(sp.problems(admit), [])
        e = sp.effective_limits(admit, {'host_gate.balloon_unreported': 'refuse'})
        self.assertEqual(e['tightened'], {'host_gate.balloon_unreported': {'from': 'admit', 'to': 'refuse'}})
        with self.assertRaisesRegex(sp.PolicyRefused, 'PLANNER_MAY_NOT_WEAKEN'):
            sp.effective_limits(sp.load(), {'host_gate.balloon_unreported': 'admit'})
        self.assertEqual(sp.compare(admit, sp.load())['host_gate.balloon_unreported'], 'WEAKER')

    def test_compare(self):
        p, q = sp.load(), sp.load()
        setv(q, 'guard.ceilings.internal', 900.0)
        setv(q, 'host_gate.mem_available_min_gib', 2)
        setv(q, 'host_gate.nodes_ready', 6)
        c = sp.compare(q, p)
        self.assertEqual((c['guard.ceilings.internal'], c['host_gate.mem_available_min_gib'], c['host_gate.nodes_ready'],
                          c['guard.ceilings.queue']), ('WEAKER', 'WEAKER', 'DIFFERENT', 'SAME'))
        self.assertEqual(sp.compare(p, q)['guard.ceilings.internal'], 'STRICTER')


class ContractBuilder(unittest.TestCase):
    """Review B-1: a caller can never raise a ceiling; only a usable policy record changes the reference, never upward."""

    def test_no_caller_ceiling_and_the_compiled_guard_clamps(self):
        src = inspect.getsource(cb.build)
        self.assertNotIn("safety.get('policy_ceilings')", src)
        self.assertIn('safety_policy.problems(spol)', src)
        self.assertIn('min(GUARD_V4_CEILINGS[m], v)', src)            # D-m1: clamp to the compiled guard
        with self.assertRaises(sp.PolicyRefused):
            sp.contract_safety(setv(sp.load(), 'guard.ceilings.ingress', float('nan')), ENV)
        with self.assertRaisesRegex(sp.PolicyRefused, 'PLANNER_MAY_NOT_WEAKEN'):
            sp.contract_safety(sp.load(), ENV, request={'guard.ceilings.ingress': 30.0})


if __name__ == '__main__':
    unittest.main()
