"""F04 (F-PG-LOCK-CONTENTION) family tests (C-F04, round 3): I2 rev 1.2 records on the r3 shared I1 fixture worlds under the
family-owned fixture policy (fixtures/families/f04/science-policy.json) and without a policy; update_share measured from
slots[*].ops_by_kind (I1 1.5; executions / ops fallback); the derived expected_slot_op_rate_ratio / expected_error_fraction; the
lock-wait bound (iface.metrics.lock_wait_bound_s, I10 1.5); the planner recommendation consumed by world_planner.
replan_lock_timeouts; the POLICY refusal class (I2 1.4); the hold at authorization; no V1 constant. Offline, stdlib only,
deterministic.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests -p 'test_f04.py'
"""
import copy
import json
import math
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, os.path.join(OPS_FACTORY, 'v2', 'smoke'))
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from v2 import common, world_planner  # noqa: E402
from v2.families import f04, registry  # noqa: E402
from v2.iface import _v, derivation, fault, metrics, world as iw  # noqa: E402

AD = registry.get('F04')
FIXTURES = os.path.join(os.path.dirname(HERE), 'fixtures', 'families', 'f04')


def _load(name):
    with open(os.path.join(FIXTURES, name)) as fh:
        return json.load(fh)


VAR, EXP = _load('variants.json'), _load('expected.json')
POLICY = _load('science-policy.json')['policy']      # TEST FIXTURE (family-owned; never A's default_policy content)
V1_ACCEPTANCE = (0.765, 0.22)          # the V1 F04 effect rows (C12 Q01 v2 / C13 Q01 v3): never an acceptance value here
MDE_PARAMS = ('update_share', 'expected_slot_op_rate_ratio', 'expected_error_fraction', 'lock_timeout_ms', 'lock_wait_bound_s')


def world(name):
    return W.world_profile(name), W.world_measurement(name), W.world_overrides(name)


def policy(power=None, entries=None):
    """The fixture policy, optionally with another power or only the named minimum_effect.F04 entries (re-stamped copy)."""
    p = copy.deepcopy({k: v for k, v in POLICY.items() if k != 'content_sha256'})
    if power is not None:
        p['power'] = power
    if entries is not None:
        me = {k: v for k, v in p['minimum_effect']['F04'].items() if k in entries}
        p['minimum_effect'] = {'F04': me} if me else {'F02': {k: dict(e, declared_at=p['declared_at']) for k, e in
                                                              derivation.example_policy()['minimum_effect']['F02'].items()}}
    p = common.stamp(p)
    assert derivation.validate_policy(p) == [], derivation.validate_policy(p)
    return p


def _restamp_segment(m, seg):
    m = {k: v for k, v in m.items() if k != 'content_sha256'}
    seg.pop('sha256', None)
    seg['sha256'] = common.sha256_obj(seg['files_read']) if seg.get('files_read') else common.sha256_obj(seg)
    m['segments'] = [seg] + m['segments'][1:]
    out = common.stamp(m)
    assert iw.validate_measurement(out) == [], iw.validate_measurement(out)
    return out


def _repoint(wp, m):
    wp = common.stamp({k: v for k, v in wp.items() if k != 'content_sha256'})
    m = {k: v for k, v in m.items() if k != 'content_sha256'}
    m['world_profile'] = {'schema': wp['schema'], 'sha256': wp['content_sha256']}
    return wp, common.stamp(m)


def edit_slot(name, key, fn):
    """The measurement of `name` with segment.slots[key] replaced by fn(copy)."""
    m = copy.deepcopy(W.world_measurement(name))
    seg = m['segments'][0]
    seg['slots'][key] = fn(seg['slots'][key])
    return _restamp_segment(m, seg)


def relayout(ss, layout):
    tot = ss['latency']['+Inf']
    return dict(ss, histogram_bounds_s=list(layout),
                latency=dict({repr(b): (tot if b >= 0.025 else int(tot * b / 0.025)) for b in layout}, **{'+Inf': tot}))


def replanned(name, ms):
    """The world re-planned with lock_timeout_ms `ms` on every PostgreSQL datastore (overrides and the profile mirror agree)."""
    wp, m, ov = world(name)
    wp = copy.deepcopy(wp)
    for d in wp.get('datastores') or []:
        if d['technology'] == 'db.postgres':
            d['lock_timeout_ms'] = ms
    wp, m = _repoint(wp, m)
    ov = copy.deepcopy(ov) or {'schema': 'arena.worldgen.world-overrides.v1'}
    ov['lock_timeouts'] = [{'datastore': d['name'], 'lock_timeout_ms': ms} for d in wp.get('datastores') or [] if d['technology'] == 'db.postgres']
    return wp, m, ov


def gates(test, rec):
    test.assertEqual(AD.i2_problems(rec), [])
    test.assertEqual(fault.validate(rec), [])
    if rec['status'] == 'REFUSED':
        test.assertTrue(rec['refusal']['numbers'], rec['refusal'])


def numbers_in(o):
    if isinstance(o, bool):
        return
    if isinstance(o, (int, float)):
        yield o
    elif isinstance(o, dict):
        for v in o.values():
            yield from numbers_in(v)
    elif isinstance(o, list):
        for v in o:
            yield from numbers_in(v)


def front_door_w_ms(m):
    """Independent: the upper bound (ms) of the highest non-empty front-door bucket of the healthy segment (cumulative le map)."""
    seg = m['segments'][0]
    lat, bounds = seg['latency']['target'], seg['histogram_bounds_s']['target']
    cum = [lat.get(repr(b), lat.get(str(b))) for b in bounds]
    top = max(i for i, c in enumerate(cum) if c is not None and c > (cum[i - 1] if i and cum[i - 1] is not None else 0))
    assert lat['+Inf'] == cum[-1], 'front-door observations above the last bound'
    return bounds[top] * 1000.0


def slow_target(seg, k):
    """seg with k front-door observations moved from their buckets <= 0.5 s into the (0.5, 1.0] s bucket, inside the windows
    (cumulative le maps, I1 1.2): each window keeps +Inf = its requests, and the segment map is rebuilt as the bucket-wise sum of the
    windows (iface 1.7: exact margins both ways)."""
    keys = sorted((x for x in seg['latency']['target'] if x != '+Inf'), key=float)
    les = keys + ['+Inf']
    wins = seg['latency_windows']['target']
    moved = 0
    for w in wins:
        while moved < k:
            # per-bucket counts of this window, then move one observation from its highest non-empty bucket <= 0.5 s
            cum = [w.get(x, 0) for x in les]
            per = [cum[0]] + [b - a for a, b in zip(cum, cum[1:])]
            src = [i for i, x in enumerate(keys) if float(x) <= 0.5 and per[i] > 0]
            if not src:
                break
            dst = keys.index([x for x in keys if float(x) == 1.0][0])
            per[src[-1]] -= 1
            per[dst] += 1
            run, out = 0, {}
            for x, c in zip(les, per):
                run += c
                out[x] = run
            w.clear()
            w.update(out)
            moved += 1
    assert moved == k
    seg['latency']['target'] = {x: sum(w.get(x, 0) for w in wins) for x in les}
    return seg


def check_requirements(test, rec, wp, m):
    """Invariants of a REQUIREMENTS record against its own parameters and the fixture (LEAD anti-churn rule: no pinned series value).
      - lock_timeout_ms inside its own contract_bounds; lo = the mechanism constant 251 (DefBuckets bound 0.25 s); hi <= the
        deadline bound min over edges p -> user of ceil(timeout - hop - W) - 1 (W: the highest non-empty front-door bucket);
      - update_share = the lower end (U - s) / (O + s O / U) recomputed from ops_by_kind, inside its ci, below U / O;
      - expected_error_fraction = min(1, update_share x O / X) (X = the users' requests);
      - hold_ms >= Tl + 4 x the max scrape gap (onset Tl + g, window >= 2 g, + g) and <= the actuator bound."""
    p = rec['mechanism']['params']
    tl = p['lock_timeout_ms']['value']
    b = rec['contract_bounds']['lock_timeout_ms']
    test.assertTrue(b['lo'] <= tl <= b['hi'], (tl, b))
    seg = m['segments'][0]
    ds = rec['target_eligibility']['eligible'][0]['slot']
    users = sorted(t['service'] for t in rec['target_eligibility']['eligible'] if t['slot'] == ds)
    W = front_door_w_ms(m)
    if 0.25 in seg['slots']['%s/%s' % (users[0], ds)]['histogram_bounds_s']:
        test.assertEqual(b['lo'], 251)
    dl = [int(math.ceil((e.get('timeout_ms') or 1000) - 2 - W)) - 1 for e in wp['dependency_graph']['edges']
          if e['kind'] == 'sync_http' and e['to'] in users]
    test.assertLessEqual(b['hi'], min(dl + [999]))
    U = sum(sum(seg['slots']['%s/%s' % (u, ds)]['ops_by_kind']['update']) for u in users)
    O = sum(sum(seg['slots']['%s/%s' % (u, ds)]['ops']) for u in users)
    X = sum(sum(seg['services'][u]['requests']) for u in users)
    dur = _v.ts_epoch(seg['end']) - _v.ts_epoch(seg['start'])
    sk = sum(2 * int(math.ceil(sum(seg['slots']['%s/%s' % (u, ds)]['ops_by_kind']['update']) / dur * W / 1000.0)) + 2 for u in users)
    us = p['update_share']
    test.assertAlmostEqual(us['value'], round(min(1.0, (U - sk) / float(O + int(math.ceil(sk * O / float(U))))), 6), places=6)
    test.assertTrue(us['ci'][0] == us['value'] < U / float(O) < us['ci'][1], (us, U, O))
    test.assertAlmostEqual(p['expected_error_fraction']['value'], round(min(1.0, us['value'] * O / float(X)), 6), places=6)
    g = max(list(seg['scrape']['gaps_s']) + [wp['telemetry_cadence']['scrape_interval_s'], wp['telemetry_cadence']['export_step_s']])
    test.assertTrue(tl + 4000 * g <= p['hold_ms']['value'] <= f04.HOLD_MS_MAX, (tl, g, p['hold_ms']['value']))


def summary(rec):
    return {'status': rec['status'], 'refusal_class': (rec['refusal'] or {}).get('class')}   # statuses only (anti-churn)


class TestSharedWorlds(unittest.TestCase):
    """The r3 shared fixtures (per-user slot ops + histograms + ops_by_kind; edges with retries): the I2 result per world under the
    fixture policy and without a policy."""

    @classmethod
    def setUpClass(cls):
        cls.R = {n: {'policy': AD.requirements(*world(n), policy=POLICY), 'no_policy': AD.requirements(*world(n))} for n in W.NAMES}

    def test_golden(self):
        got = {n: {k: summary(r) for k, r in sorted(self.R[n].items())} for n in W.NAMES}
        for n in W.NAMES:
            for r in self.R[n].values():
                gates(self, r)
                self.assertEqual(r['produced_at'], W.world_profile(n)['produced_at'])
                self.assertEqual([h['id'] for h in r['holds']], ['F04-EFFECT-STANDARD-ADOPTION'])
                if r['refusal']:
                    self.assertTrue(all(h['id'] not in r['refusal']['reason'] for h in AD.holds))
                else:
                    check_requirements(self, r, W.world_profile(n), W.world_measurement(n))
        self.assertEqual(got, EXP['shared'])

    def test_pure_and_deterministic(self):
        for n in W.NAMES:
            a, b = AD.requirements(*world(n), policy=POLICY), AD.requirements(*world(n), policy=POLICY)
            self.assertEqual(a['content_sha256'], b['content_sha256'])
            self.assertTrue(common.verify_stamp(a))

    def test_measures_are_the_interface_and_in_i10(self):
        r = self.R['small']['policy']
        self.assertFalse(hasattr(AD, 'measures'))          # the provisional measures() format is retired
        ms = r['measures']
        self.assertEqual([m['id'] for m in ms], ['F04-E1', 'F04-R1', 'F04-E2', 'F04-R2', 'F04-E3', 'F04-R3'])
        cat = metrics.names()
        for m in ms:
            self.assertIn(m['metric'], cat)
            self.assertEqual(m['window'], m['role'])
            self.assertEqual(m['direction'], 'increase' if m['role'] == 'effect' else 'decrease')
        self.assertEqual(sorted({m['metric'] for m in ms}), ['ns_non2xx_ratio_delta', 'slot_lock_timeout_rate', 'slot_lock_wait_fraction'])
        for s in r['signals']:
            self.assertIn(s['metric'], cat)
        self.assertNotIn('slot_op_rate_ratio', r['mechanism']['moves'])
        self.assertEqual({x['class'] for x in r['safety_screens']}, {'SAFETY_CEILING', 'ADMISSION', 'QUIESCENCE', 'AUTHORIZATION'})

    def test_mechanism_params_are_dated_measured_and_never_v1(self):
        for n in W.NAMES:
            m = W.world_measurement(n)
            seal = _v.ts_epoch(m['stage']['sealed_at'])
            ev = m['segments'][0]['evidence_id']
            for r in [self.R[n]['policy'], self.R[n]['no_policy'], AD.requirements(*replanned(n, 300), policy=POLICY)]:
                for k, p in r['mechanism']['params'].items():
                    self.assertNotEqual(p['provenance'], 'V1_REFERENCE', (n, k))
                    self.assertLessEqual(_v.ts_epoch(p['at']), seal, (n, k))
                    self.assertFalse([w for w in f04.OUTCOME_WORDS if w in p['source'].upper()], (n, k, p['source']))
                    if p['provenance'] == 'MEASURED' or k in MDE_PARAMS:
                        self.assertEqual(p.get('evidence_id'), ev, (n, k))
                if r['status'] == 'REQUIREMENTS':
                    self.assertTrue(set(MDE_PARAMS) <= set(r['mechanism']['params']), n)
                    self.assertEqual(r['mechanism']['params']['update_share']['provenance'], 'MEASURED')
                    for k in ('update_share', 'expected_slot_op_rate_ratio', 'expected_error_fraction', 'lock_wait_bound_s'):
                        self.assertIn(k, r['derivation']['formula'])

    def test_large_and_unseen_replan_through_world_planner(self):
        """large / unseen: the planned 500 / 400 ms lie outside the derived window, which lies inside (250, 1000). The refusal carries
        contract_bounds and '<ds>.recommended_ms / lo_ms / hi_ms'; world_planner.replan_lock_timeouts takes them, and the re-planned
        world is REQUIREMENTS (large on ds-pg-0; ds-pg-1 stays STATISTICAL_POWER)."""
        for n, planned in (('large', 500), ('unseen', 400)):
            r = self.R[n]['policy']
            self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'MECHANISM'))
            self.assertIn('planned lock_timeout_ms %d' % planned, r['refusal']['reason'])
            for k, b in r['contract_bounds'].items():
                self.assertTrue(k.startswith('lock_timeout_ms'))
                self.assertTrue(f04.OVERRIDE_LO_MS < b['lo'] <= b['hi'] < f04.OVERRIDE_HI_MS, b)
                self.assertFalse(b['lo'] <= planned <= b['hi'])
                self.assertIn('PLANNING', b['detail'])
            rec = EXP['replanned'][n]
            nums = r['refusal']['numbers']
            recd = {}
            for ds, ok in rec['replanned_ok'].items():
                self.assertEqual(nums['%s.replanned_ok' % ds], ok, (n, ds))
                lo, hi, ms = nums['%s.lo_ms' % ds], nums['%s.hi_ms' % ds], nums['%s.recommended_ms' % ds]
                self.assertTrue(lo <= ms <= hi and not lo <= planned <= hi, (n, ds, lo, ms, hi))   # record <-> its own numbers
                recd[ds] = ms
            ov, changes, refusals = world_planner.replan_lock_timeouts(W.world_overrides(n), r)
            self.assertEqual(refusals, [])
            self.assertEqual(sorted((c['datastore'], c['to_ms']) for c in changes), sorted(recd.items()))
            set_ms = min(ms for ds, ms in recd.items() if rec['replanned_ok'][ds])
            args = replanned(n, set_ms)
            rp = AD.requirements(*args, policy=POLICY)
            gates(self, rp)
            self.assertEqual(summary(rp), rec['result'])
            check_requirements(self, rp, args[0], args[1])
            p = rp['mechanism']['params']['lock_timeout_ms']
            self.assertEqual((p['value'], p['provenance']), (set_ms, 'DECLARED'))

    def test_profile_and_overrides_disagree_is_mechanism(self):
        wp, m, _ = world('unseen')
        r = AD.requirements(wp, m, {'schema': 'arena.worldgen.world-overrides.v1', 'lock_timeouts': [{'datastore': 'pg-main', 'lock_timeout_ms': 300}]})
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'MECHANISM')
        self.assertIn('not one value', r['refusal']['reason'])


class TestOpMix(unittest.TestCase):
    KEY = 'svc-001/ds-pg-0'

    def test_update_share_is_measured_from_ops_by_kind(self):
        wp, m, _ = world('small')
        ss = m['segments'][0]['slots'][self.KEY]
        U, O = sum(ss['ops_by_kind']['update']), sum(ss['ops'])
        r = AD.requirements(wp, m, None, policy=POLICY)
        u = r['mechanism']['params']['update_share']
        self.assertLess(u['value'], U / float(O))                 # the pessimistic (lower) end of the edge-skew interval
        self.assertLess(u['ci'][0], U / float(O))
        self.assertLess(U / float(O), u['ci'][1])
        self.assertIn('ops_by_kind.update %d' % U, u['source'])
        self.assertNotEqual(u['value'], 0.5)                      # never the template constant

    def test_without_ops_by_kind_the_executions_formula_is_the_fallback(self):
        wp, _, _ = world('small')
        m = edit_slot('small', self.KEY, lambda ss: {k: v for k, v in ss.items() if k != 'ops_by_kind'})
        r = AD.requirements(wp, m, None, policy=POLICY)
        gates(self, r)
        self.assertEqual(r['status'], 'REQUIREMENTS')
        self.assertIn('1 update/execution x X / O', r['mechanism']['params']['update_share']['source'])
        # fallback with fewer ops than executions (the round-2 shared-fixture artefact): MECHANISM with the numbers
        m2 = edit_slot('small', self.KEY, lambda ss: dict({k: v for k, v in ss.items() if k != 'ops_by_kind'}, ops=[x // 5 for x in ss['ops']],
                                                         timeouts=[0] * len(ss['ops'])))
        r2 = AD.requirements(wp, m2, None, policy=POLICY)
        gates(self, r2)
        self.assertEqual(r2['refusal']['class'], 'MECHANISM')
        self.assertIn('exceed', r2['refusal']['reason'])

    def test_no_update_is_mechanism(self):
        wp, _, _ = world('small')
        m = edit_slot('small', self.KEY, lambda ss: dict(ss, ops_by_kind={'query': list(ss['ops']), 'update': [0] * len(ss['ops'])}))
        r = AD.requirements(wp, m, None, policy=POLICY)
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'MECHANISM')
        self.assertEqual(r['refusal']['numbers']['ds-pg-0.updates'], 0)

    def test_a_three_op_mix_is_measured_not_templated(self):
        """3 ops per execution (2 queries, 1 update): measured ~1/3. On the worldgen fixture the op list (1/2) is only a diagnostic."""
        wp, _, _ = world('small')

        def three(ss):
            upd = list(ss['ops_by_kind']['update'])
            return dict(ss, ops=[3 * x for x in upd], ops_by_kind={'query': [2 * x for x in upd], 'update': upd},
                        latency={le: (v * 3 * sum(upd) // ss['latency']['+Inf']) for le, v in ss['latency'].items()})
        r = AD.requirements(wp, edit_slot('small', self.KEY, three), None, policy=POLICY)
        gates(self, r)
        self.assertEqual(r['status'], 'REQUIREMENTS')
        u = r['mechanism']['params']['update_share']
        self.assertTrue(0.32 < u['value'] < 1 / 3.0, u)
        self.assertIn('worldgen op list share 0.5000 OUTSIDE the measured interval', u['source'])

    def test_missing_ops_by_kind_and_requests_is_telemetry(self):
        wp, _, _ = world('small')
        m = copy.deepcopy(W.world_measurement('small'))
        seg = m['segments'][0]
        del seg['services']['svc-001']
        seg['slots'][self.KEY].pop('ops_by_kind')
        r = AD.requirements(wp, _restamp_segment(m, seg), None)
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertEqual(r['refusal']['numbers']['ds-pg-0.users_without_requests'], 1)


class TestDerivedParameters(unittest.TestCase):
    def test_expected_ratio_and_error_fraction_follow_retries_and_op_mix(self):
        """small: edge svc-000 -> svc-001 declares retries 0 (r3): ratio 1. With retries 3 it is 4 and the pool bound tightens. The
        error fraction is the share of executions that issue an update (ops_by_kind), each refused at Tl."""
        wp, m, _ = world('small')
        r = AD.requirements(wp, m, None)
        p0 = r['mechanism']['params']
        edge = [e for e in wp['dependency_graph']['edges'] if (e['from'], e['to']) == ('svc-000', 'svc-001')][0]
        self.assertEqual(p0['expected_slot_op_rate_ratio']['value'], 1.0 + edge['retries']['value'])   # 1 + sum r_e (structural)
        check_requirements(self, r, wp, m)
        wr = copy.deepcopy(wp)
        for e in wr['dependency_graph']['edges']:
            if (e['from'], e['to']) == ('svc-000', 'svc-001'):
                e['retries'] = dict(e['retries'], value=3)
        wr, mr = _repoint(wr, m)
        self.assertEqual(iw.validate_profile(wr), [])
        r2 = AD.requirements(wr, mr, None)
        gates(self, r2)
        self.assertEqual(summary(r2), EXP['retries_3'])
        check_requirements(self, r2, wr, mr)
        self.assertEqual(r2['mechanism']['params']['expected_slot_op_rate_ratio']['value'], 4.0)
        self.assertLessEqual(r2['mechanism']['params']['lock_timeout_ms']['value'], p0['lock_timeout_ms']['value'])   # monotone
        D0 = AD.detail(wp, m, None)['datastores']['ds-pg-0']['lock_timeout']
        D2 = AD.detail(wr, mr, None)['datastores']['ds-pg-0']['lock_timeout']
        self.assertLess(D2['bounds']['pool_ms'], D0['bounds']['pool_ms'])

    def test_slow_world_is_mechanism(self):
        """A world whose healthy front-door latency reaches the (0.5, 1.0] s bucket leaves no Tl above 250 ms for H2."""
        wp, m0, _ = world('small')
        m = copy.deepcopy(m0)
        seg = m['segments'][0]
        r = AD.requirements(wp, _restamp_segment(m, slow_target(seg, 3)))
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'MECHANISM')
        t = [e['timeout_ms'] for e in wp['dependency_graph']['edges'] if (e['from'], e['to']) == ('svc-000', 'svc-001')][0]
        self.assertEqual(r['refusal']['numbers']['ds-pg-0.deadline_ms'], int(math.ceil(t - 2 - 1000.0)) - 1)   # W = the 1.0 s bucket


class TestLockBucket(unittest.TestCase):
    KEY = 'svc-001/ds-pg-0'

    def test_default_buckets_count_exactly_at_the_i10_bound(self):
        D = AD.detail(*world('small'), policy=POLICY)
        b = D['datastores']['ds-pg-0']['lock_bucket']
        self.assertEqual((b['bound_s'], b['exact_i10_bound'], b['bucket_below_s'], b['bucket_above_s']), (0.25, True, [0.1, 0.25], [0.25, 0.5]))
        self.assertEqual(b['bound_s'], metrics.lock_wait_bound_s(b['bounds_s']))

    def test_a_planned_log_layout_uses_the_i10_bound(self):
        wp, _, _ = world('small')
        r = AD.requirements(wp, edit_slot('small', self.KEY, lambda ss: relayout(ss, VAR['log_layout_bounds_s'])), None, policy=POLICY)
        gates(self, r)
        self.assertEqual(r['status'], 'REQUIREMENTS')
        p = r['mechanism']['params']
        self.assertEqual(p['lock_wait_bound_s']['value'], metrics.lock_wait_bound_s(VAR['log_layout_bounds_s']))
        self.assertEqual(p['lock_wait_bound_s']['value'], 0.25033)
        self.assertIn('metrics.lock_wait_bound_s', p['lock_wait_bound_s']['source'])
        self.assertGreater(p['lock_timeout_ms']['value'], 250.33)
        self.assertEqual([x['params']['lock_wait_bound_s'] for x in r['measures'] if 'lock_wait_bound_s' in x['params']], [0.25033] * 4)

    def test_no_bound_in_the_lock_range_is_unresolvable(self):
        wp, _, _ = world('small')
        r = AD.requirements(wp, edit_slot('small', self.KEY, lambda ss: relayout(ss, VAR['coarse_layout_bounds_s'])), None, policy=POLICY)
        gates(self, r)
        self.assertIsNone(metrics.lock_wait_bound_s(VAR['coarse_layout_bounds_s']))
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertIn('not separable', r['refusal']['reason'])
        self.assertEqual(r['refusal']['numbers']['ds-pg-0.first_bound_at_or_above_threshold_s'], 1.0)


class TestPolicyKwarg(unittest.TestCase):
    def test_the_fixture_policy_governs_alpha_and_power(self):
        a = AD.detail(*world('small'), policy=POLICY)
        b = AD.detail(*world('small'), policy=policy(power=0.95))
        self.assertEqual((a['policy']['alpha_fw'], a['policy']['power'], b['policy']['power']), (0.05, 0.8, 0.95))
        ca = {c['id']: c for c in a['datastores']['ds-pg-0']['checks']}
        cb = {c['id']: c for c in b['datastores']['ds-pg-0']['checks']}
        self.assertEqual(ca['F04-E3']['alpha_check'], 0.05 / f04.CHECK_COUNT)
        self.assertGreater(cb['F04-E3']['sufficiency']['n_required'], ca['F04-E3']['sufficiency']['n_required'])
        for c in ca.values():
            self.assertGreaterEqual(c['sufficiency']['power_at_mde'], 0.8)
            self.assertLess(c['sufficiency']['p0_hi'], c['sufficiency']['p1'])
        r = AD.requirements(*world('small'), policy=POLICY)        # the hook accepts an I3 policy
        gates(self, r)
        self.assertIn({'schema': derivation.POLICY_SCHEMA, 'sha256': POLICY['content_sha256']}, r['derivation']['inputs'])

    def test_no_policy_names_the_missing_entries(self):
        D = AD.detail(*world('small'))
        d = D['datastores']['ds-pg-0']
        self.assertEqual(d['error_control']['sufficiency'], 'POLICY_MISSING')
        for c in d['checks']:
            self.assertTrue(c['sufficiency'].startswith('POLICY_MISSING: '))
            self.assertIsNone(c['mde'])
        r = AD.requirements(*world('small'))
        gates(self, r)
        self.assertEqual(r['status'], 'REQUIREMENTS')
        self.assertTrue(any('missing policy entries' in x and 'science-policy.v1' in x for x in r['notes']))

    def test_an_incomplete_or_invalid_policy_is_a_policy_refusal(self):
        for pol, want in ((policy(entries=()), 'minimum_effect.F04.slot_lock_timeout_rate'),
                          (policy(entries=('ns_non2xx_ratio_delta',)), 'minimum_effect.F04.slot_lock_wait_fraction'),
                          ({'alpha_fw': 0.05, 'power': 0.8}, 'a valid science-policy.v1')):
            r = AD.requirements(*world('small'), policy=pol)
            gates(self, r)
            self.assertEqual(r['refusal']['class'], 'POLICY')
            self.assertIn(want, r['refusal']['reason'])
            self.assertNotIn('STATISTICAL_POWER', r['refusal']['reason'])

    def test_the_hook_runs_against_a_default_policy(self):
        """Lead ruling (round 3): the only test against A's default_policy(); it asserts the I2 gate and nothing about the numbers."""
        from v2 import science_policy
        r = AD.requirements(*world('small'), policy=science_policy.default_policy())
        self.assertEqual(AD.i2_problems(r), [])


class TestRefusals(unittest.TestCase):
    def test_no_measurement_is_telemetry(self):
        r = AD.requirements(W.world_profile('small'))
        gates(self, r)
        self.assertEqual((r['status'], r['refusal']['class']), ('REFUSED', 'TELEMETRY'))
        self.assertEqual(r['refusal']['numbers'], {'segments': 0})

    def test_measurement_of_another_world_is_telemetry(self):
        r = AD.requirements(W.world_profile('small'), W.world_measurement('unseen'))
        gates(self, r)                                   # base guarantee: a refusal always carries numbers (UNQUANTIFIED_REFUSAL)
        self.assertEqual(r['refusal']['class'], 'TELEMETRY')
        self.assertIn('not of this world profile', r['refusal']['reason'])
        n = r['refusal']['numbers']
        self.assertEqual((n['matching_profile_refs'], n['required_matching_profile_refs']), (0, 1))
        self.assertEqual(n['measurement_profile_sha256'], W.world_measurement('unseen')['world_profile']['sha256'])
        self.assertEqual(n['profile_sha256'], W.world_profile('small')['content_sha256'])
        self.assertNotEqual(n['measurement_profile_sha256'], n['profile_sha256'])

    def test_a_cyclic_sync_graph_is_a_quantified_topology_refusal(self):
        wp = copy.deepcopy(W.world_profile('small'))
        e = dict([x for x in wp['dependency_graph']['edges'] if (x['from'], x['to']) == ('svc-000', 'svc-001')][0], **{'from': 'svc-001', 'to': 'svc-000'})
        wp['dependency_graph']['edges'].append(e)
        r = AD.requirements(*_repoint(wp, W.world_measurement('small')))
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'TOPOLOGY')
        self.assertIn('cycle', r['refusal']['reason'])
        self.assertEqual(r['refusal']['numbers']['ds-pg-0.required_cycles'], 0)

    def test_no_postgresql_is_topology(self):
        wp = copy.deepcopy(W.world_profile('unseen'))
        for s in wp['services']:
            s['datastore_slots'] = [x for x in s['datastore_slots'] if x['technology'] != 'db.postgres']
        wp['dependency_graph']['edges'] = [e for e in wp['dependency_graph']['edges'] if e['to'] != 'pg-main']
        wp['datastores'] = [d for d in wp['datastores'] if d['technology'] != 'db.postgres']
        r = AD.requirements(*_repoint(wp, W.world_measurement('unseen')))
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'TOPOLOGY')
        self.assertEqual(r['refusal']['numbers']['postgres_datastores'], 0)

    def test_postgresql_off_the_request_path_is_topology(self):
        wp = copy.deepcopy(W.world_profile('small'))
        wp['dependency_graph']['edges'] = [e for e in wp['dependency_graph']['edges'] if (e['from'], e['to']) != ('svc-000', 'svc-001')]
        r = AD.requirements(*_repoint(wp, W.world_measurement('small')))
        gates(self, r)
        self.assertEqual(r['refusal']['class'], 'TOPOLOGY')
        self.assertEqual(r['refusal']['numbers']['ds-pg-0.request_path_users'], 0)
        self.assertIn('svc-001', json.dumps(r['target_eligibility']['excluded']))


class TestNoV1Constants(unittest.TestCase):
    def test_source_and_acceptance_values_carry_no_v1_number(self):
        with open(f04.__file__) as fh:
            src = fh.read()
        for lit in ('0.765', '0.22', '240000', 'UPDATE_SHARE =', 'POLICY_DEFAULTS'):
            self.assertNotIn(lit, src)
        for n in W.NAMES:
            for ms in (None, 300):
                args = replanned(n, ms) if ms else world(n)
                D = AD.detail(*args, policy=POLICY)
                for d in D['datastores'].values():
                    self.assertNotEqual(d['timing']['hold_ms'], 240000)
                    for c in d['checks']:
                        vals = list(numbers_in({k: c[k] for k in ('mde', 'sufficiency')}))
                        for v1 in V1_ACCEPTANCE:
                            self.assertFalse(any(math.isclose(v, v1) for v in vals), (n, c['id'], v1))
                if D['status'] == 'REQUIREMENTS':
                    self.assertIn('COMPARATIVE LABEL ONLY', D['v1_reference']['status'])

    def test_the_v1_rate_ratio_is_never_an_acceptance_signal(self):
        rec = AD.requirements(*world('small'))
        roles = {(s['metric'], s['role']) for s in rec['signals']}
        self.assertNotIn(('slot_op_rate_ratio', 'effect'), roles)
        self.assertNotIn(('slot_op_rate_ratio', 'recovery'), roles)
        self.assertNotIn('slot_op_rate_ratio', {x['metric'] for x in rec['measures']})
        self.assertGreaterEqual(rec['mechanism']['params']['expected_slot_op_rate_ratio']['value'], 1.0)


class TestHoldAndExecutor(unittest.TestCase):
    def test_no_blanket_refusal_and_the_v1_template_path_is_an_executor_gap(self):
        self.assertIsNone(AD.refusal)
        AD.refuse_if_unsupported()          # no longer raises
        for call in (AD.build, AD.module):
            with self.assertRaises(f04.core.Refused) as cm:
                call()
            self.assertIn('EXECUTOR', str(cm.exception))
            self.assertIn('F04-EFFECT-STANDARD-ADOPTION', str(cm.exception))

    def test_the_hold_is_enforced_at_authorization_only(self):
        why = AD.hold_problems({})
        self.assertEqual(len(why), 1)
        self.assertTrue(why[0].startswith('AUTHORIZATION_REQUIRED: F04 hold F04-EFFECT-STANDARD-ADOPTION'))
        self.assertIn('effect-standard adoption', why[0])
        with self.assertRaises(f04.core.Refused) as cm:
            AD.verify_authorization_extra({'family': 'F04', 'actuator': AD.actuator}, {'actuator': AD.actuator})
        self.assertIn('AUTHORIZATION_REQUIRED: F04 hold F04-EFFECT-STANDARD-ADOPTION', str(cm.exception))
        r = AD.requirements(*world('small'), policy=POLICY)          # planning is not refused by the hold
        self.assertEqual(r['status'], 'REQUIREMENTS')
        scr = [x for x in r['safety_screens'] if x['class'] == 'AUTHORIZATION']
        self.assertEqual([(x['enforced_at'], x['ref']) for x in scr], [('LIVE_GATE', f04.HOLD_RECORD)])
        with tempfile.TemporaryDirectory() as d:
            rec = os.path.join(d, 'F04-EFFECT-STANDARD-ADOPTION.json')
            with open(rec, 'w') as fh:
                fh.write('{"adopted": "%s"}\n' % f04.MEASURES_ID)

            class Lifted(f04.F04Adapter):
                holds = (dict(f04.HOLDS[0], record=rec),)
            ad = Lifted()
            self.assertTrue(ad.hold_problems({'holds_lifted': {'F04-EFFECT-STANDARD-ADOPTION': {'path': rec, 'sha256': '0' * 64}}}))
            self.assertEqual(ad.hold_problems({'holds_lifted': {'F04-EFFECT-STANDARD-ADOPTION':
                                                                {'path': rec, 'sha256': f04.core.sha_file(rec)}}}), [])


class TestCitations(unittest.TestCase):
    def test_every_line_cited_go_constant_says_what_the_citation_claims(self):
        """MINOR-4 (gen-c review): f04.CITES are read from the Go source (repo-relative, read-only), like F08's DELAY_RES_CITES."""
        repo = os.path.dirname(os.path.dirname(OPS_FACTORY))
        src = open(f04.__file__).read()
        for path, line, text in f04.CITES:
            with open(os.path.join(repo, path)) as fh:
                got = fh.read().splitlines()[line - 1].strip()
            self.assertEqual(got, text, (path, line))
        for stale in ('overrides.go:45', 'overrides.go:46', 'downstream.go:376'):
            self.assertNotIn(stale, src)


class TestSafetyEps(unittest.TestCase):
    def test_the_shared_world_statuses_and_windows_do_not_depend_on_eps(self):
        """NIT (gen-c review): pool_overflow_eps is a DECLARED safety tolerance; on the shared worlds the window is bound by the
        deadline (H2), not the pool, for every eps in [1e-4, 1e-2], so the statuses and windows are the same."""
        base = {n: AD.requirements(*world(n), policy=POLICY) for n in W.NAMES}
        saved = dict(f04.SAFETY)
        try:
            for eps in (1e-4, 1e-2):
                f04.SAFETY['pool_overflow_eps'] = eps
                for n in W.NAMES:
                    r = AD.requirements(*world(n), policy=POLICY)
                    self.assertEqual(summary(r), summary(base[n]), (n, eps))
                    self.assertEqual({k: (b['lo'], b['hi']) for k, b in r['contract_bounds'].items()},
                                     {k: (b['lo'], b['hi']) for k, b in base[n]['contract_bounds'].items()}, (n, eps))
                D = AD.detail(*world('small'), policy=POLICY)
                self.assertEqual(D['datastores']['ds-pg-0']['lock_timeout']['binding'], 'deadline_ms')
        finally:
            f04.SAFETY.clear()
            f04.SAFETY.update(saved)
        self.assertLess(2 * f04.SAFETY['pool_overflow_eps'], POLICY['family_wise']['alpha'])
        self.assertLessEqual(f04.SAFETY['pool_overflow_eps'] * f04.HOLD_MS_MAX / 1000.0, 1.0)


class TestStatistics(unittest.TestCase):
    def test_exact_bounds_and_the_holm_statement(self):
        for n, a in ((90, 0.004), (480, 0.01)):
            self.assertAlmostEqual(f04._cp_upper(0, n, a), 1 - a ** (1.0 / n), places=6)
        s = f04._sufficiency(0, 90, 0.5, 0.05 / 6, 0.8)
        sf0 = f04._binom_sf_table(s['n_required'], s['p0_hi'])
        self.assertLessEqual(sf0[s['critical_count']], 0.05 / 12)
        self.assertGreaterEqual(f04._binom_sf_table(s['n_required'], s['p1'])[s['critical_count']], 0.8)
        with self.assertRaises(f04._Refusal) as cm:
            f04._sufficiency(0, 5, 0.01, 0.05 / 6, 0.8)
        self.assertEqual(cm.exception.cls, 'STATISTICAL_POWER')
        self.assertIn('does not mean every valid F04 episode has a 5 % false-rejection probability', f04.ERROR_CONTROL['not_claimed'])


if __name__ == '__main__':
    unittest.main()
