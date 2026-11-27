"""Focused offline tests for the P3C2 guard-first startup barrier (ops/factory/v2/startup_barrier.py) and its opt-in staging
(launch_prep.prepare(guarded=True)).

Every guard and runner event below is SYNTHETIC. The ledgers use the exact record() serialisation of runner.py and
guard_v5_def010.py; /proc, liveness and the clock come from a fake host. execve, Popen and fork are mocked: no experiment,
guard, runner, cluster or Docker process is ever started. A READY here is a logic result, not runtime verification.

  python3 -I -B ops/factory/v2/tests/test_v2_startup_barrier.py
"""
import copy
import datetime
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import common, guard_config as gc, launch_prep as lp, release_proof as rp, startup_barrier as sb  # noqa: E402
import test_v2_launch_prep as tlp  # noqa: E402

REPO = tlp.trp.REPO
with open(os.path.join(REPO, rp.GUARD_PY), 'rb') as f:
    GUARD = f.read()
with open(os.path.join(REPO, rp.RUNNER_PY), 'rb') as f:
    RUNNER = f.read()
with open(os.path.join(REPO, rp.BARRIER_PY), 'rb') as f:
    BARRIER = f.read()
T0 = 1_800_000_000.0
PY = '/usr/bin/python3'
RUNNER_PID, GATE_PID, GUARD_PID = 4100, 4200, 4300


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).isoformat()


def ledger(schema, step, events):
    """Lines exactly as runner.py / guard_v5 record() write them (previous_sha256 = sha256 of the previous raw line)."""
    out, prev = b'', ''
    for seq, (at, stage, data) in enumerate(events, 1):
        ev = {'schema': schema, 'step': step, 'seq': seq, 'previous_sha256': prev, 'at': iso(at), 'stage': stage, 'data': data}
        raw = (json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\n').encode()
        prev = hashlib.sha256(raw).hexdigest()
        out += raw
    return out


class FakeIO(sb.HostIO):
    def __init__(self, files, cmdlines, alive, now, pid=GATE_PID, ppid=RUNNER_PID, real_fs=False):
        self.files, self.cmd, self.live, self.t, self._pid, self._ppid, self.real_fs = files, cmdlines, alive, now, pid, ppid, real_fs

    def read(self, path):
        if path in self.files:
            return self.files[path]
        return super().read(path) if self.real_fs else None

    def exists(self, path):
        return path in self.files or (self.real_fs and os.path.lexists(path))

    def cmdline(self, pid):
        return self.cmd.get(pid)

    def alive(self, pid):
        return pid in self.live

    def now(self):
        return self.t

    def pid(self):
        return self._pid

    def ppid(self):
        return self._ppid


class World:
    """A coherent synthetic attempt: a waiting barrier, the runner, and a guard that has ticked once in STARTING."""

    def __init__(self, root='/run'):
        self.st = root + '/state'
        self.paths = {'rc': root + '/config/RUNNER.json', 'bc': root + '/config/BARRIER.json',
                      'guard': root + '/tools/guard_v5_def010.py', 'runner': root + '/tools/runner.py',
                      'barrier': root + '/tools/startup_barrier.py', 'stop': root + '/STOP'}
        self.thresholds = dict(tlp.BASE['thresholds'])
        self.step, self.ns = 'V2-F06-S000001-EPISODE', 'arena-ep-0001'
        self.cfg = {'schema': sb.CONFIG_SCHEMA, 'namespace': self.ns, 'step': self.step, 'state_dir': self.st,
                    'runner_config_path': self.paths['rc'], 'runner_path': self.paths['runner'],
                    'runner_sha256': hashlib.sha256(RUNNER).hexdigest(), 'guard_path': self.paths['guard'],
                    'guard_sha256': hashlib.sha256(GUARD).hexdigest(), 'barrier_path': self.paths['barrier'],
                    'thresholds': self.thresholds, 'interval_s': 15, 'consecutive': 2, 'heartbeat_stale_s': 45,
                    'timeout_s': 45, 'stop_paths': [self.paths['stop']], 'experiment_argv': [PY, '-I', '-B', '/run/tools/launch_v2.py', 'LAUNCH.json']}
        self.events = {'guard': None}
        self.build()

    def build(self, rc_extra=None, guard_events=None, runner_events=None, pids=None, heartbeat=T0 + 1.0, now=T0 + 2.0):
        self.bc_bytes = (json.dumps(self.cfg, sort_keys=True) + '\n').encode()
        self.bc_sha = hashlib.sha256(self.bc_bytes).hexdigest()
        rc = {'namespace': self.ns, 'step': self.step, 'state_dir': self.st, 'guard': self.paths['guard'], 'thresholds': self.thresholds,
              'interval_s': 15, 'consecutive': 2, 'heartbeat_stale_s': 45,
              'experiment_argv': [PY, '-I', '-B', self.paths['barrier'], self.paths['bc'], self.bc_sha]}
        rc.update(rc_extra or {})
        self.rc_bytes = (json.dumps(rc, sort_keys=True) + '\n').encode()
        self.rc_sha = hashlib.sha256(self.rc_bytes).hexdigest()
        rev = runner_events if runner_events is not None else [
            (T0 - 3, 'PREFLIGHT', {}), (T0 - 2, 'PROMETHEUS_READY', {}),
            (T0, 'EXPERIMENT_STARTED', {'argv': rc['experiment_argv'], 'pgid': GATE_PID}), (T0 + 0.1, 'GUARD_STARTED', {'pid': GUARD_PID})]
        gev = guard_events if guard_events is not None else [
            (T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': self.rc_sha, 'thresholds': self.thresholds,
                                         'interval_s': 15, 'consecutive': 2}),
            (T0 + 1.0, 'TICK', {'phase': 'STARTING', 'observed': {}, 'breaching': {}, 'streak': {}})]
        self.files = {self.paths['bc']: self.bc_bytes, self.paths['rc']: self.rc_bytes, self.paths['guard']: GUARD,
                      self.paths['runner']: RUNNER,
                      self.st + '/PIDS.json': json.dumps(pids or {'runner': RUNNER_PID, 'gate': GATE_PID, 'guard': GUARD_PID}).encode(),
                      self.st + '/RUNNER-LEDGER.jsonl': ledger(sb.RUNNER_LEDGER_SCHEMA, self.step, rev)}
        if gev:
            self.files[self.st + '/GUARD-LEDGER.jsonl'] = ledger(sb.GUARD_LEDGER_SCHEMA, self.step, gev)
        if heartbeat is not None:
            self.files[self.st + '/GUARD-HEARTBEAT'] = iso(heartbeat).encode()
        self.cmd = {RUNNER_PID: [PY, '-I', '-B', self.paths['runner'], self.paths['rc'], self.rc_sha],
                    GATE_PID: [PY, '-I', '-B', self.paths['barrier'], self.paths['bc'], self.bc_sha],
                    GUARD_PID: [PY, '-I', self.paths['guard'], self.paths['rc']]}
        self.io = FakeIO(self.files, self.cmd, {RUNNER_PID, GATE_PID, GUARD_PID}, now)
        return self

    def run(self, io=None, advance=sb.POLL_S):
        io = io or self.io
        evidence, execs = [], []
        sleeps = []

        def sleep(s):
            sleeps.append(s)
            io.t += advance

        def execve(path, argv, env):
            execs.append((path, list(argv), dict(env)))

        rec = lambda state, **d: evidence.append({'state': state, 'data': d})   # noqa: E731
        boom = mock.Mock(side_effect=AssertionError('the barrier must not create a process'))
        with mock.patch.object(subprocess, 'Popen', boom), mock.patch.object(os, 'fork', boom):
            rc = sb.run(['startup_barrier.py', self.paths['bc'], self.bc_sha], io=io, execve=execve, sleep=sleep, evidence=rec)
        boom.assert_not_called()
        return rc, evidence, execs, sleeps


class BarrierTests(unittest.TestCase):
    def states(self, ev):
        return [e['state'] for e in ev]

    def refused(self, w, contains, **kw):
        rc, ev, execs, _ = w.run(**kw)
        self.assertEqual(rc, 3)
        self.assertEqual(execs, [], 'refused: the experiment is never exec\'d')
        self.assertEqual(self.states(ev), ['WAITING', 'REFUSED'])
        self.assertTrue(any(contains in r for r in ev[-1]['data']['reasons']), (contains, ev[-1]['data']['reasons']))
        return ev

    # 1, 11, 12
    def test_ready_reaches_only_the_exec_boundary_with_same_identity(self):
        w = World()
        rc, ev, execs, sleeps = w.run()
        self.assertEqual(self.states(ev), ['WAITING', 'READY', 'EXEC_ATTEMPTED'])
        self.assertEqual(len(execs), 1)
        path, argv, env = execs[0]
        self.assertEqual((path, argv), (w.cfg['experiment_argv'][0], w.cfg['experiment_argv']))
        self.assertEqual(ev[-1]['data']['pid'], GATE_PID, 'exec replaces the registered gate pid (same pid / pgid / session)')
        self.assertEqual(env, dict(os.environ), 'the runner-supplied environment is passed through unchanged')
        self.assertEqual(ev[1]['data']['evidence']['guard_pid'], GUARD_PID)
        self.assertEqual(sleeps, [])

    def test_waiting_barrier_executes_nothing(self):
        w = World().build(guard_events=[])
        rc, ev, execs, sleeps = w.run()
        self.assertEqual((rc, execs), (3, []))
        self.assertEqual(self.states(ev), ['WAITING', 'REFUSED'])
        self.assertTrue(ev[-1]['data']['timed_out'])
        self.assertLessEqual(len(sleeps), int(w.cfg['timeout_s'] / sb.POLL_S) + 1, 'bounded wait')

    # 2
    def test_missing_guard(self):
        w = World().build(guard_events=[], runner_events=[(T0, 'EXPERIMENT_STARTED', {'pgid': GATE_PID})])
        self.refused(w, 'no single GUARD_STARTED')
        w = World()
        w.io.live.discard(GUARD_PID)
        self.refused(w, 'is not alive')

    # 3
    def test_guard_started_but_no_tick(self):
        w = World()
        w.build(guard_events=[(T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': w.rc_sha,
                                                         'thresholds': w.thresholds, 'interval_s': 15, 'consecutive': 2})])
        self.refused(w, 'no guard TICK yet')

    # 4
    def test_invalid_ledger_chain(self):
        w = World()
        lines = w.files[w.st + '/GUARD-LEDGER.jsonl'].split(b'\n')
        r = json.loads(lines[1])
        r['previous_sha256'] = '0' * 64
        lines[1] = json.dumps(r, separators=(',', ':'), sort_keys=True).encode()
        w.files[w.st + '/GUARD-LEDGER.jsonl'] = b'\n'.join(lines)
        self.refused(w, 'breaks schema/step/seq/chain')
        w = World()
        w.files[w.st + '/RUNNER-LEDGER.jsonl'] = w.files[w.st + '/RUNNER-LEDGER.jsonl'].replace(b'"seq":2', b'"seq":7')
        self.refused(w, 'runner ledger')

    # 5
    def test_wrong_config_hash(self):
        w = World()
        w.build(guard_events=[(T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': 'a' * 64, 'thresholds': w.thresholds,
                                                         'interval_s': 15, 'consecutive': 2}),
                              (T0 + 1, 'TICK', {'phase': 'STARTING', 'breaching': {}, 'streak': {}})])
        self.refused(w, 'config_sha256 is not sha256(RUNNER.json)')
        w = World()
        weak = dict(w.thresholds, ingress_rps_max=9.0)
        w.build(guard_events=[(T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': w.rc_sha, 'thresholds': weak,
                                                         'interval_s': 15, 'consecutive': 2}),
                              (T0 + 1, 'TICK', {'phase': 'STARTING', 'breaching': {}, 'streak': {}})])
        self.refused(w, 'thresholds / interval / consecutive')
        w = World().build(rc_extra={'namespace': 'arena-ep-other'})
        self.refused(w, 'RUNNER.json namespace')

    # 6
    def test_wrong_guard_pid_or_stale_attempt(self):
        w = World().build(pids={'runner': RUNNER_PID, 'gate': GATE_PID, 'guard': GUARD_PID + 1})
        self.refused(w, 'guard pid differs')
        w = World()
        w.cmd[GUARD_PID] = [PY, '-I', '/elsewhere/guard.py', w.paths['rc']]
        self.refused(w, 'not the bound guard')
        w = World().build(runner_events=[(T0, 'EXPERIMENT_STARTED', {'pgid': GATE_PID - 7}), (T0 + 0.1, 'GUARD_STARTED', {'pid': GUARD_PID})])
        self.refused(w, 'no EXPERIMENT_STARTED for this pid')
        w = World()
        w.build(runner_events=[(T0 + 5, 'EXPERIMENT_STARTED', {'pgid': GATE_PID}), (T0 + 5.1, 'GUARD_STARTED', {'pid': GUARD_PID})],
                now=T0 + 6)
        self.refused(w, 'predates this attempt')
        w = World().build(pids={'runner': RUNNER_PID, 'gate': GATE_PID + 1, 'guard': GUARD_PID})
        self.refused(w, 'PIDS.json gate')
        w = World()
        w.cmd[RUNNER_PID] = [PY, '-I', '-B', w.paths['runner'], w.paths['rc'], 'b' * 64]
        self.refused(w, 'parent process is not the bound runner')

    # 7
    def test_stale_heartbeat_and_tick(self):
        w = World().build(heartbeat=T0 - 100)
        self.refused(w, 'heartbeat missing or stale')
        w = World().build(heartbeat=None)
        self.refused(w, 'heartbeat missing or stale')
        w = World().build(now=T0 + 60, heartbeat=T0 + 59)
        self.refused(w, 'latest TICK is')

    # 8
    def test_tick_with_breach(self):
        w = World()
        w.build(guard_events=[(T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': w.rc_sha, 'thresholds': w.thresholds,
                                                         'interval_s': 15, 'consecutive': 2}),
                              (T0 + 1, 'TICK', {'phase': 'STARTING', 'breaching': {'memory_floor': 2.1}, 'streak': {'memory_floor': 1}})])
        self.refused(w, 'breach or streak')
        w = World()
        w.build(guard_events=[(T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': w.rc_sha, 'thresholds': w.thresholds,
                                                         'interval_s': 15, 'consecutive': 2}),
                              (T0 + 1, 'TICK', {'phase': 'RUNNING', 'breaching': {}, 'streak': {}})])
        self.refused(w, 'phase')
        w = World()
        w.files[w.st + '/ABORT.json'] = b'{}'
        self.refused(w, 'ABORT.json present')

    # 9
    def test_stop(self):
        w = World()
        w.files[w.paths['stop']] = b''
        self.refused(w, 'STOP present')

    # 10
    def test_timeout_is_bounded_by_the_bound_timeout(self):
        w = World().build(heartbeat=None)
        rc, ev, execs, sleeps = w.run()
        self.assertTrue(ev[-1]['data']['timed_out'])
        self.assertEqual(len(sleeps), int(w.cfg['timeout_s'] / sb.POLL_S))

    def test_malformed_config_and_rerun(self):
        w = World()
        rc = sb.run(['startup_barrier.py', w.paths['bc'], 'c' * 64], io=w.io, execve=self.fail, sleep=self.fail, evidence=lambda *a, **k: None)
        self.assertEqual(rc, 3)
        with tempfile.TemporaryDirectory() as d:
            sb.Evidence(os.path.join(d, 'BARRIER-EVIDENCE.jsonl'))
            with self.assertRaises(OSError):
                sb.Evidence(os.path.join(d, 'BARRIER-EVIDENCE.jsonl'))

    def test_assumptions_hold_in_the_real_runner_and_guard(self):
        r, g = RUNNER.decode(), GUARD.decode()
        self.assertLess(r.index('write_pids(gate=proc.pid)'), r.index("guard = subprocess.Popen([sys.executable, '-I', CFG['guard'], CFG_PATH]"))
        self.assertIn("record('EXPERIMENT_STARTED', argv=CFG['experiment_argv'], pgid=proc.pid)", r)
        self.assertIn("start_new_session=True, cwd=STATE", r)
        self.assertIn("record('GUARD_STARTED', pid=os.getpid(), config_sha256=hashlib.sha256(open(sys.argv[1], 'rb').read()).hexdigest(), thresholds=T,", g)
        self.assertIn("record('TICK', phase=phase, observed=obs, breaching=breaching, streak=", g)
        self.assertIn("raw = (json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\\n').encode()", g)
        self.assertIn("raw = (json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\\n').encode()", r)


class GuardedPreparationTests(tlp.LaunchPrepTests):
    """launch_prep.prepare(guarded=True) on the P3C1 fixtures (the inherited P3C1 tests rerun unchanged here: compatibility)."""

    def prep(self, name='run1', **kw):
        kw.setdefault('tool_sources', dict(tlp.TOOLS, barrier=os.path.join(REPO, rp.BARRIER_PY)))
        return super().prep(name, **kw)

    def test_guarded_plan(self):
        plan = self.prep(guarded=True)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        gf = plan['guard_first']
        self.assertEqual((gf['status'], gf['live_verified']), ('BARRIER_PREPARED', False))
        rd = plan['run_dir']
        rc = common.read_json(os.path.join(rd, 'config', 'RUNNER.json'))
        bc = common.read_json(os.path.join(rd, 'config', 'BARRIER.json'))
        self.assertEqual(rc['experiment_argv'][3:5], [os.path.join(rd, 'tools/startup_barrier.py'), os.path.join(rd, 'config/BARRIER.json')])
        self.assertEqual(rc['experiment_argv'][5], common.sha256_file(os.path.join(rd, 'config/BARRIER.json')))
        self.assertEqual(bc['experiment_argv'], tlp.BASE['experiment_argv'], 'the original experiment argv is bound, unchanged')
        self.assertEqual(gf['original_experiment_argv'], tlp.BASE['experiment_argv'])
        self.assertEqual((bc['timeout_s'], bc['heartbeat_stale_s']), (45, 45))
        self.assertEqual(bc['thresholds'], rc['thresholds'])
        self.assertEqual(common.sha256_file(os.path.join(rd, 'tools/startup_barrier.py')), hashlib.sha256(BARRIER).hexdigest())
        cand = common.read_json(self.release['candidate_path'])
        self.assertEqual(gf['barrier_source_pin_sha256'], cand['guard']['barrier_sha256'])
        self.assertEqual(cand['guard']['barrier_sha256'], hashlib.sha256(BARRIER).hexdigest())
        self.assertEqual(lp.verify_staged(plan), [])
        self.assertEqual(gc.check_runner_config(rc, gc.derive(self.release, self.policy, self.e, self.store, 'episode', 'arena-ep-0001',
                                                              self.spec['experiment_id'], 'V2-F06-S000001-EPISODE',
                                                              tlp.BASE['thresholds']), GUARD)['status'], 'CONFIG_MATCHES_BINDING')
        fp = lp.fault_permitted(plan, guard_ready={'READY': True})
        self.assertFalse(fp['permitted'])
        self.assertTrue(any('prepared offline only' in r for r in fp['reasons']))

    def test_prepared_files_drive_the_barrier(self):
        plan = self.prep(guarded=True)
        rd = plan['run_dir']
        w = World()
        w.paths = {'rc': os.path.join(rd, 'config/RUNNER.json'), 'bc': os.path.join(rd, 'config/BARRIER.json'),
                   'guard': os.path.join(rd, 'tools/guard_v5_def010.py'), 'runner': os.path.join(rd, 'tools/runner.py'),
                   'barrier': os.path.join(rd, 'tools/startup_barrier.py'), 'stop': os.path.join(rd, 'STOP')}
        w.st, w.step, w.ns = os.path.join(rd, 'state'), 'V2-F06-S000001-EPISODE', 'arena-ep-0001'
        with open(w.paths['bc'], 'rb') as f:
            w.bc_bytes = f.read()
        w.bc_sha = hashlib.sha256(w.bc_bytes).hexdigest()
        with open(w.paths['rc'], 'rb') as f:
            rc_bytes = f.read()
        rc_sha = hashlib.sha256(rc_bytes).hexdigest()
        th = common.read_json(w.paths['rc'])['thresholds']
        files = {os.path.join(w.st, 'PIDS.json'): json.dumps({'runner': RUNNER_PID, 'gate': GATE_PID, 'guard': GUARD_PID}).encode(),
                 os.path.join(w.st, 'RUNNER-LEDGER.jsonl'): ledger(sb.RUNNER_LEDGER_SCHEMA, w.step, [
                     (T0, 'EXPERIMENT_STARTED', {'pgid': GATE_PID}), (T0 + 0.1, 'GUARD_STARTED', {'pid': GUARD_PID})]),
                 os.path.join(w.st, 'GUARD-LEDGER.jsonl'): ledger(sb.GUARD_LEDGER_SCHEMA, w.step, [
                     (T0 + 0.5, 'GUARD_STARTED', {'pid': GUARD_PID, 'config_sha256': rc_sha, 'thresholds': th, 'interval_s': 15,
                                                  'consecutive': 2}),
                     (T0 + 1, 'TICK', {'phase': 'STARTING', 'breaching': {}, 'streak': {}})]),
                 os.path.join(w.st, 'GUARD-HEARTBEAT'): iso(T0 + 1).encode()}
        cmd = {RUNNER_PID: [PY, '-I', '-B', w.paths['runner'], w.paths['rc'], rc_sha],
               GATE_PID: [PY, '-I', '-B', w.paths['barrier'], w.paths['bc'], w.bc_sha],
               GUARD_PID: [PY, '-I', w.paths['guard'], w.paths['rc']]}
        io = FakeIO(files, cmd, {RUNNER_PID, GATE_PID, GUARD_PID}, T0 + 2, real_fs=True)
        rc, ev, execs, _ = w.run(io=io)
        self.assertEqual(rc, 0)
        self.assertEqual([e['state'] for e in ev], ['WAITING', 'READY', 'EXEC_ATTEMPTED'])
        self.assertEqual(execs[0][1], tlp.BASE['experiment_argv'])

    def test_modified_barrier_source_rejected(self):
        bad = os.path.join(self.root, 'barrier-modified.py')
        with open(bad, 'wb') as f:
            f.write(BARRIER + b'# modified\n')
        self.refused(self.prep(guarded=True, tool_sources=dict(tlp.TOOLS, barrier=bad)), 'trusted pin')
        self.refused(self.prep(guarded=True, tool_sources=dict(tlp.TOOLS)), 'no source')
        link = os.path.join(self.root, 'barrier-link.py')
        os.symlink(os.path.join(REPO, rp.BARRIER_PY), link)
        self.refused(self.prep(guarded=True, tool_sources=dict(tlp.TOOLS, barrier=link)), 'symlink')

    def test_guarded_needs_heartbeat_bound_and_absolute_argv(self):
        base = copy.deepcopy(tlp.BASE)
        base.pop('heartbeat_stale_s')
        self.refused(self.prep(guarded=True, base_runner_config=base), 'heartbeat_stale_s')
        base = copy.deepcopy(tlp.BASE)
        base['experiment_argv'] = ['python3', 'x.py']
        self.refused(self.prep(guarded=True, base_runner_config=base), 'absolute executable')

    def test_unguarded_is_p3c1_behaviour(self):
        plan = self.prep()
        self.assertEqual(plan['guard_first']['status'], 'NOT_IMPLEMENTED')
        self.assertNotIn('config/BARRIER.json', plan['staged'])
        self.assertEqual(common.read_json(os.path.join(plan['run_dir'], 'config/RUNNER.json'))['experiment_argv'], tlp.BASE['experiment_argv'])


if __name__ == '__main__':
    unittest.main(verbosity=2)
