"""Tests for tools/contract_cli.py and contract_builder.build_v2: every family F01-F09 on fixture worlds produces a validated
experiment-contract.v2 or a quantified refusal; the compiled tolerances are pinned; V1 records are refused as governing input.

  nice -n 19 python3 -I -B factory/tests/test_v2_contract_cli.py
"""
import contextlib
import copy
import datetime
import io
import json
import os
import random
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from factory import common, contract_builder as cb, families, science_policy as sp  # noqa: E402
from factory.iface import contract as ic, fault as ifault, validate_any, world as iworld  # noqa: E402
sys.path.insert(0, os.path.join(os.path.dirname(HERE), 'tools'))
import contract_cli as cli  # noqa: E402
import test_v2_acceptance as T  # noqa: E402

FREEZE, DERIVED, MEASURED = '2026-11-05T12:00:00Z', '2026-11-05T11:55:00Z', '2026-11-05T11:46:00Z'
POLICY = sp.default_policy()
N = cb.num


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def P(v, prov='DECLARED', src='fixture I2 mechanism parameter'):
    r = {'value': v, 'provenance': prov, 'source': src, 'at': '2026-11-05T09:00:00Z'}
    if prov == 'MEASURED':
        r['evidence_id'] = 'w-healthy'
    return r


def _i1_segment(world, rng, nw, eid='w-healthy', start=None):
    seg = world.segment(rng, nw=nw, eid=eid, start=start)
    seg['start'], seg['end'] = iso(seg['start']), iso(seg['end'])
    lat, lw = seg.get('latency') or {}, seg.get('latency_windows') or {}
    slots = {}
    if 'slot' in seg:
        slots['svc-orders/slot-1'] = {'kind': 'datastore', 'ops': seg.pop('slot')['ops'], 'latency': lat.pop('slot'),
                                      'latency_windows': lw.pop('slot'), 'histogram_bounds_s': list(world.le)}
    if 'queue' in seg:
        q = seg.pop('queue')
        slots['svc-orders/q-1'] = {'kind': 'queue', 'depth': q['depth'], 'consumed': q['consumed'], 'handler_s': q['handler_s']}
    if slots:
        seg['slots'] = slots
    seg['services'] = {'svc-orders': {'requests': list(seg['target']['requests']), 'errors': list(seg['target']['errors']),
                                      'latency': lat['target'], 'histogram_bounds_s': list(world.le)}}
    seg['histogram_bounds_s'] = {w: list(world.le) for w in lat}
    return seg


def i1_measurement(world, seed=11, nw=T.NW, mid='fixture-world', segments=1, gap_s=3600.0):
    """A rev-1.2-only I1 measurement: the target as services{'svc-orders'}, the datastore slot as slots{'svc-orders/slot-1'} and the
    queue slot as slots{'svc-orders/q-1'} (cumulative le maps); no legacy slot / queue / latency.slot keys. segments > 1: that many
    Gate-A segments gap_s apart, the last ending 60 s before the seal (D-STAT-4 coverage)."""
    rng = random.Random(seed)
    last_end = T.d.compound.ts(T.SEAL) - 60
    segs = []
    for i in range(segments):
        end = last_end - (segments - 1 - i) * (nw * 5.0 + gap_s)
        segs.append(_i1_segment(world, rng, nw, eid='w-healthy' if segments == 1 else 'w-healthy-%d' % (i + 1),
                                start=None if segments == 1 else end - nw * 5.0))
    wp = iworld.example_profile()
    rec = {'schema': iworld.MEASUREMENT_SCHEMA, 'measurement_id': mid, 'world_profile': {'schema': wp['schema'], 'sha256': wp['content_sha256']},
           'namespace': 'arena-ep-0123456789abcdef0123',
           'stage': {'kind': 'gate_a', 'path': 'stages/%s/gate-a' % mid, 'sha256sums_sha256': '5' * 64, 'sealed_at': T.SEAL},
           'exporter': {'tool': 'factory/measure_export.py', 'sha256': '6' * 64}, 'measured_at': MEASURED, 'segments': segs}
    return wp, common.stamp(rec)


MECH = {'F01': {'replacement_ready_s': P(30.0, 'MEASURED'), 'target_replicas': P(2.0)},
        'F02': {'latency_ms': P(250.0), 'coverage': P(1.0)}, 'F03': {'error_fraction': P(0.3), 'coverage': P(1.0)},
        'F04': {'update_share': P(0.5, src='families/f04.py UPDATE_SHARE (worldgen generator.go:1716-1738)'), 'lock_timeout_ms': P(500.0)},
        'F05': {'latency_ms': P(100.0), 'coverage': P(1.0)}, 'F06': {'error_fraction': P(1.0), 'coverage': P(1.0)},
        'F07': {'consumer_concurrency': P(1.0)}, 'F08': {'consumer_concurrency': P(1.0), 'delay_ms': P(2000.0)},
        'F09': {'latency_ms': P(100.0), 'coverage': P(1.0)}}
SERIES = {'target_pod_replaced': 'pod', 'target_http_p95_delta_s': 'target', 'target_non2xx_ratio_delta': 'target',
          'slot_op_rate_ratio': 'slot', 'ns_non2xx_ratio_delta': 'namespace', 'slot_datastore_p95_delta_s': 'slot',
          'slot_queue_depth_growth': 'queue', 'slot_lock_timeout_rate': 'slot', 'slot_lock_wait_fraction': 'slot',
          'slot_queue_consume_rate_ratio': 'queue'}
EXTRA_EFFECT = {'F08': [('slot_queue_depth_growth', 'increase')]}      # declared by the adapter: judged (and in the Q01 record)
KIND = {'F04': 'postgres', 'F05': 'redis', 'F07': 'kafka', 'F08': 'rabbitmq', 'F09': 'minio'}


def requirements(fam, wp, extra_signals=(), measures=True, measure_params=None):
    from factory import derive
    base = ifault.example()
    f = families.FAMILIES[fam]
    moves = dict(derive.MECHANISMS[fam]['moves'])
    from factory import acceptance
    sig = [{'metric': m, 'role': 'effect', 'direction': d, 'series': SERIES[m]} for m, d in moves.items()] + list(extra_signals)
    for m_, d_ in EXTRA_EFFECT.get(fam, ()):
        sig.append({'metric': m_, 'role': 'effect', 'direction': d_, 'series': SERIES[m_]})
        moves[m_] = d_
    sig += [{'metric': m, 'role': 'recovery', 'direction': 'increase' if m in sp.DECREASE_METRICS else 'decrease', 'series': SERIES[m]}
            for m in acceptance.DEFAULT_RECOVERY[fam]]
    ms = [{'id': '%s-M%d' % (fam, i + 1), 'role': x['role'], 'metric': x['metric'], 'direction': x['direction'],
           'window': x['role'], 'definition': 'fixture measure %s %s' % (x['role'], x['metric'])}
          for i, x in enumerate(z for z in sig if z['role'] in ('effect', 'recovery'))]
    for x in ms:
        if measure_params and x['metric'] in measure_params:
            x['params'] = measure_params[x['metric']]
    for s in extra_signals:
        if s['role'] == 'effect':
            moves[s['metric']] = s['direction']
    q = fam in ('F07', 'F08')
    rec = dict({k: v for k, v in base.items() if k != 'content_sha256'},
               requirements_id='fixture.%s' % fam, family=fam, name=f['name'], actuator=f['actuator'],
               world_profile={'schema': wp['schema'], 'sha256': wp['content_sha256']},
               requires={k: v for k, v in f['requires'].items()},
               target_eligibility={'rule': 'fixture', 'eligible': [{'service': 'svc-orders', 'slot': (
                                       'q-1' if fam in ('F07', 'F08') else 'slot-1') if fam in KIND else None,
                                                                    'kind': KIND.get(fam, 'kubernetes')}], 'excluded': []},
               signals=sig, mechanism={'description': derive.MECHANISMS[fam]['mechanism'], 'moves': moves, 'params': MECH[fam]},
               remediation={'class': f['remediation'], 'action': 'none' if f['remediation'] == 'none' else f['remediation'],
                            'execute': False, 'catalogue_entry': None},
               quiescence={'queue': q, 'datastore': fam in ('F04', 'F05', 'F09'), 'rules': 'K0-K7' if q else None},
               holds=[], produced_at='2026-11-05T09:00:00Z', producer='tests/test_v2_contract_cli.py')
    if measures:
        rec['measures'] = ms
    return common.stamp(rec)


BOUNDS = dict(T.BOUNDS, clock_skew_s=dict(T.SKEW), safety_policy={'schema': 'odys.factory.v2.safety-policy.v1', 'sha256': '7' * 64,
                                                                  'id': 'kind-arena-day9-class-s'})


def planning(fam):
    return {'contract_id': 'fixture.%s.c1' % fam,
            'actuator_params': {k: v for k, v in MECH[fam].items() if v['provenance'] == 'DECLARED'},
            'steps': [{'step_id': 'a', 'family': fam, 'offset_s': 0.0, 'ttl_s': 0.0}],
            'measured_inputs': {
                'world': {'sum_http_mult': N(4.0, 'ESTIMATE', 'worldgen model'), 'safe_peak_rps': N(20.0, 'ESTIMATE', 'worldgen model'),
                          'regime': 'small_sparse'},
                'healthy': {'internal_realized_over_planned': N(1.0, 'MEASURED', 'fixture world measurement')},
                'members': {'a': {'http_mult': N(1.0, 'ESTIMATE', 'model'), 'ops_per_entry': N(1.0, 'ESTIMATE', 'model'),
                                  'amplification': {'world': {'fault': N(1.2, 'MEASURED', 'this world'), 'removal': N(1.2, 'MEASURED', 'this world'),
                                                              'source': 'fixture single-member reference stage', 'regime': 'small_sparse'}},
                                  'retry_per_load': N(0.05, 'MEASURED', 'fixture')}},
                'guard_reference': {'ingress_burst': N(1.3, 'MEASURED', 'fixture'), 'ingress_quantum': N(0.15, 'MEASURED', 'fixture'),
                                    'spans_per_request': N(3.6, 'MEASURED', 'fixture'), 'startup_equiv_s': N(600.0, 'MEASURED', 'fixture'),
                                    'queue_depth': N(3.0, 'MEASURED', 'fixture')}},
            'safety': {'ceilings': {k: N(v, 'V1_REFERENCE', 'guard v4 class S') for k, v in cb.GUARD_V4_CEILINGS.items()}},
            'capacity': {}}


LEDGER = tempfile.mkdtemp(prefix='attempts-test-')          # tests write the attempt ledger to a temporary directory only


def fresh_ledger():
    """A fresh test-only ledger root: every fixture compile shares one subject (the example world profile x family), so independent
    tests each get their own ledger (D-STAT-3 pooling would otherwise refuse a measurement that omits another test's segments)."""
    return tempfile.mkdtemp(prefix='attempts-', dir=LEDGER)
RICH = T.World(ns_rps=60.0, tgt_rps=15.0, p0_ns=0.001, p0_t=0.001, slot_rps=30.0,
               queue={'rate': 2.0, 'handler_s': 0.01, 'conc': 1.0})


def build(fam, world=RICH, out_dir=None, extra_signals=(), **kw):
    wp, wm = i1_measurement(world)
    fr = requirements(fam, wp, extra_signals)
    kw.setdefault('test_ledger_root', fresh_ledger())
    return cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning(fam), FREEZE, DERIVED, signer='Test Operator',
                              identity={'campaign_id': 'CAMP-V2-TEST', 'cluster_uid': 'uid-test'}, out_dir=out_dir, **kw), (wp, wm, fr)


class TestNineFamilies(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.out = {}
        for fam in sp.FAMILIES:
            extra = [{'metric': 'slot_op_rate_ratio', 'role': 'mechanism', 'direction': 'increase', 'series': 'slot'}] if fam == 'F04' else ()
            cls.out[fam] = build(fam, extra_signals=extra)[0]

    def test_contract_or_quantified_refusal(self):
        for fam, r in sorted(self.out.items()):
            self.assertEqual(validate_any(r['derivation_input']), [], fam)
            if r['status'] == 'CONTRACT':
                self.assertEqual(ic.validate(r['contract']), [], fam)
                self.assertFalse(r['contract']['v1_reference']['governing'])
                self.assertNotIn(r['contract']['acceptance']['tolerances']['sha256'], ic.V1_RECORD_SHAS)
                self.assertNotIn('policy_adoption', r['contract'])   # Rule 4: no operator approval record is written
            else:
                ref = r['refusal']
                self.assertTrue(ref['refusals'], fam)
                if 'STATISTICAL_POWER' in ref['class']:
                    self.assertTrue(any(isinstance(x.get('power'), float) for x in ref['diagnostics']), fam)
        print('\n  ' + ', '.join('%s %s' % (f, r['status']) for f, r in sorted(self.out.items())))

    def test_most_families_contract(self):
        self.assertGreaterEqual(sum(1 for r in self.out.values() if r['status'] == 'CONTRACT'), 6, {f: r['status'] for f, r in self.out.items()})

    def test_f04_bounded_wait_measures(self):
        """F04 is judged on the adapter's E1-E3 / R1-R3 measures: 55P03 refusals and lock waits are compiled (H0/H1, threshold,
        power, n in the contract) and listed UNSUPPORTED for the Q01 record; the namespace consequence is in the Q01 record; the slot
        op-rate ratio is descriptive only."""
        r = self.out['F04']
        self.assertEqual(r['status'], 'CONTRACT', r.get('refusal'))
        unsup = {(u['metric'], u['role']) for u in r['acceptance']['unsupported']}
        for m in ('slot_lock_timeout_rate', 'slot_lock_wait_fraction'):
            self.assertIn((m, 'effect'), unsup)
            self.assertIn((m, 'recovery'), unsup)
        ids = {k['id']: k for k in r['contract']['acceptance']['checks']}
        for m in ('slot_lock_timeout_rate', 'slot_lock_wait_fraction', 'ns_non2xx_ratio_delta'):
            self.assertIn('effect.F04.%s' % m, ids)
            self.assertIn('recovery.F04.%s' % m, ids)
        self.assertNotIn('effect.F04.slot_op_rate_ratio', ids)
        self.assertEqual(ids['effect.F04.slot_lock_timeout_rate']['criterion']['unit'], 'per_s')
        fam = r['acceptance']['tolerances']['families']['F-PG-LOCK-CONTENTION']
        self.assertEqual([c['metric'] for c in fam['effect']], ['ns_non2xx_ratio_delta'])
        self.assertTrue(any('UNSUPPORTED' in c and 'slot_lock_timeout_rate' in c for c in r['contract']['conditions']))

    def test_measures_are_the_source(self):
        """The compiled checks are exactly the I2 measures[] (plus the stationarity / baseline clauses); each names its measure id."""
        for fam, r in self.out.items():
            ms = {(m['metric'], m['role']) for m in build(fam)[1][2]['measures']}
            got = {(c['metric'], 'effect' if c['group'] == 'effect' else 'recovery') for c in r['acceptance']['checks']
                   if c['id'].startswith(('effect.', 'recovery.'))}
            self.assertEqual(got, ms, fam)
            for c in r['acceptance']['checks']:
                if c['id'].startswith(('effect.', 'recovery.')):
                    self.assertTrue(c.get('measure_id'), (fam, c['id']))

    def test_f08_consume_rate_governs(self):
        r = self.out['F08']
        self.assertEqual(r['status'], 'CONTRACT')
        ids = {c['id']: c for c in r['acceptance']['checks']}
        ec = ids['effect.F08.slot_queue_consume_rate_ratio']
        self.assertEqual(ec['op'], '<=')
        self.assertEqual(ec['mde']['policy_entry']['baseline_quantity'], 'mechanism.nominal_effect.slot_queue_consume_rate_ratio')
        self.assertGreater(ec['nominal_effect'], 0)
        self.assertIn(('slot_queue_consume_rate_ratio', 'effect'), {(u['metric'], u['role']) for u in r['acceptance']['unsupported']})
        self.assertEqual(ids['recovery.F08.slot_queue_consume_rate_ratio']['op'], '>=')
        self.assertIn('effect.F08.slot_queue_depth_growth', ids)        # declared by the adapter, so judged

    def test_measure_without_policy_entry_infeasible(self):
        wp, wm = i1_measurement(RICH)
        fr = requirements('F07', wp)
        fr = common.stamp(dict({k: v for k, v in fr.items() if k != 'content_sha256'},
                               measures=fr['measures'] + [{'id': 'F07-MX', 'role': 'effect', 'metric': 'slot_queue_consume_rate_ratio',
                                                           'direction': 'decrease', 'window': 'effect', 'definition': 'x'}],
                               signals=fr['signals'] + [{'metric': 'slot_queue_consume_rate_ratio', 'role': 'effect',
                                                         'direction': 'decrease', 'series': 'queue'}],
                               mechanism=dict(fr['mechanism'], moves=dict(fr['mechanism']['moves'], slot_queue_consume_rate_ratio='decrease'))))
        r = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning('F07'), FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('minimum_effect.F07.slot_queue_consume_rate_ratio', json.dumps(r['refusal']))

    def test_measure_params_feed_the_mechanism(self):
        wp, wm = i1_measurement(RICH)
        fr = requirements('F04', wp, measure_params={'ns_non2xx_ratio_delta': {'update_share': 0.5}})
        mech = dict(fr['mechanism'], params={k: v for k, v in fr['mechanism']['params'].items() if k != 'update_share'})
        fr = common.stamp(dict({k: v for k, v in fr.items() if k != 'content_sha256'}, mechanism=mech))
        r = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning('F04'), FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'CONTRACT', r.get('refusal'))

    def test_f05_f09_boundary_relative_to_injection(self):
        """M-1 re-review: the F05 / F09 non-inferiority boundary is rho x the INJECTED slot-p95 shift (latency_ms, coverage), not a
        fraction of the slot p95."""
        for fam in ('F05', 'F09'):
            ec = [c for c in self.out[fam]['acceptance']['checks'] if c['id'] == 'effect.%s.slot_datastore_p95_delta_s' % fam][0]
            self.assertEqual(ec['mde']['policy_entry']['baseline_quantity'], 'mechanism.nominal_effect.slot_datastore_p95_delta_s')
            self.assertAlmostEqual(ec['mde']['h0_boundary'], 0.5 * MECH[fam]['latency_ms']['value'] / 1000.0)
            self.assertAlmostEqual(ec['mde']['value'], MECH[fam]['latency_ms']['value'] / 1000.0)

    def test_missing_policy_entry_is_infeasible(self):
        me = copy.deepcopy(POLICY['minimum_effect'])
        del me['F06']
        pol = common.stamp(dict({k: v for k, v in POLICY.items() if k != 'content_sha256'}, minimum_effect=me))
        wp, wm = i1_measurement(RICH)
        r = cli.build_contract(wp, wm, requirements('F06', wp), pol, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('F06', json.dumps(r['refusal']))

    def test_holm_rule_and_mde_units(self):
        for fam, r in self.out.items():
            if r['status'] != 'CONTRACT':
                continue
            for k in r['contract']['acceptance']['checks']:
                a = k['alpha_allocated']
                self.assertAlmostEqual(a['design_alpha'], a['family_alpha'] / a['m'])
                self.assertGreaterEqual(k['power']['at_mde'], k['power']['target'])

    def test_scientific_sha_stable_when_executor_attached(self):
        """A contract compiled with intent DRAFT stays DRAFT with an executor attached; the scientific_sha256 never moves."""
        from factory import attempts as at_
        root = fresh_ledger()
        c = build('F06', test_ledger_root=root)[0]['contract']
        self.assertEqual(c['status'], 'DRAFT')
        led = at_.AttemptLedger(test_root=root)
        c2 = cb.attach_executor(c, {'schema': 'odys.factory.v2.executor-config.v1', 'sha256': 'e' * 64}, POLICY, intent='DRAFT',
                                ledger=led)
        self.assertEqual(c2['scientific_sha256'], c['scientific_sha256'])
        self.assertEqual(c2['status'], 'DRAFT')
        self.assertTrue(cb.governance_problems(c, POLICY, ledger=led))
        self.assertEqual(at_.verify_contract_attempts(c, led), [])          # D-STAT-3: the contract's attempts verify
        self.assertTrue(at_.verify_contract_attempts(c, at_.AttemptLedger(test_root=tempfile.mkdtemp(prefix='attempts-alt-'))))
        self.assertEqual(c['provenance']['attempts']['ledger'], 'test')
        self.assertEqual(ic.validate(c2), [])

class TestFixtureWorldsValid(unittest.TestCase):
    def test_fixture_measurements_valid_under_iface_110(self):
        """Every I1 fixture these tests build passes iface.world.validate_profile / validate_measurement at rev 1.10 (1.7 window
        sums, +Inf vs requests within +-1, queue conservation)."""
        from factory.iface import world as iw
        tiny = T.World(ns_rps=0.3, tgt_rps=0.05, p0_ns=0.01, p0_t=0.01)
        for w in (RICH, tiny):
            for segs in (1, 3):
                wp, wm = i1_measurement(w, segments=segs)
                self.assertEqual(iw.validate_profile(wp), [])
                self.assertEqual(iw.validate_measurement(wm), [], (segs, iw.validate_measurement(wm)[:5]))


class TestBuildV2(unittest.TestCase):
    def test_acceptance_passthrough_refused(self):
        r, (wp, wm, fr) = build('F06')
        pl = planning('F06')
        pl['measured_inputs']['acceptance'] = {'q01': 'ddf3e512'}
        with self.assertRaises(cb.ContractError):
            cb.build_v2(None, wp, pl['steps'], pl['measured_inputs'], pl['safety'], r['acceptance'],
                        {'world_profile': wp, 'world_measurement': wm, 'fault_requirements': fr, 'derivation_input': r['derivation_input'],
                         'science_policy': POLICY}, 'x.json', 'c1')

    def test_refused_acceptance_gives_no_contract(self):
        tiny = T.World(ns_rps=0.3, tgt_rps=0.05, p0_ns=0.01, p0_t=0.01)
        r, _ = build('F06', world=tiny)
        self.assertEqual(r['status'], 'REFUSED')
        self.assertNotIn('contract', r)

    def test_measured_world_amplification_used(self):
        c = build('F06')[0]['contract']
        self.assertTrue(c['amplification']['peak_multiplier'] >= 1.2 - 1e-9)
        self.assertIn('measured on this world', json.dumps(c['provenance']) + json.dumps(c))

    def test_files_written_and_pinned(self):
        tmp = tempfile.mkdtemp()
        try:
            r, _ = build('F06', out_dir=os.path.join(tmp, 'o'))
            self.assertEqual(set(r['files']), {'DERIVATION-INPUT.json', 'ACCEPTANCE.json', 'Q01-TOLERANCES.json', 'CONTRACT.json'})
            self.assertEqual(r['files']['Q01-TOLERANCES.json'], r['contract']['acceptance']['tolerances']['sha256'])
            with self.assertRaises(FileExistsError):
                build('F06', out_dir=os.path.join(tmp, 'o'))
        finally:
            shutil.rmtree(tmp)

    def test_cli_entry_point(self):
        tmp = tempfile.mkdtemp()
        try:
            wp, wm = i1_measurement(RICH)
            fr = requirements('F06', wp)
            paths = {}
            for name, obj in (('wp', wp), ('wm', wm), ('fr', fr), ('pol', POLICY), ('b', BOUNDS), ('pl', planning('F06'))):
                paths[name] = os.path.join(tmp, name + '.json')
                with open(paths[name], 'w') as f:
                    json.dump(obj, f)
            p = subprocess.run([sys.executable, '-I', '-B', os.path.join(os.path.dirname(HERE), 'tools', 'contract_cli.py'), 'build',
                                '--world-profile', paths['wp'], '--measurement', paths['wm'], '--requirements', paths['fr'],
                                '--policy', paths['pol'], '--bounds', paths['b'], '--planning', paths['pl'], '--freeze-at', FREEZE,
                                '--derived-at', DERIVED, '--signer', 'Test Operator', '--campaign-id', 'C', '--cluster-uid', 'U',
                                '--out-dir', os.path.join(tmp, 'out'), '--test-ledger-root', os.path.join(tmp, 'attempts')],
                               capture_output=True, timeout=120)
            self.assertEqual(p.returncode, 0, p.stderr.decode()[-3000:])
            self.assertIn(b'CONTRACT fixture.F06.c1', p.stdout)
            self.assertTrue([n for n in os.listdir(os.path.join(tmp, 'attempts')) if n.endswith('.F06.jsonl')])
        finally:
            shutil.rmtree(tmp)

    def test_freezing_reads_no_policy_adoption(self):
        """Rule 4: no operator approval record gates the freeze. Intent FROZEN under the PROPOSED policy compiles; with an executor
        attached every remaining condition is a real check: the pinned policy sha, the measurement seal before the freeze, the
        D-STAT-4 Gate-A coverage and the production attempt ledger."""
        from factory import attempts as at_
        self.assertEqual(POLICY['status'], 'PROPOSED')
        wp, wm = i1_measurement(RICH, segments=3)               # D-STAT-4: >= 3 segments over >= 6 h, >= 1 h apart
        fr = requirements('F06', wp)
        froot = fresh_ledger()
        ex = {'schema': 'odys.factory.v2.executor-config.v1', 'content_sha256': 'e' * 64}
        r = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=froot,
                               intent='FROZEN', executor_config=ex)
        self.assertEqual(r['status'], 'CONTRACT', r.get('refusal'))
        c = r['contract']
        self.assertNotIn('ADOPTED', json.dumps(r['acceptance'].get('refusals') or []))
        self.assertEqual(ic.validate(c), [])
        # through a test ledger the contract stays DRAFT for that reason alone
        led = at_.AttemptLedger(test_root=froot)
        self.assertEqual(c['status'], 'DRAFT')
        why = cb.governance_problems(c, POLICY, ledger=led)
        self.assertEqual(len(why), 1, why)
        self.assertIn('production attempt ledger', why[0])
        # the real checks still refuse
        other = dict(POLICY, content_sha256='1' * 64)
        self.assertTrue(any('is not the pinned' in w for w in cb.governance_problems(c, other, ledger=led)))
        late = json.loads(json.dumps(c))
        late['measurement_seal']['sealed_at'] = late['freeze_at']
        self.assertTrue(any('measurement_seal.sealed_at' in w for w in cb.governance_problems(late, POLICY, ledger=led)))
        # D-STAT-4: one Gate-A segment never gives a FROZEN contract
        wp1, wm1 = i1_measurement(RICH)
        r1 = cli.build_contract(wp1, wm1, requirements('F06', wp1), POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T',
                                test_ledger_root=tempfile.mkdtemp(prefix='attempts-cov-'), intent='FROZEN')
        self.assertEqual(r1['status'], 'REFUSED')
        self.assertIn('D-STAT-4', json.dumps(r1['refusal']))

    def test_no_adopted_proposal_option(self):
        import inspect
        self.assertNotIn('adopted_proposal_sha256', inspect.signature(cli.build_contract).parameters)
        for fn in (cb.build_v2, cb.attach_executor, cb.governance_problems):
            self.assertNotIn('adopted_proposal_sha256', inspect.signature(fn).parameters, fn.__name__)
        with self.assertRaises(SystemExit) as e, contextlib.redirect_stderr(io.StringIO()):
            cli.main(['build', '--adopted-proposal-sha256', 'f' * 64])
        self.assertEqual(e.exception.code, 2)

    def test_contract_identity_has_no_host_path(self):
        """M-10: the same inputs built into two directories give the same scientific_sha256 (the tolerances path is relative)."""
        tmp = tempfile.mkdtemp()
        try:
            # separate fresh ledgers: the attempt number is part of the acceptance (it must be the same first attempt in both)
            a = build('F06', out_dir=os.path.join(tmp, 'a'), test_ledger_root=os.path.join(tmp, 'la'))[0]['contract']
            b = build('F06', out_dir=os.path.join(tmp, 'deeper', 'b'), test_ledger_root=os.path.join(tmp, 'lb'))[0]['contract']
            self.assertEqual(a['scientific_sha256'], b['scientific_sha256'])
            self.assertEqual(a['acceptance']['tolerances']['path'], 'Q01-TOLERANCES.json')
        finally:
            shutil.rmtree(tmp)

    def test_v1_values_off_the_veto_path(self):
        """M-5: a V1_REFERENCE planning number, or no amplification measured on this world, refuses the contract (INFEASIBLE);
        the envelope runs at the Gate-A load with the measured stress and no planning margin."""
        wp, wm = i1_measurement(RICH)
        fr = requirements('F06', wp)
        pl = planning('F06')
        pl['measured_inputs']['guard_reference']['ingress_quantum'] = N(0.15, 'V1_REFERENCE', 'lr_traffic_budget.py INGRESS_QUANTUM')
        r = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, pl, FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('V1_INPUT', json.dumps(r['refusal']))
        pl = planning('F06')
        pl['measured_inputs']['members']['a']['amplification'] = {'v1_rho': N(1.2, 'V1_REFERENCE', 'rho')}
        r = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, pl, FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        c = build('F06')[0]['contract']
        self.assertEqual(c['envelope']['world_plans_rps'], [1.5])
        self.assertEqual(c['provenance']['policy.planning_margin']['value'], 1.0)
        self.assertEqual(c['provenance']['policy.stress']['provenance'], 'MEASURED')

    def test_attempt_ledger(self):
        """M-8: every attempt (REFUSED included) is appended to the subject's hash-chained ledger; the acceptance records the prior
        attempts exactly as the ledger holds them (driver check verify_acceptance); a re-measurement that omits an earlier attempt's
        Gate-A segment is refused; a tampered ledger refuses every read."""
        from factory import attempts as at_
        root = tempfile.mkdtemp(prefix='attempts-')
        try:
            wp, wm = i1_measurement(RICH)
            fr = requirements('F06', wp)
            led = at_.AttemptLedger(test_root=root)
            subj = at_.subject_id(wp['content_sha256'], 'F06')            # D-STAT-3: the world-profile sha, not the world_id
            pl_bad = planning('F06')
            pl_bad['actuator_params'] = dict(pl_bad['actuator_params'], error_fraction=P(0.9))    # refused (M-4): same subject
            r0 = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, pl_bad, FREEZE, DERIVED, signer='T', test_ledger_root=root)
            self.assertEqual(r0['status'], 'REFUSED')
            r1 = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=root)
            self.assertEqual(r1['acceptance']['attempts']['this'], 2)                  # the REFUSED attempt counted
            self.assertEqual(led.entries(subj)[0]['status'], 'REFUSED')
            self.assertEqual(at_.verify_acceptance(r1['acceptance'], led, subj), [])
            r2 = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=root)
            self.assertEqual(r2['acceptance']['attempts']['this'], 3)
            self.assertTrue(at_.verify_acceptance(r1['acceptance'], led, subj) == [])
            bad = dict(r2['acceptance'], attempts=dict(r2['acceptance']['attempts'], prior=[]))
            self.assertTrue(at_.verify_acceptance(bad, led, subj))
            led.append(subj, 'e' * 64, 'REFUSED', ['earlier-gate-a'], '2026-11-05T11:50:00Z')
            r3 = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=root)
            self.assertEqual(r3['status'], 'REFUSED')
            self.assertIn('pooled', json.dumps(r3['refusal']))
            path = os.path.join(root, subj + '.jsonl')
            lines = open(path).read().splitlines()
            lines[0] = lines[0].replace('REFUSED', 'COMPILED')
            with open(path, 'w') as f:
                f.write('\n'.join(lines) + '\n')
            with self.assertRaises(at_.LedgerError):
                led.entries(subj)
        finally:
            shutil.rmtree(root)

    def test_gate_a_guards_in_the_iface_17_form(self):
        """I10 1.7 gate_a_departure / I4 1.7 guard + on_fail: every episode-vs-Gate-A guard is a baseline / stationarity guard that
        fails INCONCLUSIVE, criterion |D| <= z_crit (dimensionless), with the machine-readable gate_a_departure.v1 parameters."""
        from factory import acceptance as acc_
        c = build('F03')[0]['contract']
        self.assertEqual(validate_any(c), [])
        gs = [k for k in c['acceptance']['checks'] if k['id'].startswith('guard.gate_a.')]
        self.assertTrue(gs)
        for k in gs:
            self.assertEqual((k['metric'], k['guard'], k['on_fail'], k['criterion']['op'], k['criterion']['unit']),
                             ('gate_a_departure', True, 'INCONCLUSIVE', '<=', 'dimensionless'))
            self.assertEqual(k['role'], 'baseline')                         # D-STAT-2: pre-injection guards only
            self.assertIn(k['id'].split('.')[2], ('baseline', 'pre_injection'))
            head, *kv = k['tolerance_ref'].split(' ')
            self.assertEqual(head, 'gate_a_departure.v1')
            spec = dict(x.split('=', 1) for x in kv)
            a = float(spec['alpha'])
            self.assertAlmostEqual(k['criterion']['value'], acc_.z(1 - a / 2), places=8)
            self.assertAlmostEqual(float(spec['se']) ** 2 / (float(spec['V_window']) + float(spec['V_reference'])), 1.0, places=8)
            self.assertAlmostEqual(a, k['alpha_allocated']['design_alpha'], places=9)
            self.assertEqual(int(spec['base_windows']), k['n_required']['value'])
        self.assertTrue(all(not k.get('guard') for k in c['acceptance']['checks'] if not k['id'].startswith('guard.')))

    def test_assumption_and_measures_carrier(self):
        """Lead ruling: every contract records the Gate-A representativeness assumption (conditions + provenance.assumptions);
        Q-1 carrier: the I2 measures[] are copied verbatim to members.by_step.<m>.planning.measures for the V2 evaluator."""
        r, (wp, wm, fr) = build('F08')
        c = r['contract']
        self.assertIn(cb.GATE_A_ASSUMPTION, c['conditions'])
        self.assertEqual(c['provenance']['assumptions']['gate_a_representative'], cb.GATE_A_ASSUMPTION)
        step = list(c['members']['by_step'])[0]
        self.assertEqual(c['members']['by_step'][step]['planning']['measures'], fr['measures'])
        self.assertEqual(ic.validate(c), [])

    def test_i3_drops_i2_selectors_and_check_inputs_resolves_them(self):
        """iface 1.11: the I3 mechanism_params carry no evidence_key / evidence_ids (I3 PNum); the compiler reads them from the
        sha-pinned I2 record and refuses a selector that does not resolve in its segment."""
        wp, wm = i1_measurement(RICH)
        fr = requirements('F06', wp)
        seg_id = wm['segments'][0]['evidence_id']
        body = {k: v for k, v in fr.items() if k != 'content_sha256'}
        body['mechanism'] = dict(body['mechanism'], params=dict(body['mechanism']['params'], probe_rate=dict(
            value=1.0, provenance='MEASURED', source='fixture', at=MEASURED,
            evidence_id=seg_id, evidence_key='services["svc-missing"]')))
        fr2 = common.stamp(body)
        r = cli.build_contract(wp, wm, fr2, POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertNotIn('evidence_key', r['derivation_input']['mechanism_params']['probe_rate'])
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('does not resolve', json.dumps(r['refusal']))

    def test_library_needs_explicit_ledger_choice(self):
        """D-STAT-3: the library never defaults to the production attempt ledger: exactly one of production_ledger=True (the operator
        CLI; root fixed in code) or test_ledger_root (tests only); a test root under the production run directory is refused."""
        from factory import attempts as at_
        wp, wm = i1_measurement(RICH)
        with self.assertRaises(cb.ContractError):
            cli.build_contract(wp, wm, requirements('F06', wp), POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T')
        with self.assertRaises(cb.ContractError):
            cli.build_contract(wp, wm, requirements('F06', wp), POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T',
                               test_ledger_root=fresh_ledger(), production_ledger=True)
        with self.assertRaises(at_.LedgerError):
            at_.AttemptLedger(test_root=os.path.join(at_.DEFAULT_ROOT, 'x'))

    def test_planned_parameters_only(self):
        """M-4 residual: a DECLARED parameter feeding a minimum effect that is not the planned actuator parameter is refused; the
        contract records the planned parameters under members.by_step.<step>.planning.actuator_params."""
        wp, wm = i1_measurement(RICH)
        fr = requirements('F06', wp)
        pl = planning('F06')
        pl['actuator_params'] = dict(pl['actuator_params'], error_fraction=P(0.9))
        r = cli.build_contract(wp, wm, fr, POLICY, BOUNDS, pl, FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('planned actuator parameter', json.dumps(r['refusal']))
        c = build('F06')[0]['contract']
        self.assertEqual(c['members']['by_step']['a']['planning']['actuator_params']['error_fraction']['value'], 1.0)
        self.assertIn('compiler', c['provenance'])

    def test_rev12_measurement_only(self):
        """C-F09: a pure rev-1.2 measurement (slots / services) compiles F05 / F09; a legacy-only slot measurement is not read on the
        records path (the legacy keys serve only derive.py's V1 replay)."""
        for fam in ('F05', 'F09'):
            self.assertEqual(self.__class__.out_rev12(fam)['status'], 'CONTRACT')
        wp, wm = i1_measurement(RICH)
        seg = dict(wm['segments'][0])
        sl = seg.pop('slots')['svc-orders/slot-1']
        seg['slot'] = {'ops': sl['ops']}
        seg['latency'] = dict(seg['latency'], slot=sl['latency'])
        seg['histogram_bounds_s'] = dict(seg['histogram_bounds_s'], slot=sl['histogram_bounds_s'])
        wm2 = common.stamp(dict({k: v for k, v in wm.items() if k != 'content_sha256'}, segments=[seg]))
        r = cli.build_contract(wp, wm2, requirements('F05', wp), POLICY, BOUNDS, planning('F05'), FREEZE, DERIVED, signer='T',
                               test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('slot', json.dumps(r['refusal']).lower())

    @staticmethod
    def out_rev12(fam):
        return build(fam)[0]

    def test_post_freeze_measurement_refused(self):
        wp, wm = i1_measurement(RICH)
        wm2 = common.stamp(dict({k: v for k, v in wm.items() if k != 'content_sha256'}, measured_at='2026-11-05T12:30:00Z',
                                segments=[dict(wm['segments'][0], end='2026-11-05T12:20:00Z')]))
        fr = requirements('F06', wp)
        r = cli.build_contract(wp, wm2, fr, POLICY, BOUNDS, planning('F06'), FREEZE, DERIVED, signer='T', test_ledger_root=fresh_ledger())
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('POST_FREEZE_INPUT', json.dumps(r['refusal']))


class TestCompoundRequests(unittest.TestCase):
    """Compound Lead requests: judged_window_s powers a never-ALONE member; member power at the Holm level alpha / K."""
    STEPS = [{'step_id': 'a', 'family': 'F05', 'offset_s': 120.0, 'ttl_s': 240.0},
             {'step_id': 'b', 'family': 'F09', 'offset_s': 120.0, 'ttl_s': 240.0}]

    def _mi(self):
        import test_v2_contract_builder as tcb
        mi = tcb.inputs()
        for m in mi['members'].values():
            m['baseline']['op_sd_s'] = N(0.2, 'MEASURED', 't')
        return mi

    def test_never_alone_member_powered_over_judged_window(self):
        import test_v2_contract_builder as tcb
        r0 = tcb.build(self._mi(), steps=self.STEPS)
        self.assertEqual(r0['members']['a']['lam_floor'], 'inf')
        st = [dict(s, judged_window_s=240.0) for s in self.STEPS]
        r1 = tcb.build(self._mi(), steps=st)
        self.assertNotEqual(r1['members']['a']['lam_floor'], 'inf')
        self.assertEqual(r1['schedule']['windows']['members']['a']['judged_s'], 240.0)

    def test_holm_alpha_over_k(self):
        import test_v2_contract_builder as tcb
        st = [dict(s, judged_window_s=240.0) for s in self.STEPS]
        r1 = tcb.build(self._mi(), steps=st, policy={'effect_test': 'significance'})
        r2 = tcb.build(self._mi(), steps=st, policy={'effect_test': 'significance', 'alpha_allocation': 'holm'})
        n1 = r1['members']['a']['power_requirements']['effect_test']['n_significance']
        n2 = r2['members']['a']['power_requirements']['effect_test']['n_significance']
        self.assertGreater(n2, n1)                                # alpha / 2 needs more samples than alpha
        self.assertEqual(r2['power']['alpha_allocation'], {'rule': 'holm', 'K': 2, 'design_alpha': 0.025})
        self.assertNotIn('alpha_allocation', r1['power'])        # absent: the v1 record is byte-unchanged


class TestGoRoundTrip(unittest.TestCase):
    def test_release_v2_q01_accepts_all_nine(self):
        """Every compiled tolerances record (v2, v3 anchored recovery, v3 queue drain) passes the release quiescence-eval LoadTolerances /
        Validate (exit 0 = a verdict printed; 2 = refused record). Skipped when no release binary is present."""
        binp = next((p for p in (os.path.expanduser('~/day9-ops/factory-v2/release/%s/out-a/bin/quiescence-eval' % r)
                                 for r in ('938618dea665', '2244f550623d')) if os.access(p, os.X_OK)), None)
        if binp is None:
            self.skipTest('no release quiescence-eval binary')
        tmp = tempfile.mkdtemp()
        try:
            for fam in sp.FAMILIES:
                r, _ = build(fam, out_dir=os.path.join(tmp, fam))
                if r['status'] != 'CONTRACT' or any(u['role'] == 'record' for u in r['acceptance']['unsupported']):
                    continue          # no Q01-supported effect measure: the record is listed UNSUPPORTED (shape), not admissible
                path = os.path.join(tmp, fam, 'Q01-TOLERANCES.json')
                act = list(r['acceptance']['tolerances']['families'])[0]
                p = subprocess.run([binp, '-stage-dir', os.path.join(tmp, fam), '-gate-a-end', '2026-11-05T10:00:00Z', '-episode-id', 'ep-x',
                                    '-seed', '1', '-actuator', act, '-target-service', 'svc-1', '-campaign-id', 'CAMP-V2-TEST',
                                    '-cluster-uid', 'uid-test', '-tolerances', path], capture_output=True, timeout=60)
                self.assertEqual(p.returncode, 0, (fam, p.stderr.decode()[-2000:]))
        finally:
            shutil.rmtree(tmp)


if __name__ == '__main__':
    try:
        unittest.main()
    finally:
        shutil.rmtree(LEDGER, ignore_errors=True)
