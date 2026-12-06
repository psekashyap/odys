"""compound.member_contract_section: the per-member I4 contract section from per-member I2 records (stdlib unittest; synthetic).

  nice -n 19 python3 -I -B -m unittest discover -s factory/tests -p test_v2_compound_contract.py

The specs are the generic compound fixtures built through compound_spec (tests/compound/generic/build_fixtures.py); each member's
I2 fault-requirements.v1 record is the interface example re-targeted to the member (validated by v2.iface.fault). A's compiler is not
on factory-v2-gen: the compile step is a stub here (compound.A_COMPILER is the marked hook).
"""
import copy
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, os.path.join(HERE, 'compound', 'generic'))

from factory import common, compound, compound_spec as cs, families  # noqa: E402
from factory.iface import fault as i2  # noqa: E402
import build_fixtures as bf  # noqa: E402

KIND = {'datastore_latency': {'F05': 'redis', 'F09': 'minio', 'F04': 'postgres'}, 'queue_backlog': {'F07': 'kafka', 'F08': 'rabbitmq'}}
DI = common.schema('derivation-input')


def i2_for(m, metric, extra_measures=()):
    """The I2 example re-targeted to member m, with one effect and one recovery measure on `metric`."""
    r = {k: copy.deepcopy(v) for k, v in i2.example().items() if k != 'content_sha256'}
    fam = families.FAMILIES[m['family']]
    kind = KIND.get(m['signal'], {}).get(m['family'], 'service')
    r.update(requirements_id='generic.%s.%s' % (m['family'], m['step_id']), family=m['family'], actuator=fam['actuator'], name=fam['name'],
             target_eligibility={'rule': 'test', 'eligible': [{'service': m['target']['service'], 'slot': m['target']['slot'], 'kind': kind}],
                                 'excluded': []},
             measures=[{'id': 'M-EFF', 'role': 'effect', 'metric': metric, 'direction': 'increase', 'window': 'effect', 'definition': 'test'},
                       {'id': 'M-REC', 'role': 'recovery', 'metric': metric, 'direction': 'decrease', 'window': 'recovery',
                        'definition': 'test'}] + list(extra_measures))
    r = common.stamp(r)
    probs = i2.validate(r)
    assert probs == [], probs
    return r


def case(name, metric_of=None):
    """(spec with per-member I2 refs, {sha: I2}, timing)."""
    fx = bf.build(name)
    spec = {k: copy.deepcopy(v) for k, v in fx['spec'].items() if k != 'content_sha256'}
    reqs = {}
    for m in spec['members']:
        metric = (metric_of or {}).get(m['step_id'], spec['attribution_plan']['member_metrics'][m['step_id']])
        r = i2_for(m, metric)
        m['fault_requirements'] = {'schema': r['schema'], 'sha256': r['content_sha256']}
        reqs[r['content_sha256']] = r
    return common.stamp(spec), reqs, fx['timing']


def stub_compiler(skeletons, ctx, per_member_m=False):
    """Test stand-in for A's compiler: one Bonferroni check per skeleton, m counted across every member."""
    out = []
    for sk in skeletons:
        m = sum(1 for x in skeletons if x['member'] == sk['member']) if per_member_m else len(skeletons)
        out.append({'id': sk['id'], 'member': sk['member'], 'role': sk['role'], 'metric': sk['metric'],
                    'alpha_allocated': {'holm_family': 'episode', 'family_alpha': 0.05, 'm': m, 'design_alpha': 0.05 / m,
                                        'rank_rule': 'bonferroni'}, 'source': 'TEST STUB (not A\'s compiler)'})
    return out


stub_compiler.IS_STUB = True


def DIS(spec):
    return {m['step_id']: {'schema': DI, 'sha256': 'c' * 64} for m in spec['members']}


class TestMemberContractSection(unittest.TestCase):
    def test_reference_and_other_pairs_compile(self):
        for name in ('f05_f09', 'f06_f08', 'f03_f09', 'f03_f06'):
            spec, reqs, timing = case(name)
            s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
            self.assertEqual((s['status'], s['governing']), ('STUB_COMPILED', False), (name, s['causes']))   # a stub never governs
            by = s['members']['by_step']
            self.assertEqual(sorted(by), ['a', 'b'])
            for sid, b in by.items():
                self.assertEqual(b['planning']['separation'], 'TARGET_DISJOINT')
                self.assertEqual(b['planning']['contaminated_by'], [])
                self.assertEqual(b['fault_requirements']['sha256'], [m for m in spec['members'] if m['step_id'] == sid][0]['fault_requirements']['sha256'])
            self.assertEqual(len(s['checks']), 4)                     # 2 measures x 2 members
            self.assertTrue(all(k['alpha_allocated']['m'] == 4 for k in s['checks']))
            self.assertEqual(s['members']['compound_spec'], {'schema': spec['schema'], 'sha256': spec['content_sha256']})
            self.assertEqual((s['compiler']['hook'], s['compiler']['stub'], s['compiler']['governing_ready']), ('compile_fn', True, False))
            self.assertTrue(s['compiler']['id'].endswith('stub_compiler'))
            for sid, b in by.items():   # I4 1.10 typed planning carries the I7 member schedule
                self.assertEqual(b['planning']['schedule'], [m for m in spec['members'] if m['step_id'] == sid][0]['schedule'])

    def test_i7_signal_parameters_reach_the_offline_contract(self):
        spec, reqs, timing = case('f05_f09')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
        self.assertEqual(s['compound_contract_members']['a'], {'signal': 'datastore_latency', 'slow_threshold_s': 0.25})
        spec, reqs, timing = case('f06_f08')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
        self.assertEqual(s['compound_contract_members']['a'], {'signal': 'queue_backlog', 'min_growth': 20})

    def test_chain_freezes_temporal_alone(self):
        spec, reqs, timing = case('chain3')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
        self.assertEqual(s['status'], 'STUB_COMPILED', s['causes'])
        sep = {k: v['planning']['separation'] for k, v in s['members']['by_step'].items()}
        self.assertEqual(sep, {'a': 'TARGET_DISJOINT', 'b': 'TEMPORAL_ALONE', 'c': 'TEMPORAL_ALONE'})
        self.assertEqual(s['members']['by_step']['c']['planning']['contaminated_by'], ['a', 'b'])

    def test_needs_compiler_hook(self):
        self.assertIsNone(compound.A_COMPILER)
        spec, reqs, timing = case('f05_f09')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec))
        self.assertEqual((s['status'], s['checks'], s['compiler']), ('NEEDS_COMPILER', [], None))
        self.assertEqual(len(s['skeletons']), 4)
        with open(compound.__file__) as fh:
            src = fh.read()
        self.assertNotIn('import acceptance', src)
        self.assertNotIn('from .acceptance', src)
        self.assertIn('>>> HOOK (Workstream A', src)

    def test_only_a_non_stub_a_compiler_governs(self):
        # delta review MINOR-B: COMPILED / governing only through the A_COMPILER hook with a non-stub compiler
        spec, reqs, timing = case('f05_f09')

        def a_compiler(sk, ctx):   # stands in for A's compiler being installed at the hook (not a stub by its flag)
            return stub_compiler(sk, ctx)
        saved = compound.A_COMPILER
        try:
            compound.A_COMPILER = a_compiler
            s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec))
            self.assertEqual((s['status'], s['governing'], s['compiler']['hook']), ('COMPILED', True, 'A_COMPILER'), s['causes'])
            stub_compiler_at_hook = stub_compiler
            compound.A_COMPILER = stub_compiler_at_hook
            s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec))
            self.assertEqual((s['status'], s['governing']), ('STUB_COMPILED', False))
        finally:
            compound.A_COMPILER = saved
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=a_compiler)
        self.assertEqual((s['status'], s['governing']), ('STUB_COMPILED', False))   # a caller's function is never governing

    def test_multiplicity_across_members_is_verified(self):
        spec, reqs, timing = case('f03_f06')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec),
                                             compile_fn=lambda sk, ctx: stub_compiler(sk, ctx, per_member_m=True))
        self.assertEqual(s['status'], 'REFUSED')
        self.assertTrue(all('across the members' in c['detail'] for c in s['causes']), s['causes'])

    def test_refusals(self):
        # the attribution metric is none of the member's effect measures
        spec, reqs, timing = case('f05_f09', metric_of={'a': 'slot_op_rate_ratio'})
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
        self.assertIn('attribution_plan.member_metrics.a', [c['constraint'] for c in s['causes']])
        # a missing I2 record and a missing derivation input
        spec, reqs, timing = case('f06_f08')
        one = dict(list(reqs.items())[:1])
        s = compound.member_contract_section(spec, one, timing, bf.WORLD, {}, compile_fn=stub_compiler)
        got = {c['constraint'] for c in s['causes']}
        self.assertTrue({'derivation_input.a', 'derivation_input.b'} <= got, got)
        self.assertTrue(any(g.startswith('requirements.') for g in got), got)
        self.assertEqual(s['status'], 'REFUSED')
        # a compiled check on a metric the member does not measure
        spec, reqs, timing = case('f06_f08')
        bad = lambda sk, ctx: [dict(k, metric='target_http_p95_delta_s') if k['member'] == 'b' else k for k in stub_compiler(sk, ctx)]  # noqa: E731
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=bad)
        self.assertTrue(any('none of member b' in c['detail'] for c in s['causes']), s['causes'])
        # I1 world-measurement without the member's per-slot / per-service series
        spec, reqs, timing = case('f06_f08')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler,
                                             measurement={'segments': [{'services': {}, 'slots': {}}]})
        self.assertEqual(sorted(c['constraint'] for c in s['causes']), ['measurement.a', 'measurement.b'])
        # an invalid spec stops before any member
        spec, reqs, timing = case('f06_f08')
        broken = dict(spec, relationship='causal_chain')
        s = compound.member_contract_section(broken, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
        self.assertEqual((s['status'], s['members']), ('REFUSED', None))


class TestI4Planning(unittest.TestCase):
    def test_planning_validates_as_i4_1_10(self):
        from factory.iface import contract as i4
        spec, reqs, timing = case('chain3')
        s = compound.member_contract_section(spec, reqs, timing, bf.WORLD, DIS(spec), compile_fn=stub_compiler)
        for sid, b in s['members']['by_step'].items():
            out = []
            i4.PLANNING.check(b['planning'], 'planning', out)
            self.assertEqual(out, [], sid)


class TestGenericFixtures(unittest.TestCase):
    def test_fixtures_are_reproducible(self):
        # the Go q01c v2 tests read these files: they must be what compound_spec builds today
        self.assertEqual(bf.main([]), 0)


if __name__ == '__main__':
    unittest.main()
