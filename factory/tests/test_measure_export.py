"""Tests for the B3 sealed-stage measurement exporter (stdlib unittest).

Synthetic sealed stages are built in a tempdir; the V1 replay test reads (bounded, read-only) the first 5 sealed V1 E2 stages that
derive.v1_stage_inputs accepts under ~/day9-live-roots/LOCAL-RESEARCH-V1 and is skipped when that tree is absent.

  nice -n 19 python3 -I -B factory/tests/test_measure_export.py
"""
import glob
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import derive  # noqa: E402
from factory import measure_export as mx  # noqa: E402
from factory.iface import world as iworld  # noqa: E402
sys.path.append(os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))), 'tools', 'check'))
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

V1_ROOTS = os.path.join(os.path.expanduser('~'), 'day9-live-roots', 'LOCAL-RESEARCH-V1')
WP = {'schema': 'odys.factory.v2.world-profile.v2', 'sha256': 'a' * 64}
MEASURED = '2027-01-01T00:00:00Z'
T0 = 1792784700.0  # 2026-10-23T19:45:00Z


def _rfc(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


def _series(metric, start, n, step, fn):
    return {'metric': metric, 'values': [[start + i * step, str(fn(i))] for i in range(n)]}


BORN_TARGET = {'instance': '10.0.0.1:8080', 'job': 'arena-node'}


def _write_stage(root, faulted=True, family_actuator='F-SERVICE-LATENCY', queue_counters=False, born_value=0, scrape_from=0,
                 born_labels=None, scrape_skip=()):
    """A tiny sealed stage: lr-case-x/episodes/P00000N under root. Returns the stage dir."""
    stage = os.path.join(root, 'lr-case-x', 'episodes', 'P000002' if faulted else 'P000001')
    files = {}
    b0, onset, obs_end = T0 + 3.0, T0 + 200.0, T0 + 300.0
    phases = {'policy_digest': 'p' * 64, 'policy': {}, 'baseline': {'start': _rfc(b0)}, 'observation': {'end': _rfc(obs_end)},
              'episode_end': _rfc(obs_end)}
    tgt = {'service': 'svc-002', 'slot': 'd0'}
    if faulted:
        phases['faults'] = [{'applied_at': _rfc(onset)}]
    files['run/dataset/ep.json'] = {'episode_id': 'ep-1', 'scenario_shape': 'E2' if faulted else 'E1', 'phases': phases}
    files['plan/targets.json'] = {'episode': {'faults': {family_actuator: tgt} if faulted else {}, 'world': {'regime': 'small_sparse', 'seed': 7}}}
    n, step = 80, 5.0
    files['prometheus-export/SUMMARY.json'] = {'start': T0, 'end': T0 + (n - 1) * step, 'step_s': 5}
    # Physically consistent counters (iface 1.7: a window's histogram +Inf is its requests): svc-002 restarts at sample 30 (every
    # counter of the process resets together): 2xx +3 / step, 5xx +1 every 4 steps; svc-001 is first scraped at T0+10 (born
    # mid-segment, first value born_value) with +2 / step. Each histogram is the same observations by le.
    c = lambda i: i if i < 30 else i - 30  # noqa: E731
    files['prometheus-export/http_requests_total.json'] = {'data': {'result': [
        _series({'service': 'svc-002', 'status': '200'}, T0, n, step, lambda i: c(i) * 3),
        _series({'service': 'svc-002', 'status': '500'}, T0, n, step, lambda i: c(i) // 4),
        _series(dict({'service': 'svc-001', 'status': '200'}, **(BORN_TARGET if born_labels is None else born_labels)), T0 + 10, n - 2, step,
                lambda i: born_value + i * 2)]}}
    files['prometheus-export/http_request_duration_seconds_bucket.json'] = {'data': {'result': [
        _series({'service': 'svc-002', 'le': '0.1'}, T0, n, step, lambda i: c(i)),
        _series({'service': 'svc-002', 'le': '0.5'}, T0, n, step, lambda i: c(i) * 2),
        _series({'service': 'svc-002', 'le': '+Inf'}, T0, n, step, lambda i: c(i) * 3 + c(i) // 4)] + [
        _series(dict({'service': 'svc-001', 'le': le}, **(BORN_TARGET if born_labels is None else born_labels)), T0 + 10, n - 2, step,
                lambda i, k=k: born_value + i * k)
        for le, k in (('0.1', 1), ('0.5', 2), ('+Inf', 2))]}}
    files['prometheus-export/datastore_ops_total.json'] = {'data': {'result': [
        _series({'service': 'svc-002', 'datastore_slot': 'd0'}, T0, n, step, lambda i: i * 5)]}}
    files['prometheus-export/datastore_duration_seconds_bucket.json'] = {'data': {'result': [
        _series({'service': 'svc-002', 'datastore_slot': 'd0', 'le': 'Inf'}, T0, n, step, lambda i: i * 5)]}}
    files['prometheus-export/queue_depth.json'] = {'data': {'result': [
        _series({'service': 'svc-002', 'queue_slot': 'd0'}, T0, n, step, lambda i: i % 3)]}}
    if queue_counters:
        files['prometheus-export/queue_consume_duration_seconds_count.json'] = {'data': {'result': [
            _series({'service': 'svc-002', 'queue_slot': 'd0'}, T0, n, step, lambda i: i * 2)]}}
        files['prometheus-export/queue_consume_duration_seconds_sum.json'] = {'data': {'result': [
            _series({'service': 'svc-002', 'queue_slot': 'd0'}, T0, n, step, lambda i: i * 0.1)]}}
    files['prometheus-export/SCRAPE-TIMESTAMPS.json'] = {'data': {'result': [
        {'metric': dict(BORN_TARGET), 'values': [[T0 + i * step, str(T0 + i * step + (0.5 if i == 20 else 0.0))]
                                                 for i in range(scrape_from, n) if i not in scrape_skip]}]}}
    sums = []
    for rel, obj in sorted(files.items()):
        p = os.path.join(stage, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        raw = json.dumps(obj, sort_keys=True).encode()
        with open(p, 'wb') as f:
            f.write(raw)
        sums.append('%s  %s\n' % (hashlib.sha256(raw).hexdigest(), rel))
    with open(os.path.join(stage, 'SHA256SUMS'), 'w') as f:
        f.writelines(sums)
    return stage


REFUSED_V1 = []  # (stage, reason): stages derive accepts and the exporter refuses (a used export is missing)


def _v1_stages(k=5):
    """The first k sealed V1 E2 stages (sorted) that derive.v1_stage_inputs AND export_stage accept. A stage derive accepts but the
    exporter refuses is recorded in REFUSED_V1; the only admissible reason is a missing used export (derive reads it as zeros)."""
    out = []
    for st in sorted(glob.glob(os.path.join(V1_ROOTS, '*', 'episodes', 'P000002')))[:60]:
        try:
            want = derive.v1_stage_inputs(st)[0]
        except (derive.DerivationError, OSError, KeyError, ValueError):
            continue
        try:
            mx.export_stage(st)
        except mx.ExportError as e:
            REFUSED_V1.append((st, str(e)))
            continue
        out.append((st, want))
        if len(out) == k:
            break
    return out


class SyntheticStage(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='mx-test-')
        self.stage = _write_stage(self.tmp)

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def test_reproduces_derive_and_values(self):
        seg, ident = mx.export_stage(self.stage)
        self.assertEqual(seg, derive.v1_stage_inputs(self.stage)[0])
        self.assertEqual(seg['phase'], 'pre_injection')
        self.assertEqual(seg['evidence_id'], 'lr-case-x/episodes/P000002#pre_injection')
        # grid [T0+5, onset-5 = T0+195] step 5: 38 windows.
        self.assertEqual((seg['start'], seg['end'], len(seg['target']['requests'])), (T0 + 5, T0 + 195, 38))
        # the reset at sample 30 contributes 0, never a negative increase; every other window is +3 (2xx) on the target.
        # window i ends at sample s = i + 2; the 5xx counter c(s) // 4 restarts with the process at s = 30
        c = lambda x: x if x < 30 else x - 30  # noqa: E731
        err = [0.0 if i + 2 == 30 else float(c(i + 2) // 4 - c(i + 1) // 4) for i in range(38)]
        self.assertEqual(seg['target']['errors'], err)
        self.assertEqual(seg['target']['requests'], [(0.0 if i == 28 else 3.0) + err[i] for i in range(38)])
        # the restart window contributes 0 in every bucket too; +Inf is the requests' sum (iface 1.7)
        self.assertEqual(seg['latency']['target'], {'0.1': 37.0, '0.5': 74.0, '+Inf': sum(seg['target']['requests'])})
        for w, r in zip(seg['latency_windows']['target'], seg['target']['requests']):
            self.assertEqual(w['+Inf'], r)
        self.assertNotIn('slot', seg)  # F02 is a target-series family
        self.assertEqual(sorted(seg['scrape']['gaps_s']), sorted([5.0] * 36 + [5.5, 4.5]))
        self.assertEqual(ident['family'], 'F02')
        self.assertEqual(set(ident['files_read']), {'run/dataset/ep.json', 'plan/targets.json', 'prometheus-export/SUMMARY.json',
                                                    'prometheus-export/http_requests_total.json',
                                                    'prometheus-export/http_request_duration_seconds_bucket.json',
                                                    'prometheus-export/datastore_ops_total.json',
                                                    'prometheus-export/datastore_duration_seconds_bucket.json',
                                                    'prometheus-export/queue_depth.json', 'prometheus-export/SCRAPE-TIMESTAMPS.json'})

    def test_slot_and_queue_families_reproduce_derive(self):
        for act in ('F-PG-LOCK-CONTENTION', 'F-KAFKA-CONSUMER-SLOWDOWN'):
            root = tempfile.mkdtemp(prefix='mx-fam-', dir=self.tmp)
            st = _write_stage(root, family_actuator=act, queue_counters=True)
            seg, _ = mx.export_stage(st)
            self.assertEqual(seg, derive.v1_stage_inputs(st)[0], act)
            self.assertIn('slot' if act == 'F-PG-LOCK-CONTENTION' else 'queue', seg)

    def test_deterministic(self):
        a = mx.export_stage(self.stage)
        b = mx.export_stage(self.stage)
        self.assertEqual(json.dumps(a, sort_keys=True), json.dumps(b, sort_keys=True))
        w1 = mx.world_measurement([a], WP, 'mx-synthetic', 'healthy_episode', namespace='arena-ep-x', measured_at=MEASURED)
        w2 = mx.world_measurement([b], WP, 'mx-synthetic', 'healthy_episode', namespace='arena-ep-x', measured_at=MEASURED)
        self.assertEqual(w1, w2)
        self.assertEqual(w1['schema'], 'odys.factory.v2.world-measurement.v1')
        self.assertEqual(iworld.validate_measurement(w1), [])
        seg = w1['segments'][0]
        self.assertTrue(seg['start'].endswith('Z') and seg['end'].endswith('Z'))
        self.assertEqual(seg['histogram_bounds_s'], {'target': [0.1, 0.5], 'namespace': [0.1, 0.5]})
        self.assertEqual(seg['sha256'], a[0]['sha256'])

    def test_tampered_file_refused(self):
        p = os.path.join(self.stage, 'prometheus-export', 'http_requests_total.json')
        with open(p, 'ab') as f:
            f.write(b' ')
        with self.assertRaisesRegex(mx.ExportError, 'sha256'):
            mx.export_stage(self.stage)

    def test_unlisted_file_refused(self):
        p = os.path.join(self.stage, 'prometheus-export', 'queue_consume_duration_seconds_count.json')
        with open(p, 'w') as f:
            f.write('{}')
        with self.assertRaisesRegex(mx.ExportError, 'not listed'):
            mx.export_stage(self.stage)

    def test_unsealed_refused(self):
        os.remove(os.path.join(self.stage, 'SHA256SUMS'))
        with self.assertRaisesRegex(mx.ExportError, 'not sealed'):
            mx.export_stage(self.stage)

    def test_read_bound_refused(self):
        with self.assertRaisesRegex(mx.ExportError, 'read bound'):
            mx.export_stage(self.stage, max_bytes=1024)

    def test_interval_never_reaches_post_injection(self):
        with self.assertRaisesRegex(mx.ExportError, 'post-injection'):
            mx.export_stage(self.stage, interval=(T0 + 10, T0 + 260))
        seg, _ = mx.export_stage(self.stage, interval=(T0 + 12, T0 + 100))
        self.assertEqual((seg['start'], seg['end']), (T0 + 15, T0 + 100))

    def test_explicit_target_must_be_the_fault_target(self):
        with self.assertRaisesRegex(mx.ExportError, 'not the stage fault target'):
            mx.export_stage(self.stage, target={'service': 'svc-001'})

    def test_healthy_stage(self):
        root = tempfile.mkdtemp(prefix='mx-e1-', dir=self.tmp)
        st = _write_stage(root, faulted=False)
        with self.assertRaisesRegex(mx.ExportError, 'names no fault target'):
            mx.export_stage(st)
        seg, ident = mx.export_stage(st, target={'service': 'svc-002', 'slot': 'd0', 'family': 'F04'})
        self.assertEqual(seg['phase'], 'healthy_episode')
        self.assertEqual(seg['evidence_id'], 'lr-case-x/episodes/P000001#healthy_episode')
        self.assertEqual((seg['start'], seg['end']), (T0 + 5, T0 + 300))
        self.assertIn('slot', seg)
        self.assertEqual(seg['slot']['ops'], [5.0] * 59)
        self.assertIsNone(ident['onset_at'])
        rec = mx.world_measurement([(seg, ident)], WP, 'mx-e1', 'healthy_episode', namespace='arena-ep-x', measured_at=MEASURED)
        self.assertEqual(iworld.validate_measurement(rec), [])
        # the slot histogram carries only le=+Inf: a count, no resolution, so it is left out of the I1 segment
        self.assertNotIn('slot', rec['segments'][0]['latency'])
        self.assertEqual(rec['segments'][0]['slot'], seg['slot'])

    def test_world_measurement_refuses_duplicates(self):
        e = mx.export_stage(self.stage)
        with self.assertRaises(mx.ExportError):
            mx.world_measurement([e, e], WP, 'mx-dup', 'healthy_episode', namespace='arena-ep-x', measured_at=MEASURED)
        with self.assertRaises(mx.ExportError):  # no namespace in the manifest and none given
            mx.world_measurement([e], WP, 'mx-ns', 'healthy_episode', measured_at=MEASURED)


class BornMidSegment(unittest.TestCase):
    """iface 1.7: a series first scraped mid-segment was created by its first observation, so its first value is increase (it
    keeps each window's requests equal to its histogram +Inf); derive.v1_stage_inputs drops it (the documented difference)."""

    def test_first_sample_counts(self):
        tmp = tempfile.mkdtemp(prefix='mx-born-')
        try:
            st = _write_stage(tmp, born_value=4)
            seg, _ = mx.export_stage(st)
            want = derive.v1_stage_inputs(st)[0]
            # svc-001 first sampled at T0+10 = the end of window 0 ([T0+5, T0+10]): +4 there, otherwise identical to derive
            self.assertEqual(seg['namespace']['requests'][0], want['namespace']['requests'][0] + 4)
            self.assertEqual(seg['namespace']['requests'][1:], want['namespace']['requests'][1:])
            for w, r in zip(seg['latency_windows']['namespace'], seg['namespace']['requests']):
                self.assertEqual(w['+Inf'], r)
        finally:
            shutil.rmtree(tmp)

    def test_inconsistent_export_refused(self):
        tmp = tempfile.mkdtemp(prefix='mx-incons-')
        try:
            st = _write_stage(tmp)
            p = os.path.join(st, 'prometheus-export', 'http_request_duration_seconds_bucket.json')
            obj = json.load(open(p))
            obj['data']['result'] = [x for x in obj['data']['result'] if x['metric']['service'] != 'svc-001']  # requests without histogram
            raw = json.dumps(obj, sort_keys=True).encode()
            with open(p, 'wb') as f:
                f.write(raw)
            sums = os.path.join(st, 'SHA256SUMS')
            rel = 'prometheus-export/http_request_duration_seconds_bucket.json'
            lines = [('%s  %s\n' % (hashlib.sha256(raw).hexdigest(), rel)) if ln.split()[1] == rel else ln for ln in open(sums)]
            with open(sums, 'w') as f:
                f.writelines(lines)
            with self.assertRaisesRegex(mx.ExportError, r'\+Inf (differs|total)'):
                mx.export_stage(st)
        finally:
            shutil.rmtree(tmp)


class BornProof(unittest.TestCase):
    """delta-3 N-6: a series born mid-segment counts from 0 only when its own target was scraped before its first sample."""

    def run_stage(self, **kw):
        tmp = tempfile.mkdtemp(prefix='mx-proof-')
        try:
            return mx.export_stage(_write_stage(tmp, born_value=4, **kw))
        finally:
            shutil.rmtree(tmp)

    def test_prior_scrape_proves_birth(self):
        seg, _ = self.run_stage()  # the target is scraped from T0; svc-001 first appears at T0+10
        self.assertEqual(seg['namespace']['requests'][0], 3.0 + 4.0)

    def test_no_prior_scrape_refused(self):
        with self.assertRaisesRegex(mx.ExportError, 'first value is unknown'):
            self.run_stage(scrape_from=2)  # first scrape at T0+10, the series' own first sample: no earlier proof

    def test_scrape_gap_immediately_before_refused(self):
        # svc-001 is first sampled at T0+10; the target's scrape at T0+5 (the one immediately before) is missing, and the one
        # at T0 is two steps older: the birth is not proven
        with self.assertRaisesRegex(mx.ExportError, 'first value is unknown'):
            self.run_stage(scrape_skip=(1,))

    def test_series_without_instance_or_job_refused(self):
        with self.assertRaisesRegex(mx.ExportError, 'first value is unknown'):
            self.run_stage(born_labels={})

    def test_only_its_own_target_counts(self):
        with self.assertRaisesRegex(mx.ExportError, 'first value is unknown'):
            self.run_stage(born_labels={'instance': '10.0.0.9:8080', 'job': 'arena-node'})  # no scrape of that target at all


class MissingExport(unittest.TestCase):
    """A used export that is missing is refused, not read as zeros."""

    def test_missing_used_export_refused(self):
        tmp = tempfile.mkdtemp(prefix='mx-miss-')
        try:
            st = _write_stage(tmp)
            sums = os.path.join(st, 'SHA256SUMS')
            lines = [ln for ln in open(sums) if 'SCRAPE-TIMESTAMPS' not in ln]
            os.remove(os.path.join(st, 'prometheus-export', 'SCRAPE-TIMESTAMPS.json'))
            with open(sums, 'w') as f:
                f.writelines(lines)
            with self.assertRaisesRegex(mx.ExportError, 'SCRAPE-TIMESTAMPS'):
                mx.export_stage(st)
        finally:
            shutil.rmtree(tmp)


@lab(os.path.isdir(V1_ROOTS))
class V1SealedStages(unittest.TestCase):
    def test_reproduces_v1_stage_inputs_on_5_sealed_stages(self):
        stages = _v1_stages(5)
        self.assertEqual(len(stages), 5, 'fewer than 5 sealed V1 E2 stages accepted by derive.v1_stage_inputs')
        for st, want in stages:
            got, ident = mx.export_stage(st)
            self.assertEqual(got, want, st)
        for st, why in REFUSED_V1:
            # the admissible refusals: a missing used export, or a series born mid-segment with no earlier scrape of its own target
            # (delta-3 N-6: its first value is unknown; derive counts it as no increase)
            self.assertTrue('which the sealed stage does not carry' in why or 'first value is unknown' in why, (st, why))
            rec = mx.world_measurement([(got, ident)], WP, 'v1-replay', 'healthy_episode', namespace=ident.get('namespace') or 'arena-v1')
            self.assertEqual(iworld.validate_measurement(rec), [], st)
            self.assertEqual(json.dumps(got, sort_keys=True), json.dumps(want, sort_keys=True), st)
            self.assertEqual(ident['episode_id'], want['episode_id'])
        sys.stderr.write('\n  V1 stages: %s\n' % ', '.join(os.path.relpath(s, V1_ROOTS) for s, _ in stages))


@lab(os.path.isdir(V1_ROOTS))
class V1Corpus(unittest.TestCase):
    """delta-4 X-1 (reviewer n6corpus): over every sealed V1 E2 stage derive accepts, the strict per-window +Inf == count rule
    refuses exactly the reviewer's 8 stages; the interleave tolerance (|+Inf - count| <= 1 per window and over the segment) refuses
    none for +Inf. (Exact totals would still refuse lr-d2-p61 and lr-d3-p42, each by one observation at a segment boundary.)"""

    STRICT_REFUSED = {'lr-d2-p10', 'lr-d2-p47', 'lr-d2-p61', 'lr-d3-p24', 'lr-d3-p38', 'lr-d3-p41', 'lr-d3-p42', 'lr-d3-p49'}

    def test_corpus(self):
        accepted, strict, tolerant, derive_refused = 0, set(), {}, {}
        for st in sorted(glob.glob(os.path.join(V1_ROOTS, '*', 'episodes', 'P000002')))[:200]:
            try:
                derive.v1_stage_inputs(st)
            except (derive.DerivationError, OSError, KeyError, ValueError) as e:
                derive_refused[st.split(os.sep)[-3]] = str(e)
                continue
            accepted += 1
            case = st.split(os.sep)[-3]
            try:
                mx.export_stage(st, inf_tolerance=0)
            except mx.ExportError as e:
                if '+Inf' in str(e):
                    strict.add(case)
            try:
                mx.export_stage(st)
            except mx.ExportError as e:
                tolerant[case] = str(e)
        sys.stderr.write('\n  V1 corpus: %d stages derive accepts; strict +Inf refusals %d %s; tolerant refusals %s\n'
                         % (accepted, len(strict), sorted(strict), sorted((k, v[-60:]) for k, v in tolerant.items())))
        # 70 with derive before gen-a 126ac10; 69 from it on, where derive (like this exporter) refuses lr-case-p24 for its missing
        # SCRAPE-TIMESTAMPS export instead of reading zero scrape gaps. Nothing else may differ.
        if accepted == 69:
            self.assertIn('lr-case-p24', derive_refused)
            self.assertIn('SCRAPE-TIMESTAMPS', derive_refused['lr-case-p24'])
        else:
            self.assertEqual(accepted, 70)
        self.assertEqual(strict, self.STRICT_REFUSED)
        self.assertFalse([k for k, v in tolerant.items() if '+Inf' in v], tolerant)


if __name__ == '__main__':
    unittest.main()
