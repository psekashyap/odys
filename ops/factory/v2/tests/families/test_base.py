"""C0 split + family base tests (Family Lead): registry / shim identity, the I2 hook, holds at authorization, the families code pin,
the legacy family table behind the package, and the three shared fixture worlds. Offline, stdlib only.

  cd ops/factory && nice -n 19 python3 -I -B -m unittest discover -s v2/tests/families -p 'test_*.py'
"""
import importlib
import importlib.util
import json
import os
import re
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, OPS_FACTORY)
sys.path.insert(0, os.path.join(OPS_FACTORY, 'v2', 'smoke'))
sys.path.insert(0, HERE)
import worlds as W  # noqa: E402
from v2.families import base, registry  # noqa: E402
import adapters as A  # noqa: E402  (the smoke shim)

CODES = ['F0%d' % i for i in range(1, 10)]


class TestSplit(unittest.TestCase):
    def test_one_module_per_family_and_the_registry(self):
        self.assertEqual(sorted(registry.ADAPTERS), CODES)
        for c in CODES:
            mod = importlib.import_module('v2.families.' + c.lower())
            cls = getattr(mod, c + 'Adapter')
            self.assertIsInstance(registry.ADAPTERS[c], cls)
            self.assertTrue(issubclass(cls, base.FamilyAdapter))
            self.assertIs(registry.BY_ACTUATOR[cls.actuator], registry.ADAPTERS[c])
            self.assertIs(registry.get(c), registry.ADAPTERS[c])

    def test_the_shim_re_exports_the_same_objects(self):
        for n in ('FamilyAdapter', 'guard_floor', 'wall_clock', 'guard_floor_problems', 'wall_clock_problems', 'family_core', 'BINDINGS',
                  'WALL_CLOCK_BOUNDS', 'REVIEWED_CORE_SHA', 'NO_Q01', 'QUEUE_HALT', 'CATALOGUES', 'mode_basis_problems', 'target_identity_problems', '_wrap_module', '_lr'):
            self.assertIs(getattr(A, n), getattr(base, n), n)
        for n in ('ADAPTERS', 'BY_ACTUATOR', 'get', 'for_plan'):
            self.assertIs(getattr(A, n), getattr(registry, n), n)
        self.assertEqual(A.HERE, base.HERE)  # the smoke directory: plan, conformance and authorization paths unchanged
        self.assertEqual(os.path.basename(base.HERE), 'smoke')
        self.assertIs(base.core, sys.modules['f06_smoke'])

    def test_families_digest_pins_every_family_file(self):
        rows = ''.join('%s  %s\n' % (base.core.sha_file(os.path.join(base.PKG, n)), n) for n in sorted(os.listdir(base.PKG)) if n.endswith('.py'))
        self.assertEqual(base.families_digest(), base.core.sha_bytes(rows.encode()))
        self.assertGreaterEqual(rows.count('\n'), 12)  # __init__, base, registry, f01-f09

    def test_the_legacy_family_table_is_re_exported_unchanged(self):
        from v2 import families
        spec = importlib.util.spec_from_file_location('v2._families_table_check', os.path.join(OPS_FACTORY, 'v2', 'families.py'))
        t = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(t)
        self.assertEqual(families.FAMILIES, t.FAMILIES)
        self.assertEqual(families.COMPOUND_CLASSES, t.COMPOUND_CLASSES)
        self.assertEqual(families.registry_sha256(), t.registry_sha256())
        self.assertEqual(families.public_view(), t.public_view())


class TestExecutorFloors(unittest.TestCase):
    def test_floors_are_read_from_the_go_source_and_agree_with_the_citation(self):
        fl = base.executor_floors()
        self.assertEqual(fl['provenance'], 'GO_SOURCE', fl['source'])   # a moved / renamed Go constant fails here, never drifts
        for key, (name, rel, cited) in base.EXECUTOR_FLOORS_CITED.items():
            self.assertEqual(fl[key], cited, (key, fl['source'][key]))
        self.assertEqual(base.go_duration_s('2 * time.Minute'), 120.0)
        self.assertEqual(base.go_duration_s('3599 * time.Second'), 3599.0)
        self.assertIsNone(base.go_duration_s('someFunc()'))
        import tempfile
        with tempfile.TemporaryDirectory() as d:   # source absent: the cited values, labelled; never under a release build
            cited = base.executor_floors(arena_root=d, release=False)
            self.assertEqual((cited['provenance'], cited['min_baseline_s']), ('CITED', 120.0))
            with self.assertRaises(base.core.Refused):
                base.executor_floors(arena_root=d, release=True)
        from v2.families import f07
        self.assertEqual(f07.CLASS_S, {k: fl[k] for k in ('max_window_s', 'min_baseline_s', 'min_onset_after_baseline_s')})


class TestEveryRefusalIsQuantified(unittest.TestCase):
    """Base-level guarantee (lead, after the C-F03 generalization finding): every family, on every fixture world, under degraded
    inputs (no measurement, a malformed measurement, no policy, an empty policy), returns a valid I2 record and never a refusal
    without numbers, and never raises."""

    def degraded(self, n):
        from v2 import common
        m = {k: v for k, v in W.world_measurement(n).items() if k != 'content_sha256'}
        seg = dict(m['segments'][0], target={'requests': [], 'errors': []})   # malformed: no target windows
        m['segments'] = [seg]
        return [('no-measurement', None, 'default'), ('malformed-measurement', common.stamp(m), 'default'),
                ('no-policy', W.world_measurement(n), None), ('empty-policy', W.world_measurement(n), {})]

    def test_every_family_every_world_every_degraded_input(self):
        from v2 import science_policy as sp
        for code in CODES:
            ad = registry.ADAPTERS[code]
            for n in W.NAMES:
                for label, m, pol in self.degraded(n):
                    with self.subTest(family=code, world=n, input=label):
                        policy = sp.default_policy() if pol == 'default' else pol
                        rec = ad.requirements(W.world_profile(n), m, W.world_overrides(n), policy=policy)
                        self.assertEqual(ad.i2_problems(rec), [])
                        if rec['status'] == 'REFUSED':
                            self.assertTrue(rec['refusal']['numbers'], rec['refusal'])

    def test_base_refuses_to_emit_an_unquantified_refusal(self):
        ad = registry.ADAPTERS['F05']
        wp = W.world_profile('small')
        with self.assertRaises(ValueError) as cm:
            ad.i2_refusal(wp, 'TELEMETRY', 'no numbers', {})
        self.assertIn('UNQUANTIFIED_REFUSAL', str(cm.exception))
        rec = ad.i2_refusal(wp, 'TELEMETRY', 'quantified', {'segments': 0})
        self.assertEqual(ad.i2_problems(dict(rec, refusal=dict(rec['refusal'], numbers={}))),
                         [p for p in ad.i2_problems(dict(rec, refusal=dict(rec['refusal'], numbers={}))) if p])
        self.assertTrue(any('UNQUANTIFIED_REFUSAL' in p for p in ad.i2_problems(dict(rec, refusal=dict(rec['refusal'], numbers={})))))


class TestGuardFloor(unittest.TestCase):
    def test_replica_sum_rule(self):
        self.assertEqual(base.runtime_floor(19), 21)  # the 19-service p00 world (Run 1): unchanged
        self.assertEqual(base.runtime_floor(19, [{'service': 'svc-003', 'replicas': 3}, {'service': 'svc-007', 'replicas': 2}]), 24)
        self.assertEqual({n: base.world_runtime_floor(W.world_profile(n)) for n in W.NAMES}, {'small': 7, 'large': 91, 'unseen': 12})
        g = base.guard_floor(19, 21)
        self.assertNotIn('replicas', g['inputs'])  # plan bytes of a world without overrides are unchanged
        p = {'v2_target': {'service_count': 19}, 'world_overrides': {'replicas': [{'service': 'svc-003', 'replicas': 3}]}}
        self.assertEqual(base.guard_floor_problems(p, (('r', {'min_running_containers': 23}),)), [])
        self.assertTrue(base.guard_floor_problems(p, (('r', {'min_running_containers': 21}),)))


class TestI2Hook(unittest.TestCase):
    def test_base_hook_is_abstract(self):
        with self.assertRaises(NotImplementedError) as cm:
            base.FamilyAdapter().requirements(W.world_profile('small'))
        self.assertIn('requirements(world_profile, measurement, overrides)', str(cm.exception))

    def test_every_family_either_implements_i2_or_raises_not_implemented(self):
        """Grows with the families: an implemented hook must return a dict naming its own family and actuator on every world."""
        for c in CODES:
            ad = registry.ADAPTERS[c]
            for w in W.NAMES:
                try:
                    req = ad.requirements(W.world_profile(w), W.world_measurement(w), W.world_overrides(w))
                except NotImplementedError:
                    continue
                self.assertIsInstance(req, dict, (c, w))
                self.assertEqual((req.get('family'), req.get('actuator')), (c, ad.actuator), (c, w))
                self.assertEqual(ad.i2_problems(req), [], (c, w))

    def test_identity_and_a_quantified_refusal_validate_against_iface_i2(self):
        ad = registry.ADAPTERS['F07']
        ident = ad.i2_identity()
        self.assertEqual((ident['family'], ident['actuator'], ident['quiescence']['rules']), ('F07', 'F-KAFKA-CONSUMER-SLOWDOWN', 'K0-K7'))
        for c in CODES:
            for w in W.NAMES:
                wp = W.world_profile(w)
                rec = registry.ADAPTERS[c].i2_refusal(wp, 'TOPOLOGY', 'fixture refusal', {'eligible_targets': 0})
                self.assertEqual(registry.ADAPTERS[c].i2_problems(rec), [], (c, w))
                self.assertEqual(rec['world_profile']['sha256'], wp['content_sha256'])
                self.assertEqual(rec['requirements_id'], '%s.%s' % (wp['world']['world_id'], c))
        rec = ad.i2_refusal(W.world_profile('small'), 'TOPOLOGY', 'x', {'eligible_targets': 0})
        self.assertTrue(registry.ADAPTERS['F08'].i2_problems(rec))  # another family's record is refused
        bad = dict(rec, refusal=None)
        self.assertTrue(ad.i2_problems(bad))


class TestHoldsAtAuthorization(unittest.TestCase):
    def test_a_declared_hold_refuses_only_an_authorization_that_does_not_lift_it(self):
        with tempfile.TemporaryDirectory() as d:
            rec = os.path.join(d, 'HOLD-LIFT.json')
            with open(rec, 'w') as fh:
                fh.write('{"go": "LIFT H-1"}\n')

            class Held(base.FamilyAdapter):
                code, actuator = 'F99', 'F-TEST'
                holds = ({'id': 'H-1', 'kind': 'operator_hold', 'ref': 'operator hold af6da589', 'record': rec},)
            ad = Held()
            why = ad.hold_problems({})
            self.assertEqual(len(why), 1)
            self.assertTrue(why[0].startswith('AUTHORIZATION_REQUIRED: F99 hold H-1'))
            self.assertTrue(ad.hold_problems({'holds_lifted': {'H-1': {'path': rec, 'sha256': '0' * 64}}})[0].startswith('AUTHORIZATION_REQUIRED'))
            other = os.path.join(d, 'OTHER.json')
            with open(other, 'w') as fh:
                fh.write('{}')
            self.assertTrue(ad.hold_problems({'holds_lifted': {'H-1': {'path': other, 'sha256': base.core.sha_file(other)}}}))
            self.assertEqual(ad.hold_problems({'holds_lifted': {'H-1': {'path': rec, 'sha256': base.core.sha_file(rec)}}}), [])
        for c in CODES:
            self.assertEqual([h['id'] for h in registry.ADAPTERS[c].i2_identity()['holds']], [h['id'] for h in registry.ADAPTERS[c].holds])
            self.assertTrue(all(h['enforced_at'] == 'AUTHORIZATION' for h in registry.ADAPTERS[c].i2_identity()['holds']))


class TestFixtureWorlds(unittest.TestCase):
    def test_three_worlds_load_and_verify(self):
        ws = W.all_worlds()
        self.assertEqual(sorted(ws), sorted(W.NAMES))
        for n, doc in ws.items():
            self.assertEqual(W.problems(doc), [], n)
            names = {s['name'] for s in doc['world']['services']}
            for e in doc['world']['edges']:
                self.assertIn(e['caller'], names, n)
                self.assertIn(e['callee'], names, n)
            for q in doc['world']['queues']:
                self.assertTrue({q['producer'], q['consumer'], q['broker']} <= names, n)
            seg = W.segment(doc)
            for s, m in seg['services'].items():
                self.assertEqual(sum(m['latency']['counts']), m['requests'], (n, s))
                self.assertEqual(len(m['latency']['counts']), len(m['latency']['bounds_s']) + 1)
        self.assertGreater(len(ws['large']['world']['services']), 4 * len(ws['small']['world']['services']))

    def test_unseen_is_not_a_preset(self):
        u = W.load('unseen')
        self.assertEqual(u['profile']['topology']['class'], 'custom')
        self.assertIsNone(u['world']['regime'])
        self.assertNotIn(u['profile']['profile_id'], ('small-sparse', 'small-dense', 'medium-mixed', 'large-dense'))
        self.assertFalse(any(re.match(r'svc-\d{3}$', s['name']) for s in u['world']['services']))
        self.assertEqual(W.services_with(u, 'cache.redis'), [])
        self.assertEqual(W.queues(u, 'kafka'), [])
        self.assertEqual([d['lock_timeout_ms'] for d in W.datastores(u, 'postgres')], [400])

    def test_i1_views_validate(self):
        from v2.iface import world as iw
        for n in W.NAMES:
            wp, m = W.world_profile(n), W.world_measurement(n)
            self.assertEqual(iw.validate_profile(wp), [], n)
            self.assertEqual(iw.validate_measurement(m), [], n)
            self.assertEqual(m['world_profile']['sha256'], wp['content_sha256'])
            lat = m['segments'][0]['latency']['target']
            vals = [lat[k] for k in sorted((k for k in lat if k != '+Inf'), key=float)] + [lat['+Inf']]
            self.assertEqual(vals, sorted(vals), n)  # cumulative `le` (iface 1.2)
            self.assertEqual(lat['+Inf'], sum(m['segments'][0]['target']['requests']), n)
        self.assertEqual(W.world_profile('unseen')['world']['source'], 'discovery')
        lm = W.world_measurement('large')
        self.assertEqual(len(lm['segments']), 1)
        self.assertEqual(sorted(k for k, v in lm['segments'][0]['slots'].items() if v['kind'] == 'queue'),
                         ['svc-005/events', 'svc-009/jobs', 'svc-012/audit', 'svc-026/events', 'svc-033/audit', 'svc-036/jobs'])
        self.assertIn('svc-017', lm['segments'][0]['services'])
        self.assertEqual(W.world_profile('unseen')['datastores'], [{'name': 'blobs', 'technology': 'objectstore.s3'},
                                                                   {'name': 'pg-main', 'technology': 'db.postgres', 'lock_timeout_ms': 400}])
        self.assertIsNone(W.world_overrides('small'))
        self.assertEqual(W.world_overrides('large')['targeted_load'], [{'service': 'svc-017', 'milli_rps': 400}])
        self.assertEqual(W.world_profile('large')['traffic_plan']['targeted_load'], [{'service': 'svc-017', 'milli_rps': 400}])

    def test_window_histograms_sum_exactly_to_the_segment(self):
        """iface 1.7 rule: per-window latency maps sum bucket by bucket to the segment map (and window by window to the counts)."""
        def unc(m):
            ks = sorted((k for k in m if k != '+Inf'), key=float) + ['+Inf']
            v = [m[k] for k in ks]
            return [v[0]] + [b - a for a, b in zip(v, v[1:])]
        for n in W.NAMES + tuple(W.EXTRA):
            s = W.world_measurement(n)['segments'][0]
            pairs = [(s['latency']['target'], s['latency_windows']['target'], s['target']['requests']),
                     (s['latency']['namespace'], s['latency_windows']['namespace'], s['namespace']['requests'])]
            pairs += [(v['latency'], v['latency_windows'], v['requests']) for v in s['services'].values()]
            for seg_map, wins, req in pairs:
                self.assertEqual([sum(x) for x in zip(*[unc(w) for w in wins])], unc(seg_map), n)
                self.assertEqual([w['+Inf'] for w in wins], req, n)

    def test_queue_series_conserve(self):
        """Every queue slot: arrival_counts[i] = consumed[i] + depth[i] - depth[i-1] (depth[-1] = 0), and handler_s is the
        per-window SUM (handler_mean_s = sum handler_s / sum consumed)."""
        for n in W.NAMES + tuple(W.EXTRA):
            for key, q in (W.world_measurement(n)['segments'][0].get('slots') or {}).items():
                if q['kind'] != 'queue':
                    continue
                prev = 0.0
                for a, c, d in zip(q['arrival_counts'], q['consumed'], q['depth']):
                    self.assertAlmostEqual(a, c + d - prev, places=9, msg=(n, key))
                    prev = d
                if 'handler_mean_s' in q and sum(q['consumed']):
                    self.assertAlmostEqual(q['handler_mean_s'], sum(q['handler_s']) / sum(q['consumed']), places=5, msg=(n, key))

    def test_damage_is_detected_and_loads_are_copies(self):
        a = W.load('small')
        a['world']['services'][0]['rps'] = 99
        self.assertNotEqual(W.load('small')['world']['services'][0]['rps'], 99)
        self.assertIn('world_sha256 does not match the world', W.problems(a))
        doc = W.load('small')
        doc['measurement']['segments'][0]['duration_s'] = 1
        self.assertTrue(any('segment healthy' in x for x in W.problems(doc)))
        with open(os.path.join(W.WORLDS_DIR, 'small.json')) as fh:   # MINOR-11: the files carry only the world; segments are generated
            self.assertNotIn('measurement', json.load(fh))
        self.assertEqual(W.load('small')['measurement']['segments'][0], W.generate_segment(W.load('small')['world']))

    def test_op_mix_is_a_binomial_draw_per_window(self):
        s = W.world_measurement('large')['segments'][0]
        for key, ss in s['slots'].items():
            if ss['kind'] != 'datastore':
                continue
            kinds = ss['ops_by_kind']
            self.assertEqual([sum(v) for v in zip(*kinds.values())], ss['ops'], key)
        pg = [v for k, v in s['slots'].items() if k.endswith('/ds-pg-0')][0]
        upd = pg['ops_by_kind']['update']
        self.assertNotEqual(upd, [int(round(x * 0.5)) for x in pg['ops']])   # not deterministic rounding
        with self.assertRaises(KeyError):
            W.load('medium')


if __name__ == '__main__':
    unittest.main()
