"""Candidate rules B1 (absence on a stream the view does not cover is UNOBSERVED) and B2 (hold a remediation when the
freshest fully observed 15 s window is back in band), behind the policy flag odys_brain.candidate (default OFF).

    python3 -I -B apps/odys-brain/tests/test_candidate.py

SYNTHETIC views only. The in-process tests enable the candidate (setUpModule); OFF is tested in fresh processes: the
policy hash, and byte-identity of every sealed record with the frozen Brain 0.3.0 source (git e424cc8e; see FROZEN_SOURCE).
"""
import copy
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
REPO = os.path.dirname(os.path.dirname(APP))
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

import synth  # noqa: E402
import test_sequence as tsq  # noqa: E402
from odys_brain import candidate, decide as dm, sequence as seqmod  # noqa: E402
from odys_brain.common import sha256_bytes, ts  # noqa: E402
from odys_brain.decide import decide  # noqa: E402
from odys_brain.view import View  # noqa: E402
sys.path.append(os.path.join(REPO, 'tools', 'check'))
from lab_data import REASON as LAB_REASON, lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

T0 = synth.T0
FROZEN_POLICY_SHA256 = '13aad5f3a898009bcac35f5bb8270c6bdd67a3a317fc3a74a0c56fe79b7fb7c3'   # Brain 0.3.0 schedule, stop rule on the detector's anomalous points (sustained moderate latency; post-cycle fix item 1, was 4ee032c9..., before 02a69194...)
# The Brain source whose records OFF must reproduce byte for byte: the last commit that changed apps/odys-brain,
# contracts or the committed model authority. Re-pinned from dbc3adc7 after the intended Brain changes since, each
# of which changed the records of these cases: the explanation bundle (3401e896), earned model authority (062ece91,
# 692f3d2d, d2459ab6, 00a13689), the wording follow-ups (934ed215) and the approved terminate_db_connections
# proposal (d86b2061). The Brain's records have been unchanged from d86b2061 to e424cc8e and 0243906c.
# Re-pinned from f861a389 to d8ccc029 for the post-cycle evidence-quality change (robust grading, non-localizing
# signals, metric lock signature, explaining-set grade, sustained moderate latency), judged on the replay regression.
# Re-pinned from d8ccc029 to 1c0b7c42 for a design decision (a QUEUE_CONSUMER_SLOWDOWN leader restarts the slowed
# consumer instead of escalating, F07/F08), judged on the replay regression in both modes.
# A later intended Brain change re-pins this to its commit, with the reason; an unintended one fails here.
FROZEN_SOURCE = '1c0b7c4279ee4aec99fcaa961b1b0d7985ab17c7'
# since 692f3d2d the Brain refuses to run without the committed model authority, so it is archived with the source
FROZEN_ALSO = ('apps/odys-models/MODEL-AUTHORITY.json',)


def _have_commit(rev):
    try:
        return subprocess.run(['git', '-C', REPO, 'cat-file', '-e', rev + '^{commit}'], capture_output=True).returncode == 0
    except OSError:
        return False


FROZEN_PRESENT = _have_commit(FROZEN_SOURCE)     # a clone with the development history (a published export has none)


def setUpModule():
    candidate.enable()


def raw_view(last_err, k8s='covered', first_err=295, fresh=False, stale_at=None):
    ok = bad = 0.0
    s_ok, s_bad, s_ts = [], [], []
    for k in range(1, 145):
        off = 5 * k
        e, g = (10, 10) if first_err <= off <= last_err else (0, 20)
        ok += g
        bad += e
        s_ok.append({'at': synth.iso(T0 + off), 'value': ok})
        s_bad.append({'at': synth.iso(T0 + off), 'value': bad})
        s_ts.append({'at': synth.iso(T0 + off), 'value': T0 + off - (5 if off == stale_at else 0.5)})
    win = {'start': synth.iso(T0, True), 'end': synth.iso(T0 + 720, True)}
    comp = {k: {'status': 'COMPLETE', 'covered': dict(win)} for k in ('logs', 'metrics', 'traces', 'kubernetes')}
    if k8s == 'late':        # collected only over the last 30 s of the window (as in the two live views)
        comp['kubernetes'] = {'status': 'INCOMPLETE', 'covered': {'start': synth.iso(T0 + 690, True), 'end': win['end']}}
    elif k8s == 'absent':
        del comp['kubernetes']
    elif k8s == 'status_only':
        comp['kubernetes'] = {'status': 'COMPLETE'}
    metrics = [{'name': 'http_requests_total', 'service': 'svc-000', 'endpoint': '/work', 'status': '200', 'samples': s_ok},
               {'name': 'http_requests_total', 'service': 'svc-000', 'endpoint': '/work', 'status': '500', 'samples': s_bad}]
    if fresh:
        metrics.append({'name': 'scrape_timestamp_seconds', 'service': 'svc-000', 'samples': s_ts})
    return {'schema_version': 'arena.brainview.v1', 'window': win, 'completeness': comp, 'logs': [], 'traces': [],
            'kubernetes': {'pods': [], 'deployments': [], 'events': []}, 'metrics': metrics}


def mk(raw):
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


def at(off):
    return synth.iso(T0 + off)


def hyp(d, hid):
    return next(h for h in d['hypotheses'] if h['hypothesis_id'] == hid)


def kinds_of(d, ids):
    k = {e['evidence_id']: e['kind'] for e in d['evidence']}
    return {k[i] for i in ids}


def factors(trace):
    """Every applied factor of the gated query kinds, as 'KIND: reason (xF)' strings."""
    return sorted({m for r in trace['rounds'] for u in r['hypothesis_updates']
                   for m in re.findall(r'(?:LOG_SEARCH|K8S_STATUS|TRACE_LOOKUP): [^;]*?\(x[0-9.]+\)', u['reason'])})


def uncover(raw, *streams):
    r = copy.deepcopy(raw)
    for s in streams:
        del r['completeness'][s]
    return r


def run(raw, at_=None):
    return decide(mk(raw), {}, at=at_, data_state='SYNTHETIC', episode_ref='ep-syn')


class TestB1AbsenceVsPresence(unittest.TestCase):
    def test_k8s_absence_neutralized_presence_kept_both_directions(self):
        for scen in ('deploy', 'crash'):
            raw = synth.build(scen)
            cov = factors(run(raw)[1])
            unc = factors(run(uncover(raw, 'kubernetes'))[1])
            absent = [f for f in cov if 'no crash or kill events' in f or 'no rollout of' in f]
            self.assertTrue(absent, scen)                                     # covered: absence counts
            self.assertFalse([f for f in unc if f in absent], scen)            # uncovered: neutralized
            pres = [f for f in cov if f.startswith('K8S_STATUS') and f not in absent]
            self.assertTrue(pres, scen)
            for f in pres:                                                     # presence: kept, x>1 and x<1
                self.assertIn(f, unc, scen)
        self.assertIn('K8S_STATUS: a rollout of svc-002 explains a change better than a spontaneous one (x0.6)',
                      factors(run(uncover(synth.build('deploy'), 'kubernetes'))[1]))
        crash = factors(run(uncover(synth.build('crash'), 'kubernetes'))[1])
        self.assertIn('K8S_STATUS: crash events explain the interruption better (x0.7)', crash)
        self.assertIn('K8S_STATUS: crash/kill events for svc-002 after baseline (x5)', crash)

    def test_log_absence_neutralized_both_directions_presence_kept(self):
        # x2 "5xx have no matching dependency failures" (absence, supporting) and x0.8 "log volume stayed near baseline"
        # (absence, contradicting) vanish when logs are uncovered; x0.4 "5xx are matched by failing dependency
        # operations" and x2.5 "datastore ops failed" (presence) stay
        for scen, absent, present in (('deploy', 'LOG_SEARCH: svc-002 5xx have no matching dependency failures (x2)', None),
                                      ('db', 'LOG_SEARCH: log volume stayed near baseline (x0.8)',
                                       'LOG_SEARCH: svc-001 5xx are matched by failing dependency operations (x0.4)')):
            raw = synth.build(scen)
            cov, unc = factors(run(raw)[1]), factors(run(uncover(raw, 'logs'))[1])
            self.assertIn(absent, cov)
            self.assertNotIn(absent, unc)
            if present:
                self.assertIn(present, cov)
                self.assertIn(present, unc)
                self.assertIn('LOG_SEARCH: 21 of 116 d0 datastore ops failed after onset (x2.5)', unc)

    def test_trace_absence_neutralized_presence_kept(self):
        raw = synth.build('deploy')
        cov, unc = factors(run(raw)[1]), factors(run(uncover(raw, 'traces'))[1])
        for f in ('TRACE_LOOKUP: most failed requests originate in svc-002 itself (x3)',          # absence (x>1)
                  'TRACE_LOOKUP: calls from svc-000 to svc-001 neither fail nor slow down (x0.6)'):  # absence (x<1)
            self.assertIn(f, cov)
            self.assertNotIn(f, unc)
        self.assertIn('TRACE_LOOKUP: failed svc-000 requests follow failing calls to svc-002 (x2)', unc)   # presence

    def test_uncovered_kubernetes_on_the_live_shape(self):
        cov = run(raw_view(500), at(340))[0]
        unc = run(raw_view(500, 'late'), at(340))[0]
        self.assertIn('/kubernetes/events', [e['json_pointer'] for e in cov['evidence']])
        self.assertIn('K8S_STATUS', kinds_of(cov, hyp(cov, 'h-bad-deploy-svc-000')['contradicting_evidence_ids']))
        self.assertNotIn('K8S_STATUS', {e['kind'] for e in unc['evidence']})
        rb = next(a for a in unc['candidate_actions'] if a['kind'] == 'rollback')
        self.assertIn('not covered by the view at the cutoff', rb['rejection_reason'])
        self.assertIn('not covered by the view at this cutoff: kubernetes',
                      next(c['claim'] for c in unc['explanation']['claims'] if c['claim'].startswith('uncertainty')))

    def test_bad_deploy_never_selects_a_rollback_on_an_unobserved_rollout(self):
        lead = {'component': ('service', 'svc-000'), 'mechanism': 'BAD_DEPLOY', 'hypothesis_id': 'h-bad-deploy-svc-000',
                'suspected_component': 'svc-000'}
        out = dm.candidate_actions(mk(raw_view(500, 'late')), T0 + 340, lead)[0]
        self.assertEqual([a['kind'] for a, intent, _ in out if intent == 'SELECT'], ['escalate'])
        self.assertIn('not covered by the view at the cutoff', next(w for a, i, w in out if a['kind'] == 'rollback'))
        cov = dm.candidate_actions(mk(raw_view(500)), T0 + 340, lead)[0]
        self.assertEqual([a['kind'] for a, i, _ in cov if i == 'SELECT'], ['rollback'])


class TestB1CoverageIsCausal(unittest.TestCase):
    def test_only_explicit_intervals_count(self):
        self.assertTrue(mk(raw_view(500)).stream_covered('kubernetes', T0 + 340))
        self.assertFalse(mk(raw_view(500, 'absent')).stream_covered('kubernetes', T0 + 340))
        for t in (130, 340, 700, 720):     # a status without an interval: not coverage, identically at every cutoff
            self.assertFalse(mk(raw_view(500, 'status_only')).stream_covered('kubernetes', T0 + t))
            self.assertFalse(mk(raw_view(500, 'late')).stream_covered('kubernetes', T0 + t))

    def test_a_post_cutoff_completeness_fact_cannot_change_an_earlier_decision(self):
        base = raw_view(500)
        ref = tsq.norm(run(base, at(340))[0])
        for mut in ('end_later_cut', 'status_flip'):
            r = copy.deepcopy(base)
            for k in r['completeness']:
                if mut == 'end_later_cut':        # collection stopped after the cutoff (a fact only known later)
                    r['completeness'][k]['covered']['end'] = synth.iso(T0 + 345, True)
                else:                             # the whole-window status summary flips
                    r['completeness'][k]['status'] = 'INCOMPLETE'
            self.assertEqual(tsq.norm(run(r, at(340))[0]), ref, mut)

    def test_rollout_lookback_before_window_start_is_not_covered(self):
        # onset near 150 s: the 180 s rollout lookback starts before window.start, which no interval in the view covers
        early = run(raw_view(500, first_err=150), at(250))
        self.assertFalse([f for f in factors(early[1]) if f.startswith('K8S_STATUS')])
        late = run(raw_view(500), at(340))
        self.assertTrue([f for f in factors(late[1]) if f.startswith('K8S_STATUS: no rollout')])


class TestB2Hold(unittest.TestCase):
    def run_seq(self, raw):
        seq, ds, trs, probs, out = tsq.run_investigate(mk(raw))
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        return seq, {ts(d['data_cutoff']) - T0: d for d in ds}

    def test_holds_when_freshest_window_is_back_in_band(self):
        d = self.run_seq(raw_view(415))[1][430.0]
        self.assertEqual(d['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertTrue(d['outcome']['refusal_reason'].startswith('remediation held, awaiting confirmation'))
        self.assertIn('over (%s, %s]' % (at(415), at(430)), d['outcome']['refusal_reason'])
        self.assertFalse([a for a in d['candidate_actions'] if a['status'] == 'SELECTED'])

    def test_does_not_hold_while_still_out_of_band(self):
        self.assertEqual(self.run_seq(raw_view(430))[1][430.0]['outcome']['kind'], 'RECOMMEND')

    def test_never_at_detection_nor_at_the_final_decision(self):
        self.assertEqual(self.run_seq(raw_view(415))[1][310.0]['outcome']['kind'], 'RECOMMEND')
        seq, ds = self.run_seq(raw_view(655))          # the freshest window is clean exactly at the final cutoff
        last = ds[max(ds)]
        self.assertEqual((max(ds), last['sequence']['final'], seq['final_reason']),
                         (670.0, True, 'REASSESSMENT_BUDGET_EXHAUSTED'))
        self.assertEqual(last['outcome']['kind'], 'RECOMMEND')
        self.assertNotIn('remediation held', last['outcome']['refusal_reason'] or '')
        alone = run(raw_view(415), at(430))[0]
        self.assertNotIn('remediation held', alone['outcome']['refusal_reason'] or '')

    def signal(self, view, off):
        return view.prefix(T0 + off).signals(T0 + off)[('http_err', 'svc-000')]

    def test_freshest_window_never_reads_after_the_cutoff(self):
        raw = raw_view(415)
        v = mk(raw)
        val, info = v.fresh_window(self.signal(v, 430), T0 + 430)
        self.assertEqual((val, info['reason'], info['from'], info['to']), (0.0, 'FULLY_OBSERVED', T0 + 415, T0 + 430))
        planted = copy.deepcopy(raw)
        for m in planted['metrics']:
            for s in m['samples']:
                if ts(s['at']) > T0 + 430 and m.get('status') == '500':
                    s['value'] += 1000
        self.assertEqual(mk(planted).fresh_window(self.signal(v, 430), T0 + 430), (val, info))

        def strip(d):
            return (d['outcome']['kind'], d['outcome']['refusal_reason'],
                    [(x['kind'], x['status'], x['rejection_reason']) for x in d['candidate_actions']])
        self.assertEqual(strip(self.run_seq(raw)[1][430.0]), strip(self.run_seq(planted)[1][430.0]))

    def test_window_not_fully_observed_or_not_fresh_is_not_used(self):
        raw = raw_view(415)
        for m in raw['metrics']:
            if m['status'] == '500':
                m['samples'] = [s for s in m['samples'] if ts(s['at']) != T0 + 415]
        v = mk(raw)
        self.assertEqual(v.fresh_window(self.signal(v, 430), T0 + 430)[1]['reason'], 'NOT_FULLY_OBSERVED')
        lead = {'mechanism': 'ERROR_RATE', 'component': ('service', 'svc-000')}
        self.assertIsNone(dm.remediation_hold(v, {'signals': v.prefix(T0 + 430).signals(T0 + 430)}, T0 + 430, lead,
                                              {'kind': 'restart'}))
        gap = raw_view(415)
        for m in gap['metrics']:
            m['samples'] = [s for s in m['samples'] if ts(s['at']) <= T0 + 430]
        vg = mk(gap)
        self.assertEqual(vg.fresh_window(self.signal(vg, 430), T0 + 445.5)[1]['reason'], 'NO_FRESH_SAMPLE')
        # the view's own scrape-freshness record: FRESH at both ends is used; STALE at the window end is not
        vf = mk(raw_view(415, fresh=True))
        self.assertEqual(vf.fresh_window(self.signal(vf, 430), T0 + 430)[1]['reason'], 'FULLY_OBSERVED')
        vs = mk(raw_view(415, fresh=True, stale_at=430))
        self.assertEqual(vs.fresh_window(self.signal(vs, 430), T0 + 430)[1]['reason'], 'NOT_FRESH')
        v2 = mk(raw_view(415))
        det2 = {'signals': v2.prefix(T0 + 430).signals(T0 + 430)}
        self.assertIsNone(dm.remediation_hold(v2, det2, T0 + 430, lead, {'kind': 'escalate'}))
        self.assertIsNotNone(dm.remediation_hold(v2, det2, T0 + 430, lead, {'kind': 'restart'}))


class TestPolicyFlag(unittest.TestCase):
    def test_on_hashes_the_rules_into_a_new_policy(self):
        self.assertTrue(candidate.ON)
        self.assertEqual(seqmod.SCHEDULE['candidate'], seqmod.CANDIDATE_ID)
        self.assertEqual(seqmod.POLICY_SHA256, seqmod.contracts.sha256_obj(seqmod.SCHEDULE))
        self.assertNotEqual(seqmod.POLICY_SHA256, FROZEN_POLICY_SHA256)
        self.assertEqual(dm.VERSION, candidate.CANDIDATE_VERSION)

    def test_off_policy_hash_is_the_frozen_one(self):
        p = subprocess.run([sys.executable, '-I', '-B', '-c', 'import sys; sys.path.insert(0, %r); from odys_brain import '
                            'sequence, candidate, VERSION; print(sequence.POLICY_SHA256, candidate.ON, VERSION)' % APP],
                           capture_output=True, text=True, check=True)
        self.assertEqual(p.stdout.split(), [FROZEN_POLICY_SHA256, 'False', '0.3.0'])

    @lab(FROZEN_PRESENT)
    def test_off_every_record_is_byte_identical_to_the_frozen_brain(self):
        tmp = tempfile.mkdtemp(prefix='b1b2-off-')
        self.addCleanup(shutil.rmtree, tmp)
        arch = subprocess.run(['git', '-C', REPO, 'archive', FROZEN_SOURCE, 'apps/odys-brain', 'contracts'] + list(FROZEN_ALSO),
                              capture_output=True)
        if arch.returncode != 0:
            self.skipTest(LAB_REASON)
        frozen = os.path.join(tmp, 'frozen')
        os.makedirs(frozen)
        subprocess.run(['tar', '-x', '-C', frozen], input=arch.stdout, check=True)
        cases = {'b2': raw_view(415), 'b1': raw_view(500, 'late'), 'crash': uncover(synth.build('crash'), 'kubernetes'),
                 'logs': uncover(synth.build('db'), 'logs')}
        for name, raw in cases.items():
            vp = os.path.join(tmp, name + '.brainview.json')
            with open(vp, 'wb') as f:
                f.write(synth.dumps(raw))
            outs = []
            for tag, brain in (('frozen', os.path.join(frozen, 'apps', 'odys-brain', 'brain.py')),
                               ('off', os.path.join(APP, 'brain.py'))):
                o = os.path.join(tmp, '%s-%s' % (name, tag))
                subprocess.run([sys.executable, '-I', '-B', brain, 'investigate', '--brainview', vp, '--sha256',
                                sha256_bytes(synth.dumps(raw)), '--episode-ref', 'ep-syn', '--data-state', 'SYNTHETIC',
                                '--source-sha', '0' * 40, '--out', o], capture_output=True, check=True)
                files = {}
                for d, _, fs in os.walk(o):
                    for f in fs:
                        if f != 'run.json':           # the unsealed sidecar carries wall-clock values
                            with open(os.path.join(d, f), 'rb') as fh:
                                files[os.path.relpath(os.path.join(d, f), o)] = fh.read()
                outs.append(files)
            self.assertTrue(outs[0], name)
            self.assertEqual(sorted(outs[0]), sorted(outs[1]), name)
            for k in outs[0]:
                self.assertEqual(outs[0][k], outs[1][k], '%s %s' % (name, k))


if __name__ == '__main__':
    unittest.main(verbosity=1)
