"""End to end on a fake cluster: the live remediation loop (apps/odys-cli/live_loop.py) on SYNTHETIC live views.

    python3 -I -B -m unittest discover -s factory/tests -p test_live_loop_e2e.py

TEST FIXTURES, SIMULATED EXECUTION: the live lane is written here as arena-gate writes it (<lane root>/<episode>/
live-NNNN.brainview.json 0444 and one LIVE-INDEX.jsonl line {seq, window, file, sha256} per view) from the Brain test
suite's SYNTHETIC worlds (apps/odys-brain/tests/synth.py); the cluster is executor.FakeClusterView and the executor
executor.FakeExecutor; the clock is injected and advanced by the loop's own sleep. Real: the Brain (sequence mode, the
loop's brain-step run in this process), governance with its persistent state, the connector Engine, the approvals root
(answered as `odys approve|deny` does) and the loop itself. No cluster, no kubectl.
"""
import contextlib
import copy
import hashlib
import io
import json
import os
import shutil
import stat
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
for p in (REPO, HERE, os.path.join(REPO, 'apps', 'odys-cli'), os.path.join(REPO, 'apps', 'odys-brain', 'tests')):
    if p not in sys.path:
        sys.path.insert(0, p)

import live_loop  # noqa: E402
import synth  # noqa: E402
import test_governance as tg  # noqa: E402  (its connector fixtures: owned namespace, workloads, pinned executor inputs)
from factory import common, governance as gv  # noqa: E402
from factory.connector import approvals as appr, engine as eng, executor as ex  # noqa: E402

tc = tg.tc
LAG_S = 2            # a view is on disk this long after its cutoff
POLL_S = 5


class Clock:
    def __init__(self, t):
        self.t = float(t)

    def __call__(self):
        return self.t


class LoopE2E(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-live-loop-e2e-')
        self.addCleanup(shutil.rmtree, self.d, ignore_errors=True)
        self.home = os.path.join(self.d, 'cluster')
        self.paths = live_loop.cluster_paths(self.home)
        for k in ('home', 'connector', 'connector_state', 'lane_root'):
            os.makedirs(self.paths[k], mode=0o700, exist_ok=True)
            os.chmod(self.paths[k], 0o700)
        self.approvals_root = os.path.join(self.d, 'approvals')
        self.store = os.path.join(self.d, 'store')
        os.makedirs(self.store, mode=0o700)
        self.out = os.path.join(self.d, 'post-seal', 'campaign-x', 'live')

    # ---- the fake cluster and its connector
    def connector(self, ep):
        ns = 'arena-' + ep.lower()
        op = self.paths['connector']
        kubeconfig, kubectl = os.path.join(op, 'executor-kubeconfig.json'), os.path.join(op, 'kubectl')
        tc.wt(kubeconfig, tc.token_kubeconfig(iat=int(self.clock()) - 60))   # fixture: never used (FakeExecutor)
        os.chmod(kubeconfig, 0o600)
        tc.wt(kubectl, '#!/bin/sh\nexit 99\n')
        os.chmod(kubectl, 0o755)
        envp = os.path.join(op, 'ENV.json')
        tc.wj(envp, tc.env(now=int(self.clock())))
        self.audit_dir = os.path.join(op, 'interventions')
        cfg = {'schema': eng.CONFIG_SCHEMA, 'principal': live_loop.PRINCIPAL, 'environment_path': envp,
               'executor': {'kind': 'kubectl', 'context': 'kind-test-fixture', 'kubeconfig': kubeconfig,
                            'kubeconfig_sha256': common.sha256_file(kubeconfig), 'kubectl': kubectl,
                            'kubectl_sha256': common.sha256_file(kubectl)},
               'factory_store': self.store, 'intervention_audit_dir': self.audit_dir}
        tc.wj(self.paths['connector_config'], cfg)
        os.chmod(self.paths['connector_config'], 0o600)
        self.cluster = ex.FakeClusterView({ns: copy.deepcopy(tc.OWNED)}, {ns + '/deployment/svc-002': tc.wl(),
                                                                         ns + '/deployment/svc-001': tc.wl()})
        self.fake = ex.FakeExecutor(os.path.join(op, 'escalations'), clock=self.clock)
        conflicts = eng.Conflicts(v1_lock='/fixture/v1/WRITER.lock', v2_lock='/fixture/v2/WRITER.lock',
                                  v2_store=os.path.join(op, 'v2store'), lock_holders=lambda p: [])
        return gv.ConnectorBinding(self.paths['connector_state'], self.paths['connector_config'], cluster=self.cluster,
                                   executor_factory=lambda cfg, d: self.fake, measure=lambda req, plan, xr: None,
                                   conflicts=conflicts)

    # ---- the live lane, as arena-gate writes it
    def put_view(self, ep, seq, end):
        live = os.path.join(self.paths['lane_root'], ep)
        raw = synth.dumps(synth.live_view(self.world, end))
        name = 'live-%04d.brainview.json' % seq
        p = os.path.join(live, name)
        with open(p, 'xb') as f:
            f.write(raw)
        os.chmod(p, 0o444)
        line = {'seq': seq, 'window': {'start': synth.whole(synth.T0), 'end': synth.whole(end)}, 'file': name,
                'sha256': hashlib.sha256(raw).hexdigest()}
        with open(os.path.join(live, 'LIVE-INDEX.jsonl'), 'a') as f:
            f.write(json.dumps(line) + '\n')
        os.chmod(os.path.join(live, 'LIVE-INDEX.jsonl'), 0o600)

    def run_loop(self, ep, scenario, buckets, mode='auto', answer=None, stop_after_s=20, lane_idle_s=60,
                 drop_events=False, start_early_s=0):
        """Run the loop over the views at the ends of `buckets`; answer(h, clock) answers a pending approval (once)."""
        self.world = synth.build(scenario)
        if drop_events:
            self.world['kubernetes']['events'] = []
        ends = [synth.bucket_at(k) for k in buckets]
        self.clock = Clock(ends[0] + LAG_S - POLL_S - start_early_s)   # start_early_s: the lane dir long before its first view
        binding = self.connector(ep)
        live = os.path.join(self.paths['lane_root'], ep)
        st = {'next': 0, 'answered': False}
        ap = appr.Approvals(self.approvals_root)

        def sleep(s):
            if not os.path.isdir(live):              # the episode begins after the loop started
                os.makedirs(live, mode=0o700)
            self.clock.t += s
            while st['next'] < len(ends) and self.clock() >= ends[st['next']] + LAG_S:
                self.put_view(ep, st['next'] + 1, ends[st['next']])
                st['next'] += 1
            if answer and not st['answered']:
                pend = ap.pending(self.clock())
                if pend:
                    answer(pend[0]['decision_hash'], self.clock())   # `odys approve|deny <hash>`, as this OS user
                    st['answered'] = True
            if stop_after_s is not None and st['next'] == len(ends) and self.clock() >= ends[-1] + LAG_S + stop_after_s:
                open(os.path.join(self.out, live_loop.STOP_FILE), 'a').close()

        sealed, real = [], gv.Governor.govern

        def govern(g, decision, trace=None, live_dir=None):
            # the decision governance reads is the sealed file (written once, 0444), on disk before the ledger entry
            f = [os.path.join(r, 'decision.json') for r, _, n in os.walk(os.path.join(self.out, ep)) if 'decision.json' in n]
            mine = [p for p in f if common.read_json(p).get('decision_id') == decision['decision_id']]
            ok = len(mine) == 1 and stat.S_IMODE(os.lstat(mine[0]).st_mode) == 0o444 and \
                common.read_json(mine[0]) == decision
            sealed.append((decision['decision_id'], ok, len(g.ledger.entries)))
            return real(g, decision, trace, live_dir=live_dir)

        def brain(argv, log):
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf), contextlib.redirect_stderr(buf):
                rc = live_loop.brain_step_main(argv[argv.index('brain-step') + 1:])
            with open(log, 'w') as f:
                f.write(buf.getvalue())
            return rc, 0.0

        argv = ['--cluster-home', self.home, '--store', self.store, '--lane-root', self.paths['lane_root'], '--out', self.out,
                '--campaign', 'campaign-x', '--mode', mode, '--poll-s', str(POLL_S), '--lane-idle-s', str(lane_idle_s),
                '--no-models']
        env = {appr.ROOT_ENV: self.approvals_root, 'PATH': os.environ.get('PATH', '')}
        with mock.patch.object(gv.Governor, 'govern', govern):
            rc = live_loop.main(argv, clock=self.clock, sleep=sleep, binding=binding, brain=brain, env=env,
                                out=io.StringIO())
        p = os.path.join(self.out, ep, live_loop.LIVE_LOOP)
        self.assertEqual(stat.S_IMODE(os.lstat(p).st_mode), 0o444)
        s = common.read_json(p)
        self.check_record(s, ep, mode, sealed)
        return rc, s

    def check_record(self, s, ep, mode, sealed):
        self.assertEqual((s['schema'], s['episode_id'], s['namespace'], s['mode'], s['campaign_id']),
                         ('odys.live-loop.v1', ep, 'arena-' + ep.lower(), mode, 'campaign-x'))
        self.assertEqual((s['governance_state'], s['connector_state'], s['intervention_audit_dir'], s['approvals_root']),
                         (self.paths['governance_state'], self.paths['connector_state'], self.audit_dir, self.approvals_root))
        self.assertTrue(sealed and all(ok for _, ok, _ in sealed), sealed)
        # the ledger slice is the governance ledger's own, hash-chained
        led = [json.loads(x) for x in tg.rd(os.path.join(self.paths['governance_state'], gv.LEDGER)).splitlines()]
        self.assertTrue(eng.verify_audit(os.path.join(self.paths['governance_state'], gv.LEDGER))['ok'])
        L = s['ledger']
        self.assertEqual((L['to_seq'], L['head_sha256_after']), (led[-1]['seq'], led[-1]['sha256']))
        self.assertEqual(L['head_sha256_before'], led[L['from_seq'] - 2]['sha256'] if L['from_seq'] > 1 else eng.GENESIS)
        # every governed decision: sealed file sha256 recorded, one incident for the whole episode, verdict in the ledger
        verdicts = {e['verdict']['decision_id'] for e in led[L['from_seq'] - 1:] if e['kind'] == 'VERDICT'}
        for x in s['decisions']:
            if x['verdict'] != 'NOT_GOVERNED':
                self.assertIn(x['decision_id'], verdicts)
        incs = set()
        for n in sorted(os.listdir(os.path.join(self.out, ep))):
            o = os.path.join(self.out, ep, n, 'OBSERVATION.json')
            if os.path.isfile(o):
                b = common.read_json(o).get('brain') or {}
                if b.get('sequence_index') is not None:
                    incs.add(b['incident_id'])
                    self.assertEqual(b['sealed']['sha256'], common.sha256_file(os.path.join(self.out, ep, b['sealed']['file'])))
        self.assertEqual(incs, {s['incident_id']})
        # decision_sha256 is the sealed decision's content seal: the digest its governance verdict binds and the post-seal
        # live intake verifies (decision_eval_executed.register_live); the file digest is OBSERVATION.json's sealed.sha256
        for x in s['decisions']:
            d = common.read_json(os.path.join(self.out, ep, '%04d' % x['seq'], 'brain', 'decision.json'))
            self.assertEqual(x['decision_sha256'], d['seal']['content_sha256'])
            self.assertEqual(x['decision_sha256'], gv.oc.content_sha256(d))
        hashes = {x['decision_hash'] for x in s['decisions'] if x['decision_hash']}
        self.assertLessEqual(len(hashes), 1, 'one action identity per incident: one decision hash across views')

    def pre_ops(self):
        return [o['op'] for o in self.fake.ops]

    # ---- the cases
    # The synthetic deploy fault starts at bucket 20 and the incident opens at bucket 21; an action is governed only once its
    # effect has been observed for min_effect_observed_s (90 s), so the views run to bucket 27 or later.
    def test_a_low_action_is_executed_once(self):
        rc, s = self.run_loop('ep-e2e-low', 'deploy', range(19, 29), drop_events=True)
        self.assertEqual((rc, s['ended_reason']), (0, 'STOP_REQUESTED'))
        self.assertEqual(self.pre_ops(), ['rollout_restart'])
        [x] = s['executions']
        self.assertEqual((x['action'], x['target']['workload']['name'], x['outcome']), ('restart', 'svc-002', 'SUCCEEDED'))
        pre = os.path.join(self.audit_dir, x['connector_decision_id'].replace(':', '_'), ex.PRE_INTERVENTION)
        self.assertEqual(x['pre_intervention_sha256'], common.sha256_file(pre))
        self.assertEqual(common.read_json(pre)['authority']['tier'], 'LOW')
        verdicts = [(d['verdict'], d['tier'], d['executed']) for d in s['decisions'] if d['decision_hash']]
        self.assertIn(('ALLOWED', 'LOW', True), verdicts)
        first = next(i for i, v in enumerate(verdicts) if v[0] == 'ALLOWED')
        self.assertTrue(all(v[0] == 'REFUSED' for v in verdicts[:first]))      # held until the effect was observed
        self.assertTrue(all(v[0] == 'NOT_GOVERNED' for v in verdicts[first + 1:]))   # one action per episode
        self.assertEqual(s['approvals'], [])

    def test_the_idle_timeout_starts_at_the_first_view_not_at_the_lane_dir(self):
        """Live smoke F03 (2026-12-07): arena-gate creates the lane dir before deploy and warm-up, ~4 min before the first
        view; the loop ended LANE_ENDED after lane_idle_s with 0 decisions. The idle timeout now counts from the first view."""
        rc, s = self.run_loop('ep-e2e-late-first', 'deploy', range(19, 29), drop_events=True, start_early_s=300, lane_idle_s=60)
        self.assertEqual((rc, s['ended_reason']), (0, 'STOP_REQUESTED'))
        self.assertTrue(s['decisions'])
        self.assertEqual(self.pre_ops(), ['rollout_restart'])

    def test_a_recommendation_waiting_for_its_effect_is_re_governed_until_it_expires(self):
        """Live smoke F03 (2026-12-07): the restart was refused only by EFFECT_OBSERVED (90 s wait) and later views graded
        the evidence lower, so no later decision recommended it. A recommendation refused only for the time-based wait is
        re-governed every WAIT_REGOVERN_S until its own expires_at."""
        lp = live_loop.Loop.__new__(live_loop.Loop)
        t = {'now': 100.0}
        calls = []
        lp.clock, lp.say, lp.executed = (lambda: t['now']), (lambda m: None), None
        lp.waiting = {'args': (19, {'decision_id': 'd19'}, {}, 'sha', 'vsha'), 'last': 100.0, 'expires': 130.0}

        def govern(*args, again=False):
            calls.append((t['now'], args[1]['decision_id'], again))
            return {'result': 'REFUSED'}
        lp.govern = govern
        for now in (102, 105, 107, 110, 125, 131, 140):
            t['now'] = float(now)
            lp.pursue_waiting()
        self.assertEqual([c[0] for c in calls], [105.0, 110.0, 125.0])
        self.assertTrue(all(c[1:] == ('d19', True) for c in calls))
        self.assertIsNone(lp.waiting, 'dropped at its expires_at')
        lp.waiting, lp.executed = {'args': (20, {'decision_id': 'd20'}, {}, 's', 'v'), 'last': 0.0, 'expires': None}, 'd1'
        lp.pursue_waiting()
        self.assertEqual(len(calls), 3, 'nothing is re-governed once the episode executed its action')

    def test_a_high_recommendation_refused_only_by_the_effect_wait_and_its_unopened_approval_waits_too(self):
        # live cycle F06 (ep-82baef0951ddfa52c1b3): the rollback at detection failed EFFECT_OBSERVED and APPROVAL_REQUIRED (no
        # request: governance opens it only when every other rule passes); it was never re-governed, so no approval was asked
        rec, other = {'outcome': {'kind': 'RECOMMEND'}}, {'outcome': {'kind': 'INSUFFICIENT_EVIDENCE'}}
        w = live_loop.waits_for_effect
        self.assertTrue(w(['EFFECT_OBSERVED'], {}, rec))
        self.assertTrue(w(['EFFECT_OBSERVED', 'APPROVAL_REQUIRED'], {}, rec))
        self.assertTrue(w(['APPROVAL_REQUIRED', 'EFFECT_OBSERVED'], None, rec))
        self.assertFalse(w(['EFFECT_OBSERVED', 'APPROVAL_REQUIRED'], {'status': 'PENDING_APPROVAL'}, rec),
                         'an opened request is pursued as a pending approval, not as a waiting recommendation')
        self.assertFalse(w(['EFFECT_OBSERVED', 'LIVE_AUTHORITY'], {}, rec))
        self.assertFalse(w(['EFFECT_OBSERVED', 'APPROVAL_REQUIRED', 'LIVE_AUTHORITY'], {}, rec))
        self.assertFalse(w(['APPROVAL_REQUIRED'], {}, rec))
        self.assertFalse(w(['EFFECT_OBSERVED'], {}, other))

    def test_a_high_action_approved_through_the_approvals_api_is_executed_once(self):
        rc, s = self.run_loop('ep-e2e-approve', 'deploy', range(19, 29),
                              answer=lambda h, now: appr.Approvals(self.approvals_root).approve(h, now))
        self.assertEqual(rc, 0)
        self.assertEqual(self.pre_ops(), ['rollout_undo'])
        [a] = s['approvals']
        self.assertEqual(a['answer'], 'APPROVED')
        self.assertLessEqual(gv.ts(a['requested_at']), gv.ts(a['answered_at']))
        [x] = s['executions']
        self.assertEqual((x['action'], x['outcome']), ('rollback', 'SUCCEEDED'))
        pre = common.read_json(os.path.join(self.audit_dir, x['connector_decision_id'].replace(':', '_'), ex.PRE_INTERVENTION))
        self.assertEqual((pre['authority']['tier'], pre['authority']['decision_hash'], pre['authority']['approval']['approver_kind']),
                         ('HIGH', a['decision_hash'], 'local_user'))
        labels = [d['verdict'] for d in s['decisions'] if d['decision_hash']]
        self.assertIn('PENDING_APPROVAL', labels)
        self.assertEqual(sum(d['executed'] for d in s['decisions']), 1)

    def test_a_high_action_denied_is_never_executed(self):
        rc, s = self.run_loop('ep-e2e-deny', 'deploy', range(19, 29),
                              answer=lambda h, now: appr.Approvals(self.approvals_root).deny(h, now))
        self.assertEqual(rc, 0)
        self.assertEqual((self.pre_ops(), s['executions']), ([], []))
        [a] = s['approvals']
        self.assertEqual(a['answer'], 'DENIED')
        after = [d['verdict'] for d in s['decisions'] if d['decision_hash']]
        self.assertEqual(after[-1], 'NOT_GOVERNED')

    def test_the_approval_budget_is_the_fixed_timing(self):
        # INTERFACES-2: backstop 600 s (detection 120 + HIGH approval TTL 300 + evaluation 180) - evaluation 180 = 420 s after
        # the onset; the loop bounds the onset by the incident's opened_at (the evaluator, which knows the onset, decides credit)
        self.assertEqual((live_loop.FAULT_BACKSTOP_S, live_loop.EVALUATION_WINDOW_S, live_loop.APPROVAL_BUDGET_S), (600, 180, 420))

    def test_a_high_action_nobody_answers_expires_with_its_request_ttl_inside_the_approval_budget(self):
        # the HIGH request TTL (300 s) ends before the approval budget (opened_at + 420 s) when the request opens less than
        # 120 s after the incident (here at the first view past the 90 s effect wait): the request's own TTL answers it
        rc, s = self.run_loop('ep-e2e-expire', 'deploy', range(19, 28), stop_after_s=800, lane_idle_s=2000)
        self.assertEqual(rc, 0)
        self.assertEqual((self.pre_ops(), s['executions']), ([], []))
        [a] = s['approvals']
        self.assertEqual((a['answer'], a['expired_by']), ('EXPIRED', 'REQUEST_TTL'))
        opened = gv.ts(common.read_json(os.path.join(self.out, 'ep-e2e-expire', '0006', 'brain', 'decision.json'))
                       ['incident']['opened_at'])
        self.assertEqual(gv.ts(a['answered_at']), gv.ts(a['requested_at']) + 300)
        self.assertLessEqual(gv.ts(a['answered_at']), int(opened + live_loop.APPROVAL_BUDGET_S))
        regov = [d for d in s['decisions'] if d.get('re_governed')]
        self.assertTrue(regov, 'the pending decision was re-governed every cadence')
        self.assertTrue(all(d['verdict'] in ('REFUSED', 'PENDING_APPROVAL') for d in regov))

    def test_observe_runs_the_same_loop_and_executes_nothing(self):
        rc, s = self.run_loop('ep-e2e-observe', 'deploy', range(19, 27), mode='observe', drop_events=True)
        self.assertEqual(rc, 0)
        self.assertEqual((self.pre_ops(), s['executions']), ([], []))
        governed = [d for d in s['decisions'] if d['decision_hash'] and d['verdict'] != 'NOT_GOVERNED']
        self.assertTrue(governed)
        self.assertFalse(any(d['executed'] for d in s['decisions']))
        led = [json.loads(x) for x in tg.rd(os.path.join(self.paths['governance_state'], gv.LEDGER)).splitlines()]
        self.assertTrue(all(e['verdict']['effective_mode'] == 'OBSERVE' for e in led if e['kind'] == 'VERDICT'
                            and (e['verdict'].get('action') or {}).get('kind') == 'restart'))
        self.assertFalse(os.path.exists(os.path.join(self.paths['connector_state'], 'AUDIT.jsonl')))


class LoopProcess(unittest.TestCase):
    """The loop as `odys run` starts it (python3 -I -B live_loop.py ...) and its Brain step as the loop starts it."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-live-loop-proc-')
        self.addCleanup(shutil.rmtree, self.d, ignore_errors=True)

    def run_py(self, *args, timeout=120):
        import subprocess
        return subprocess.run([sys.executable, '-I', '-B', live_loop.SELF] + list(args), cwd=REPO, capture_output=True,
                              text=True, timeout=timeout)

    def test_the_brain_step_seals_its_decision_and_hands_on_its_state(self):
        live = os.path.join(self.d, 'lane', 'ep-proc')
        os.makedirs(live, mode=0o700)
        raw = synth.build('deploy')
        views = []
        for k in (23, 24):
            p = os.path.join(live, 'live-%04d.brainview.json' % k)
            b = synth.dumps(synth.live_view(raw, synth.bucket_at(k)))
            with open(p, 'wb') as f:
                f.write(b)
            views.append((p, hashlib.sha256(b).hexdigest()))
        out0, out1 = os.path.join(self.d, 's0'), os.path.join(self.d, 's1')
        p = self.run_py('brain-step', '--brainview', views[0][0], '--sha256', views[0][1], '--episode-ref', 'ep-proc',
                        '--out', out0, '--state-out', out0 + '.state.json')
        self.assertEqual(p.returncode, 0, p.stderr)
        d0 = common.read_json(os.path.join(out0, 'decision.json'))
        self.assertEqual(stat.S_IMODE(os.lstat(os.path.join(out0, 'decision.json')).st_mode), 0o444)
        self.assertEqual((d0['mode'], d0['data_state'], d0['sequence']['index']), ('SHADOW', 'LIVE', 0))
        p = self.run_py('brain-step', '--brainview', views[1][0], '--sha256', views[1][1], '--episode-ref', 'ep-proc',
                        '--state', out0 + '.state.json', '--previous', os.path.join(out0, 'decision.json'),
                        '--out', out1, '--state-out', out1 + '.state.json')
        self.assertEqual(p.returncode, 0, p.stderr)
        d1 = common.read_json(os.path.join(out1, 'decision.json'))
        self.assertEqual((d1['incident']['incident_id'], d1['sequence']['previous_decision_sha256']),
                         (d0['incident']['incident_id'], d0['seal']['content_sha256']))
        # a step is written once; a state of another episode is refused
        p = self.run_py('brain-step', '--brainview', views[1][0], '--sha256', views[1][1], '--episode-ref', 'ep-other',
                        '--state', out0 + '.state.json', '--out', os.path.join(self.d, 's2'),
                        '--state-out', os.path.join(self.d, 's2.state.json'))
        self.assertEqual(p.returncode, 3)
        self.assertIn('another episode', p.stderr)

    def test_the_loop_process_stops_when_asked_before_any_episode_and_refuses_a_bad_lane_root(self):
        home = os.path.join(self.d, 'cluster')
        lane = os.path.join(home, 'live-lane')
        os.makedirs(lane, mode=0o700)
        os.chmod(lane, 0o700)
        out = os.path.join(self.d, 'live')
        os.makedirs(out)
        open(os.path.join(out, live_loop.STOP_FILE), 'w').close()
        args = ['--cluster-home', home, '--store', os.path.join(self.d, 'store'), '--lane-root', lane, '--out', out,
                '--campaign', 'campaign-x', '--mode', 'auto', '--poll-s', '0.1']
        p = self.run_py(*args)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn('no episode appeared', p.stdout)
        os.chmod(lane, 0o770)
        p = self.run_py(*args)
        self.assertEqual(p.returncode, 2)
        self.assertIn('lane root', p.stderr)
        os.chmod(lane, 0o700)
        p = self.run_py(*(args[:6] + ['--out', lane] + args[8:]))
        self.assertEqual(p.returncode, 2)


if __name__ == '__main__':
    unittest.main()
