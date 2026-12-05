"""G3: the offline gate_a_departure evaluation over sealed evidence (tools/qualify_replay.gate_a_departure_offline) and its wiring
into the dataset provider's QUALIFY verdict (tools/dataset_provider.gate_criterion). Synthetic segments only; the evaluator gate is
switched on only inside a test context and always restored.

  nice -n 10 python3 -I -B ops/factory/v2/tests/test_v2_gate_a_offline.py
"""
import contextlib
import os
import random
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import science_policy as sp  # noqa: E402
from v2.evaluator import v4  # noqa: E402
from v2.tools import dataset_provider as dp, qualify_replay as rp  # noqa: E402

STEP, K = 10.0, 18          # judged window: 18 base windows of 10 s (T = 180 s)
SEG_WINDOWS = 240           # a 2400 s healthy-control session (QUALIFY-HEALTHY-CONTROL-PROTOCOL section 4.1)


def seg(eid, start, n=SEG_WINDOWS, level=40, seed=1, phase='healthy_episode', spike=None):
    rnd = random.Random(seed)
    req = [level + rnd.randint(-3, 3) + (spike if spike and i % 97 == 0 else 0) for i in range(n)]
    return {'evidence_id': eid, 'phase': phase, 'step_s': STEP, 'start': float(start), 'end': float(start + n * STEP),
            'namespace': {'requests': req, 'errors': [0] * n}}


def gate_a(n=3, **kw):
    """n Gate-A sessions 9600 s apart: 3 sessions span 21600 s with 7200 s gaps (D-STAT-4 met)."""
    return [seg('ga-%d' % i, i * 9600, seed=10 + i, **kw) for i in range(n)]


def judged(level=40, start=30000.0, seed=99, k=K):
    return seg('ep.baseline', start, n=k, level=level, seed=seed, phase='baseline')


def pinned(segs=None, z=None, **over):
    """A frozen contract's gate_a_departure.v1 line for the judged window (as make_fixtures.gate_line builds it)."""
    g = {'statistic': 'lograte', 'series': 'namespace', 'window': 'pre_injection', 'length_s': K * STEP, 'step_s': STEP,
         'base_windows': K, 'q': 0.95}
    got, why = v4.gate_verify(dict(g, k=K), {'segments': segs or gate_a()})
    assert got is not None, why
    g.update({k: got[k] for k in v4.GATE_VERIFY_KEYS})
    g['z_crit'] = z if z is not None else v4._z(1 - 0.05 / 2)
    g.update(over)
    keys = ['statistic', 'series', 'window', 'length_s', 'step_s', 'base_windows', 'q', 'z_crit'] + list(v4.GATE_VERIFY_KEYS)
    return 'gate_a_departure.v1 ' + ' '.join('%s=%s' % (k, repr(g[k]) if isinstance(g[k], float) else g[k]) for k in keys)


@contextlib.contextmanager
def gate_on():
    prev = v4.set_gate_a_departure_enabled(True)
    try:
        yield
    finally:
        v4.set_gate_a_departure_enabled(prev)


class TestGateAOffline(unittest.TestCase):
    def test_within_bounds_shadow_pass_stays_insufficient_by_default(self):
        self.assertFalse(v4.GATE_A_DEPARTURE_ENABLED)
        g = rp.gate_a_departure_offline(gate_a(), judged(), sp.default_policy())
        self.assertEqual(g['shadow_status'], 'PASS')
        self.assertLessEqual(abs(g['shadow']['D']), g['shadow']['z_crit'])
        self.assertEqual(g['status'], 'INSUFFICIENT_EVIDENCE')
        self.assertFalse(g['authoritative'])
        joined = ' | '.join(g['missing_requirements'])
        for want in ('GATE_A_DEPARTURE_ENABLED False', 'no frozen QUALIFY contract line'):
            self.assertIn(want, joined)
        self.assertNotIn('ADOPTED', joined, 'no adoption of the science policy is required')
        self.assertTrue(g['coverage']['meets'])

    def test_within_bounds_pass_only_with_the_gate_enabled_and_a_confirmed_pinned_line(self):
        with gate_on():
            g = rp.gate_a_departure_offline(gate_a(), judged(), sp.default_policy(), pinned_line=pinned())
        self.assertEqual((g['status'], g['missing_requirements']), ('PASS', []))
        self.assertEqual(g['pinned']['z_crit'], g['shadow']['z_crit'])
        with gate_on():   # without a pinned line it stays INSUFFICIENT_EVIDENCE; the policy's status is not read
            self.assertEqual(rp.gate_a_departure_offline(gate_a(), judged(), sp.default_policy())['status'], 'INSUFFICIENT_EVIDENCE')
            self.assertEqual(rp.gate_a_departure_offline(gate_a(), judged(), dict(sp.default_policy(), status='PROPOSED'),
                                                         pinned_line=pinned())['status'], 'PASS')
            # a pinned line whose reference the sealed Gate-A does not reproduce, or of another length, never passes
            g = rp.gate_a_departure_offline(gate_a(), judged(), sp.default_policy(), pinned_line=pinned(reference=3.0))
            self.assertEqual(g['status'], 'INSUFFICIENT_EVIDENCE')
            self.assertTrue(any('disagrees with its Gate-A recomputation' in m for m in g['missing_requirements']))
            g = rp.gate_a_departure_offline(gate_a(), judged(k=K + 1), sp.default_policy(), pinned_line=pinned())
            self.assertTrue(any('not the guard length' in m for m in g['missing_requirements']))
            g = rp.gate_a_departure_offline(gate_a(), judged(), sp.default_policy(), pinned_line='gate_a_departure.v1 statistic=x')
            self.assertTrue(any('not a valid' in m for m in g['missing_requirements']))
        self.assertEqual(rp.gate_a_departure_offline(gate_a(), judged(), sp.default_policy(), pinned_line=pinned())['status'],
                         'INSUFFICIENT_EVIDENCE')

    def test_shifted_is_departure_never_reject(self):
        g = rp.gate_a_departure_offline(gate_a(), judged(level=80), sp.default_policy())
        self.assertEqual(g['shadow_status'], 'DEPARTURE')
        self.assertEqual(g['status'], 'INSUFFICIENT_EVIDENCE')
        self.assertTrue(any(m.startswith('GUARD_DEPARTURE') for m in g['missing_requirements']))
        with gate_on():
            g = rp.gate_a_departure_offline(gate_a(), judged(level=80), sp.default_policy(), pinned_line=pinned())
        self.assertEqual(g['status'], 'DEPARTURE')
        self.assertEqual(g['on_departure'], 'INCONCLUSIVE')
        self.assertGreater(abs(g['shadow']['D']), g['shadow']['z_crit'])

    def test_coverage_not_met(self):
        g = rp.gate_a_departure_offline(gate_a(2), judged(), sp.default_policy())
        self.assertFalse(g['coverage']['meets'])
        self.assertTrue(any(m.startswith('D-STAT-4') for m in g['missing_requirements']))
        g = rp.gate_a_departure_offline([], judged(), sp.default_policy())
        self.assertEqual((g['status'], g['shadow']), ('INSUFFICIENT_EVIDENCE', None))
        self.assertTrue(any('0 same-world healthy-control' in m for m in g['missing_requirements']))

    def test_memory_unresolved_or_too_short(self):
        short = [seg('ga-%d' % i, i * 9600, n=30, seed=i) for i in range(3)]   # 4T = 72 windows do not fit in 30
        g = rp.gate_a_departure_offline(short, judged(), sp.default_policy())
        self.assertEqual(g['status'], 'INSUFFICIENT_EVIDENCE')
        self.assertTrue(any('section 5 reference not computable' in m for m in g['missing_requirements']), g['missing_requirements'])
        flat = [dict(s, namespace={'requests': [40] * SEG_WINDOWS, 'errors': [0] * SEG_WINDOWS}) for s in gate_a()]
        g = rp.gate_a_departure_offline(flat, judged(), sp.default_policy())     # no variance: the IAT is not resolved
        self.assertTrue(any('section 5 reference not computable' in m for m in g['missing_requirements']), g['missing_requirements'])

    def test_kurtosis_refusal_uses_stricter_bound(self):
        g = rp.gate_a_departure_offline(gate_a(spike=5000), judged(k=2), sp.default_policy())   # rare heavy spikes
        self.assertEqual(g['status'], 'INFEASIBLE')
        self.assertTrue(any(m.startswith('D-STAT-6') for m in g['missing_requirements']))
        self.assertEqual(g['shadow']['kurtosis_max_applied'], min(sp.params(sp.default_policy())['KURTOSIS_MAX'], v4.GATE_KURTOSIS_MAX))
        self.assertTrue(any('KURTOSIS_MAX mismatch' in n for n in g['notes']))

    def test_reference_must_be_separate_and_earlier(self):
        j = judged(start=0.0)                                   # overlaps ga-0
        g = rp.gate_a_departure_offline(gate_a(), j, sp.default_policy())
        self.assertTrue(any('overlaps the judged window' in m for m in g['missing_requirements']))
        same = dict(gate_a()[0], phase='baseline')
        g = rp.gate_a_departure_offline(gate_a() + [same], dict(same, evidence_id='ga-0'), sp.default_policy())
        self.assertTrue(any('is the judged segment itself' in m for m in g['missing_requirements']))
        g = rp.gate_a_departure_offline(gate_a(), dict(judged(), phase='fault'), sp.default_policy())
        self.assertTrue(any('is not pre-injection' in m for m in g['missing_requirements']))
        g = rp.gate_a_departure_offline(gate_a(), None, sp.default_policy())
        self.assertTrue(any('no measured pre-injection segment' in m for m in g['missing_requirements']))
        g = rp.gate_a_departure_offline([], None, sp.default_policy())   # every requirement named, coverage included
        self.assertTrue(any(m.startswith('D-STAT-4') for m in g['missing_requirements']))


def rec(key, actuators, segment, world='a' * 64, execution='VALID_EPISODE', structural='ADMITTED', families=None):
    return {'record_key': key, 'identity': {'world_bundle_sha256': world}, 'quality': {'baseline_segment': segment},
            'labels': {'actuators': actuators, 'scenario': 'F99', 'factory': {'execution': execution},
                       'families': ['F99'] if actuators else (families or [])},
            'admission': {'structural': structural}}


class TestProviderGateCriterion(unittest.TestCase):
    def gov(self, contracts=None):
        return {'science_policy': {'policy_id': 'p', 'status': 'PROPOSED', 'adopted': False},
                'frozen_qualify_contracts': contracts or {}, 'calibration_registry': {'calibrations': 0}}

    def test_controls_are_same_world_zero_fault_valid_only(self):
        ga = gate_a()
        recs = [rec('c%d' % i, [], s) for i, s in enumerate(ga)] + [
            rec('f', ['F-X'], judged()), rec('other-world', [], ga[0], world='b' * 64), rec('inv', [], ga[1], execution='INVALID_EPISODE'),
            rec('rej', [], ga[2], structural='REJECTED'), rec('planned', [], ga[0], families=['F01'])]
        no_key = rec('nofam', [], ga[1])
        del no_key['labels']['families']                         # an unknown plan is never a healthy control
        recs.append(no_key)
        ctl = dp.gate_a_controls(recs)
        self.assertEqual(sorted(k for k, _ in ctl['a' * 64]), ['c0', 'c1', 'c2'])
        self.assertTrue(all(s['phase'] == 'healthy_episode' for _, s in ctl['a' * 64]))
        c, g = dp.gate_criterion(recs[3], self.gov(), ctl)
        self.assertEqual(g['shadow_status'], 'PASS')
        self.assertEqual(c['status'], 'INSUFFICIENT_EVIDENCE')       # never PASS without the human steps
        self.assertIn('M2-M8', c['explanation'])
        with gate_on():
            c, g = dp.gate_criterion(dict(recs[3], quality={'baseline_segment': judged(level=80)}), self.gov({'F99': 'x'}), ctl)
        self.assertEqual(c['status'], 'INSUFFICIENT_EVIDENCE')      # a departure is never FAIL
        c, g = dp.gate_criterion(recs[3], self.gov(), {})
        self.assertIn('0 same-world healthy-control', c['explanation'])

    def test_qualify_carries_the_guard_and_is_never_qualified(self):
        import importlib
        T = importlib.import_module('test_v2_dataset_provider')
        r = T.record()
        r['record_key'] = 'ep-x'
        r['quality']['baseline_segment'] = judged()
        ctl = {'a' * 64: [('c%d' % i, s) for i, s in enumerate(gate_a())]}
        for g in (T.gov(), T.gov(adopted=True, contracts={'F99': 'x'})):
            with gate_on():
                q = dp.qualify(r, g, {'ok': False}, {}, ctl)
            crit = {c['id']: c for c in q['criteria']}
            self.assertIn('gate_a_departure', crit)
            self.assertEqual(crit['gate_a_departure']['status'], 'INSUFFICIENT_EVIDENCE')
            self.assertNotEqual(q['verdict'], 'QUALIFIED')
            self.assertIn('gate_a_departure', q['insufficient'])



def full(key, actuators, segment, **over):
    """A control or subject record that carries every match key a sealed provider record has (synthetic values)."""
    r = rec(key, actuators, segment)
    r['identity'].update({'generator_sha': 'g' * 40, 'workload': {'load_profile': {'shape': 'steady'}}, 'runtime_image_digest': 'sha256:' + 'i' * 64,
                          'cluster_uid': 'cluster-1', 'release': {'revision': 'r' * 40, 'candidate_sha256': 'c' * 64},
                          'config_hashes': {'gate_sha256': '1' * 64, 'deployment_profile_sha256': '2' * 64, 'phase_policy_digest': '3' * 64,
                                            'targets_config_sha256': '4' * 64, 'safety_policy_sha256': '5' * 64}})
    r['labels']['factory'].update({'cleanup': 'CLEAN'})
    r['verification'] = {'seal_ok': True, 'archive_ok': True}
    for path, v in over.items():
        d = r
        keys = path.split('.')
        for k in keys[:-1]:
            d = d[k]
        d[keys[-1]] = v
    return r


class TestHealthyControlMatching(unittest.TestCase):
    """QUALIFY-HEALTHY-CONTROL-PROTOCOL section 3 in the provider: keys before statistics, exclusion by keys only."""

    def gov(self, contracts=None):
        return {'science_policy': {'policy_id': 'p', 'status': 'PROPOSED', 'adopted': False},
                'frozen_qualify_contracts': contracts or {}, 'calibration_registry': {'calibrations': 0}}

    def test_a_mismatched_control_is_excluded_and_unrecorded_keys_are_named(self):
        ga = gate_a()
        ctl_recs = [full('c%d' % i, [], s) for i, s in enumerate(ga)]
        ctl_recs[1] = full('c1', [], ga[1], **{'identity.runtime_image_digest': 'sha256:' + 'z' * 64})     # another release image
        subject = full('f', ['F-X'], judged())
        recs = ctl_recs + [subject]
        by_key = {r['record_key']: r for r in recs}
        m = dp.control_match(subject, ctl_recs[0])
        self.assertTrue(m['match'])
        self.assertIn('M6 host (CPU model, vCPUs, memory, kernel, container runtime, free-memory band)', m['unverified'])
        self.assertEqual(dp.control_match(subject, ctl_recs[1])['mismatch'], ['M2 runtime image digest'])
        c, g = dp.gate_criterion(subject, self.gov(), dp.gate_a_controls(recs), by_key)
        self.assertEqual([x['control'] for x in g['control_matches'] if not x['match']], ['c1'])
        self.assertEqual(sorted(g['gate_a_segments']), sorted(s['evidence_id'] for s in (ga[0], ga[2])))   # excluded before the statistic
        self.assertIn('excluded on match keys before any statistic: c1 (M2 runtime image digest)', c['explanation'])
        self.assertIn('not verifiable from the sealed records', c['explanation'])
        self.assertEqual(c['status'], 'INSUFFICIENT_EVIDENCE')
        with gate_on():
            c, _ = dp.gate_criterion(subject, self.gov(), dp.gate_a_controls(recs), by_key)
        self.assertEqual(c['status'], 'INSUFFICIENT_EVIDENCE')                  # unverified keys: never PASS

    def test_a_key_absent_on_either_side_is_unverified_never_equal(self):
        a, b = full('a', [], judged()), full('b', [], judged())
        del b['identity']['cluster_uid']
        b['verification']['seal_ok'] = False
        m = dp.control_match(a, b)
        self.assertIn('M5 cluster uid', m['unverified'])
        self.assertIn('M8 seal', m['mismatch'])
        self.assertFalse(m['match'])

    def test_the_frozen_contracts_pinned_line_is_read_by_its_sha256(self):
        import hashlib
        import json
        import tempfile
        line = 'gate_a_departure.v1 statistic=lograte length_s=120.0'
        raw = json.dumps({'checks': [{'id': 'G1', 'tolerance_ref': line}, {'id': 'E1', 'tolerance_ref': 'other'}]}).encode()
        sha = hashlib.sha256(raw).hexdigest()
        gov = self.gov({'F99': sha})
        self.assertEqual(dp.pinned_gate_line('F01', gov, None), (None, None))           # nothing frozen: nothing changes
        self.assertIn('was not given', dp.pinned_gate_line('F99', gov, None)[1])
        with tempfile.TemporaryDirectory() as d:
            self.assertIn('is not in', dp.pinned_gate_line('F99', gov, d)[1])
            with open(os.path.join(d, sha + '.json'), 'wb') as f:
                f.write(raw)
            self.assertEqual(dp.pinned_gate_line('F99', gov, d), (line, None))
            with open(os.path.join(d, sha + '.json'), 'wb') as f:
                f.write(raw + b' ')
            self.assertIn('does not hash', dp.pinned_gate_line('F99', gov, d)[1])


if __name__ == '__main__':
    sys.path.insert(0, HERE)
    unittest.main()
