"""Guarded arena episode backend for lifecycle.Run (P3; odys.factory.v2.arena-episode.v1).

It runs ONE PREPARED guarded launch plan (launch_prep.prepare(guarded=True, experiment=...)) through the unchanged pinned
runner.py, which supervises the unchanged guard_v4. The startup barrier holds the experiment until the guard is verified
active. The experiment (the existing arena executor) is the only Kubernetes writer.

What the backend itself does:
- Kubernetes: read-only verbs only (common.Kubectl).
- Processes: it starts exactly one, the staged runner, and only after launch_prep.verify_boundary() is VERIFIED again at
  the boundary and an exclusive writer lock (flock) is held. Beside the lock it names the holder (WRITER-HOLDER.json: its pid,
  episode, namespace, run dir) until it releases it: the connector's one scoped writer-lock exception reads it.
- Supervision: it polls the runner, the STOP latches and a wall bound. On STOP or on exceeding the bound it sends ONE
  SIGINT; runner.py then stops the experiment group (SIGTERM, bounded wait, SIGKILL), and the guard does its own abort
  and cleanup. Past the runner's own unwind bound it SIGKILLs the runner's process group, never the guard (own session).
  All bounds come from the staged RUNNER.json thresholds.

Phases: the arena executor performs baseline, fault, observation and recovery inside ONE supervised stage, so baseline()
runs the stage and the later phase methods REPORT from its evidence. They never write, inject or remediate.

Per-phase facts come from an evidence reader (family-specific, injectable); without one they are UNKNOWN.
inject() is NOT_INJECTED only when the barrier evidence exists and never reached EXEC_ATTEMPTED (the experiment never ran);
missing barrier evidence is UNKNOWN.

seal() writes a write-once SHA256SUMS over the finished state dir, and only once the runner has exited and the guard
result exists. It is checked with evaluator.seal.verify_structure.

cleanup() never deletes. It:
- stops a still-running runner (one SIGINT, bounded wait, then SIGKILL of the runner group);
- reads guard cleanup_verified, the runner's namespace_present_after and its own read-only namespace lookup;
- reports CLEAN, NOT_STARTED, FAILED_CLEANUP or CLEANUP_UNKNOWN. Anything but CLEAN or NOT_STARTED also writes
  ESCALATION.json for the operator, and lifecycle records the run as FAILED.
- releases the writer lock.

Expected episode (F3): the plan must carry launch_prep's expected_episode (episode id, seed, faults, namespace
arena-<episode id>); baseline() refuses a plan without it or whose namespace / experiment disagree, the default evidence reader
and verdict_for() compare the executor's own records against it, and a stage recording another episode is INVALID.

Descendants (F1): runner.py starts the experiment, the guard and a port-forward each in its own session, so a SIGKILLed
runner would orphan them. Before starting the runner the backend makes itself the child subreaper (Linux prctl
PR_SET_CHILD_SUBREAPER), so every orphaned descendant is re-parented to it. After the runner exits (and again in cleanup) it
waits for the descendants up to the guard's own unwind bound, then SIGTERMs, waits abort_wait_s and SIGKILLs each survivor's
process group, and reaps them. Any descendant that had to be stopped makes cleanup CLEANUP_UNKNOWN (one still alive:
FAILED_CLEANUP) with an escalation naming it: its side effects are not verified.

Interrupted or incomplete evidence (F5): seal() refuses while any descendant is still alive (the evidence could still change);
the verdict needs every record; a stage stopped part-way is never VALID.

Same-UID limits: the boundary checks hash files; they do not attest the bytes a process loads, and exec goes by path
(see launch_prep / startup_barrier).
"""
import fcntl
import hashlib
import json
import os
import re
import signal
import subprocess
import time

from . import common, family_inputs, launch_prep, lifecycle, spec as specmod
from .evaluator import seal as sealmod

SCHEMA = common.schema('arena-episode')
UNKNOWN = 'UNKNOWN'


class BackendRefused(RuntimeError):
    pass


_DEFAULT_READER = object()
FAULT_ID_RE = re.compile(r'^[A-Z0-9][A-Z0-9-]{1,63}$')
PR_SET_CHILD_SUBREAPER = 36
# Who holds <store>/WRITER.lock (INTERFACES §3): written beside the lock right after it is taken, removed before it is released.
# The connector Engine (connector/engine.py Conflicts, the same names) lets the lock pass only for this episode's own requests.
WRITER_HOLDER = 'WRITER-HOLDER.json'
WRITER_HOLDER_SCHEMA = 'odys.factory.writer-holder.v1'


# The dual-cadence BRAIN_5S control (family_inputs.BRAIN_PLANE_5S_ENV) and the live lane with the executor's intervention audit
# (family_inputs BRAIN_LIVE_DIR_ENV, BRAIN_LIVE_CADENCE_ENV, INTERVENTION_AUDIT_DIR_ENV). The staged runner execs the experiment
# with dict(os.environ, **experiment_env), so an ambient value would reach the executor unsealed: the runner is started without
# them, and only the sealed experiment_env (RUNNER.json) can set them.
AMBIENT_BLANKED = (family_inputs.BRAIN_PLANE_5S_ENV, family_inputs.BRAIN_LIVE_DIR_ENV, family_inputs.BRAIN_LIVE_CADENCE_ENV,
                   family_inputs.INTERVENTION_AUDIT_DIR_ENV)


def runner_env(environ=None):
    """The staged runner's process environment: this process's, without the AMBIENT_BLANKED keys."""
    return {k: v for k, v in (os.environ if environ is None else environ).items() if k not in AMBIENT_BLANKED}


def ambient_blanked(environ=None):
    """The AMBIENT_BLANKED keys present in this process's environment (names only, never values)."""
    env = os.environ if environ is None else environ
    return [k for k in AMBIENT_BLANKED if k in env]


def set_child_subreaper():
    """Make this process the reaper of its orphaned descendants (Linux prctl). True only if the kernel accepted it."""
    try:
        import ctypes
        libc = ctypes.CDLL(None, use_errno=True)
        return libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) == 0
    except (OSError, AttributeError):
        return False


def proc_children(pid=None):
    """[(pid, cmdline, zombie)] of the children of pid (default: this process), read from /proc."""
    me = os.getpid() if pid is None else pid
    out = []
    for n in os.listdir('/proc'):
        if not n.isdigit():
            continue
        try:
            with open('/proc/%s/stat' % n) as f:
                rest = f.read().rsplit(')', 1)[1].split()
            if int(rest[1]) != me:
                continue
            with open('/proc/%s/cmdline' % n, 'rb') as f:
                cmd = f.read().replace(b'\0', b' ').decode('utf-8', 'replace').strip()
        except (OSError, IndexError, ValueError):
            continue
        out.append((int(n), cmd[:300], rest[0] == 'Z'))
    return out


def _reap(pid):
    try:
        os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        pass


def stage_summary(st):
    """Runner / guard / barrier facts read from a stage's own files (used by the backend and, on the sealed copy, the verdict)."""
    result, guard = _read_json(os.path.join(st, 'RESULT.json')), _read_json(os.path.join(st, 'GUARD-RESULT.json'))
    barrier = _read_jsonl(os.path.join(st, 'BARRIER-EVIDENCE.jsonl'))
    states = [b.get('state') for b in barrier or []]
    return {'runner_result': (result or {}).get('result', UNKNOWN), 'experiment_exit': (result or {}).get('experiment_exit'),
            'guard_outcome': (guard or {}).get('outcome', UNKNOWN), 'guard_cleanup_verified': (guard or {}).get('cleanup_verified'),
            'namespace_present_after': (result or {}).get('namespace_present_after'),
            'barrier_states': states, 'barrier_ready': 'READY' in states, 'experiment_exec_attempted': 'EXEC_ATTEMPTED' in states,
            'evidence_missing': [n for n, v in (('RESULT.json', result), ('GUARD-RESULT.json', guard),
                                                ('BARRIER-EVIDENCE.jsonl', barrier)) if v is None]}


def executor_evidence(st, expected=None):
    """Baseline / injection / effect / recovery / removal facts from the arena executor's OWN episode records in a stage:
    run/dataset/ep-*.json (the episode manifest the Go Q01 evaluator reads) and run/journal/<episode>/<fault>.json. Exactly one
    episode must be present (and match `expected` {episode_id, episode_seed, faults} when given); anything missing, ambiguous or
    unrecognised leaves the fact UNKNOWN. Nothing is inferred from runner or guard status."""
    import glob
    out = {'available': False, 'baseline': UNKNOWN, 'injection': UNKNOWN, 'effect': UNKNOWN, 'recovery': UNKNOWN,
           'fault_removed': UNKNOWN, 'cleanup_state': UNKNOWN, 'sources': {}}
    mans = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    if len(mans) != 1:
        out['reason'] = '%d episode manifests in run/dataset (exactly one is required)' % len(mans)
        return out
    man = _read_json(mans[0])
    if not isinstance(man, dict) or not isinstance(man.get('phases'), dict):
        out['reason'] = 'episode manifest unreadable'
        return out
    out['sources'][os.path.relpath(mans[0], st)] = sealmod.sha256_file(mans[0])
    ep, faults = man.get('episode_id'), man['phases'].get('faults') or []
    exp = expected or {}
    if (exp.get('episode_id') not in (None, ep)) or (exp.get('episode_seed') not in (None, man.get('episode_seed'))):
        out['reason'] = 'the manifest is episode %r seed %r, expected %r seed %r' % (ep, man.get('episode_seed'),
                                                                                    exp.get('episode_id'), exp.get('episode_seed'))
        out['binding_mismatch'] = True
        return out
    ids = [f.get('fault_id') for f in faults]
    if exp.get('control') or man.get('control'):
        return _control_evidence(out, man, exp, st, mans[0])
    if not faults or not all(isinstance(i, str) and FAULT_ID_RE.match(i) for i in ids):
        out['reason'] = 'manifest faults %r unrecognised' % (ids,)
        return out
    if exp.get('faults') is not None and sorted(ids) != sorted(exp['faults']):
        out['reason'] = 'manifest faults %r are not the expected %r' % (ids, exp.get('faults'))
        out['binding_mismatch'] = True
        return out
    journals = {}
    for i in ids:
        jp = os.path.join(st, 'run', 'journal', str(ep), i + '.json')
        j = _read_json(jp)
        if isinstance(j, dict) and j.get('episode_id') == ep and j.get('fault_id') == i:
            journals[i] = j
            out['sources'][os.path.relpath(jp, st)] = sealmod.sha256_file(jp)
    b = man['phases'].get('baseline') or {}
    out.update(available=True, episode_id=ep, episode_seed=man.get('episode_seed'), scenario_shape=man.get('scenario_shape'),
               faults=ids, cleanup_state=man.get('cleanup_state', UNKNOWN), episode_state=man.get('episode_state'),
               recovery_class=(man.get('decision') or {}).get('recovery_class'))
    # the release's adaptive BASELINE phase (episodeharness runner.go baseline(): criterion ADMITTED when the environment
    # admitted the captured baseline, closed with StopMinimumEvidenceAndStable after the policy's consecutive checks).
    # Anything else (NOT_ADMITTED, EVIDENCE_INCOMPLETE, a missing record) stays UNKNOWN: a baseline is never inferred.
    if b.get('criterion') == 'ADMITTED' and b.get('stop_reason') == 'MINIMUM_EVIDENCE_AND_STABLE' \
            and (b.get('consecutive') or 0) > 0 and b.get('start') and b.get('end'):
        out['baseline'] = 'MEASURED'
        out['baseline_window'] = {'start': b['start'], 'end': b['end']}
    if len(journals) == len(ids):
        if all(j.get('actuation') == 'APPLIED' and j.get('applied_at') for j in journals.values()):
            out['injection'] = 'INJECTED'
        elif any(j.get('actuation') not in (None, 'APPLIED') for j in journals.values()):
            out['injection'] = 'NOT_INJECTED'
        out['fault_removed'] = all(j.get('removed_at') for j in journals.values())
    eff = [(f.get('effect') or {}).get('criterion') for f in faults]
    if eff and all(e == 'OBSERVED' for e in eff):
        out['effect'] = 'OBSERVED'
    elif eff and all(e in ('OBSERVED', 'NOT_OBSERVED') for e in eff):
        out['effect'] = 'NOT_OBSERVED'
    rec = [(f.get('recovery') or {}).get('criterion') for f in faults]
    if rec and all(r == 'RECOVERED' for r in rec):
        out['recovery'] = 'RECOVERED'
    elif rec and all(r in ('RECOVERED', 'RECOVERY_NOT_OBSERVED') for r in rec):
        out['recovery'] = 'NOT_RECOVERED'
    return out


NO_FAULT = 'NO_FAULT'
CONTROL_COMPLETED = 'COMPLETED'


def _control_evidence(out, man, exp, st, man_path):
    """executor_evidence for a healthy control (expected['control'], healthycontrol in the executor): the manifest names NO
    fault, its control record is the expected kind, and the action COMPLETED (a plain healthy control always does). The
    fault facts are NO_FAULT (nothing was injected, so nothing is removed or recovers); a control that is not the expected
    one, or a fault in the manifest, is a binding mismatch."""
    c = man.get('control') if isinstance(man.get('control'), dict) else None
    faults = man['phases'].get('faults') or []
    if faults or (exp.get('faults') or []):
        out.update(reason='a healthy control names no fault (manifest %r, expected %r)' % (
            [f.get('fault_id') for f in faults], exp.get('faults')), binding_mismatch=True)
        return out
    if c is None or (exp.get('control') and c.get('kind') != exp['control']):
        out.update(reason='the manifest control %r is not the expected %r' % ((c or {}).get('kind'), exp.get('control')),
                   binding_mismatch=c is not None)
        return out
    b = man['phases'].get('baseline') or {}
    out.update(available=True, episode_id=man.get('episode_id'), episode_seed=man.get('episode_seed'),
               scenario_shape=man.get('scenario_shape'), scenario_version=man.get('scenario_version'), faults=[],
               cleanup_state=man.get('cleanup_state', UNKNOWN), episode_state=man.get('episode_state'),
               recovery_class=(man.get('decision') or {}).get('recovery_class'), control=c,
               control_kind=c.get('kind'), control_status=c.get('status'))
    if b.get('criterion') == 'ADMITTED' and b.get('stop_reason') == 'MINIMUM_EVIDENCE_AND_STABLE' \
            and (b.get('consecutive') or 0) > 0 and b.get('start') and b.get('end'):
        out['baseline'] = 'MEASURED'
        out['baseline_window'] = {'start': b['start'], 'end': b['end']}
    if c.get('status') == CONTROL_COMPLETED:
        out.update(injection=NO_FAULT, effect=NO_FAULT, recovery=NO_FAULT, fault_removed=True)
    else:
        out['reason'] = 'the control action did not complete: %s' % (c.get('reason') or c.get('status'))
    return out


def executor_evidence_reader(expected=None):
    return lambda st: executor_evidence(st, expected)


def _read_json(path):
    try:
        with open(path) as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


def _read_jsonl(path):
    try:
        with open(path) as f:
            return [json.loads(x) for x in f if x.strip()]
    except (OSError, ValueError):
        return None


class GuardedArenaBackend(lifecycle.Backend):
    def __init__(self, plan_path, release, policy, environment, policy_store, writer_lock_path, kubectl=None, stop_paths=(),
                 evidence_reader=_DEFAULT_READER, popen=subprocess.Popen, clock=time.monotonic, sleep=time.sleep, kill=os.kill,
                 killpg=os.killpg, subreaper=set_child_subreaper, children=proc_children, reap=_reap, world_access=None):
        self.plan_path, self.release, self.policy, self.environment, self.policy_store = (
            os.path.abspath(plan_path), release, policy, environment, policy_store)
        self.writer_lock_path, self.kubectl, self.stop_paths = writer_lock_path, kubectl, tuple(stop_paths)
        self._popen, self._clock, self._sleep, self._kill, self._killpg = popen, clock, sleep, kill, killpg
        self._subreaper, self._children, self._reap = subreaper, children, reap
        # the executor RBAC of the world (local_env.WorldRbac): polled while the runner runs, torn down at cleanup
        self.world_access = world_access
        with open(self.plan_path, 'rb') as f:
            raw = f.read()
        self.plan = json.loads(raw)
        self.expected = self.plan.get('expected_episode')
        self.reader = executor_evidence_reader(self.expected) if evidence_reader is _DEFAULT_READER else evidence_reader
        self.stopped_descendants, self.surviving_descendants = [], []
        self.plan_sha256 = hashlib.sha256(raw).hexdigest()
        self.guarded_plan_sha256 = self.plan_sha256   # lifecycle binds the FACTORY gate to this exact plan
        self.state_dir = os.path.join(self.plan['run_dir'], 'state')
        self.namespace = self.plan['binding']['namespace']
        self.proc, self.lock_fd, self.stage, self.boundary, self.sigint_sent = None, None, None, None, False
        self.events = []

    # ---- helpers
    def _event(self, kind, **data):
        e = {'at': time.time(), 'kind': kind, 'data': data}
        self.events.append(e)
        return e

    def _thresholds(self):
        rc = _read_json(os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')) or {}
        return rc.get('thresholds') or {}, rc

    def _namespace_present(self):
        """True / False from a read-only lookup; None when it cannot be determined."""
        if self.kubectl is None:
            return None
        try:
            out = self.kubectl.run('get', 'namespace', self.namespace, '--ignore-not-found', '-o', 'name')
        except common.KubectlError:
            return None
        return bool(out.strip())

    def _stop_present(self):
        return [p for p in list(self.plan.get('stop_paths') or []) + list(self.stop_paths) if os.path.lexists(p)]

    def _acquire_lock(self):
        """Take WRITER.lock and write its holder record under the store's STOP/action lock (store.action_lock), so a
        remediation executor between its last writer check and its kubectl call never sees the writer change: the executor
        re-checks the writer under that same lock right before the call (formal: NoActionUnderForeignWriter)."""
        from . import store as store_mod
        try:
            with store_mod.action_lock(os.path.dirname(os.path.abspath(self.writer_lock_path))):
                fd = os.open(self.writer_lock_path, os.O_RDWR | os.O_CREAT, 0o600)
                try:
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except OSError:
                    os.close(fd)
                    raise BackendRefused('writer lock %s is held: another Kubernetes writer is active' % self.writer_lock_path)
                self.lock_fd = fd
                self._write_holder()
        except store_mod.ActionLockBusy as e:
            raise BackendRefused('the store action lock is busy (a remediation action is running): %s' % e)

    def _holder_path(self):
        return os.path.join(os.path.dirname(os.path.abspath(self.writer_lock_path)), WRITER_HOLDER)

    def _write_holder(self):
        """WRITER-HOLDER.json beside the lock (INTERFACES §3), right after the lock is taken: this process's pid, the episode,
        its namespace and run dir; 0600, replaced atomically (a stale record of an earlier holder is overwritten). The
        connector reads it for its one scoped writer-lock exception; a record that cannot be written leaves the lock held
        with no holder named, which the connector treats as any other writer (BLOCK). Never raises."""
        path = self._holder_path()
        tmp = '%s.tmp-%d' % (path, os.getpid())
        doc = {'schema': WRITER_HOLDER_SCHEMA, 'pid': os.getpid(), 'episode_id': (self.expected or {}).get('episode_id'),
               'namespace': self.namespace, 'run_dir': os.path.abspath(self.plan['run_dir']),
               'acquired_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())}
        try:
            if os.path.lexists(tmp):
                os.unlink(tmp)
            fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            with os.fdopen(fd, 'w') as f:
                json.dump(doc, f, indent=1, sort_keys=True)
                f.flush()
                os.fsync(f.fileno())
            os.replace(tmp, path)
            self._event('WRITER_HOLDER_WRITTEN', path=path)
        except OSError as e:
            self._event('WRITER_HOLDER_NOT_WRITTEN', path=path, reason='%s: %s' % (type(e).__name__, e))
            try:
                os.unlink(tmp)
            except OSError:
                pass

    def _remove_holder(self):
        """Remove WRITER-HOLDER.json while the lock is still held (only this holder can have written it). Never raises."""
        try:
            os.unlink(self._holder_path())
        except FileNotFoundError:
            pass
        except OSError as e:
            self._event('WRITER_HOLDER_NOT_REMOVED', reason='%s: %s' % (type(e).__name__, e))

    def _release_lock(self):
        if self.lock_fd is not None:
            self._remove_holder()
            fcntl.flock(self.lock_fd, fcntl.LOCK_UN)
            os.close(self.lock_fd)
            self.lock_fd = None

    def _world_access_poll(self):
        """Grant (or re-grant) the executor's RBAC in the world once its namespace exists. Never raises."""
        if self.world_access is None:
            return
        try:
            e = self.world_access.poll(self.namespace)
        except Exception as x:   # noqa: BLE001 - the supervision loop must keep honouring STOP and the wall bound
            e = {'event': 'WORLD_RBAC_NOT_APPLIED', 'reason': '%s: %s' % (type(x).__name__, x)}
        if e:
            self._event(e.pop('event'), **e)

    HOST_SAMPLE_S = 15

    def _sample_host(self):
        """Read-only physical-host sample (MemAvailable, balloon, disk) every HOST_SAMPLE_S into <run_dir>/HOST-SAMPLES.jsonl:
        capacity-calibration evidence that separates the world's footprint from hypervisor balloon excursions. Never raises."""
        now = self._clock()
        if now - getattr(self, '_last_host_sample', -1e18) < self.HOST_SAMPLE_S:
            return
        self._last_host_sample = now
        try:
            from . import host_capacity
            rec = host_capacity.probe()
            with open(os.path.join(self.plan['run_dir'], 'HOST-SAMPLES.jsonl'), 'a') as f:
                f.write(json.dumps(rec, sort_keys=True) + '\n')
        except Exception:   # noqa: BLE001 - evidence collection never interferes with supervision
            pass

    @staticmethod
    def _unwind_bound(th):
        """runner.py's own unwind after SIGINT: stop_experiment (abort_wait_s + bounded kill), then guard.wait()
        (cleanup_wait_s x 2 + abort_wait_s + 120 s)."""
        return (th['abort_wait_s'] + 120) + (th['cleanup_wait_s'] * 2 + th['abort_wait_s'] + 120)

    def _sigint_once(self, why):
        if self.proc is not None and self.proc.poll() is None and not self.sigint_sent:
            self._kill(self.proc.pid, signal.SIGINT)
            self.sigint_sent = True
            self._event('RUNNER_SIGINT', reason=why)

    def _wait(self, bound_s, why):
        """Wait for the runner up to bound_s; SIGKILL its process group (not the guard's) if it outlives the bound."""
        deadline = self._clock() + bound_s
        while self.proc.poll() is None and self._clock() < deadline:
            self._sleep(1)
        if self.proc.poll() is None:
            self._killpg(self.proc.pid, signal.SIGKILL)
            self._event('RUNNER_SIGKILL', reason=why)
            self.proc.wait()

    def _descendants(self):
        """Live descendants re-parented to (or started by) this process, other than the runner Popen owns; zombies are reaped."""
        live = []
        for pid, cmd, zombie in self._children():
            if self.proc is not None and pid == self.proc.pid and self.proc.poll() is None:
                continue
            if zombie:
                self._reap(pid)
            else:
                live.append({'pid': pid, 'cmdline': cmd})
        return live

    def _settle_descendants(self, why):
        """F1: wait for orphaned descendants up to the guard's unwind bound, then stop and reap every survivor."""
        th = self._thresholds()[0]
        bound = th.get('cleanup_wait_s', 0) * 2 + th.get('abort_wait_s', 0) + 120
        deadline = self._clock() + bound
        live = self._descendants()
        while live and self._clock() < deadline:
            self._sleep(1)
            live = self._descendants()
        if not live:
            return
        self._event('DESCENDANTS_OUTLIVED_BOUND', reason=why, bound_s=bound, processes=live)
        self.stopped_descendants += live
        for sig, wait_s in ((signal.SIGTERM, th.get('abort_wait_s', 30)), (signal.SIGKILL, 10)):
            for p in live:
                try:
                    self._killpg(p['pid'], sig)
                except (ProcessLookupError, PermissionError):
                    try:
                        self._kill(p['pid'], sig)
                    except (ProcessLookupError, PermissionError):
                        pass
            self._event('DESCENDANTS_SIGNALLED', signal=int(sig), pids=[p['pid'] for p in live])
            deadline = self._clock() + wait_s
            while live and self._clock() < deadline:
                self._sleep(1)
                live = self._descendants()
            if not live:
                return
        self.surviving_descendants = live
        self._event('DESCENDANTS_SURVIVE', processes=live)

    def _binding_problems(self):
        """F3: the plan runs exactly its expected episode in the namespace the executor will create."""
        if not isinstance(self.expected, dict):
            return ['the plan has no expected_episode binding (launch_prep.prepare(expected=...)): its evidence cannot be bound']
        argv = (self.plan.get('guard_first') or {}).get('original_experiment_argv') or self.plan['launch'].get('experiment_argv')
        lf = ((self.plan.get('experiment') or {}).get('files') or {}).get('LAUNCH.json')
        launch = _read_json(lf['path']) if lf else None
        return family_inputs.expected_binding_problems(self.expected, self.namespace, argv, launch)

    # ---- the stage
    def baseline(self, spec):
        self.boundary = launch_prep.verify_boundary(self.plan_path, self.release, self.policy, self.environment, self.policy_store,
                                                    self.stop_paths)
        self._event('BOUNDARY', verdict=self.boundary['verdict'],
                    failed=[c for c in self.boundary['checks'] if c['status'] != 'VERIFIED'])
        if self.boundary['verdict'] != 'VERIFIED':
            raise BackendRefused('execution boundary %s' % self.boundary['verdict'])
        if self.boundary.get('plan_sha256') != self.plan_sha256 or self.boundary.get('spec_sha256') != specmod.spec_sha256(spec):
            raise BackendRefused('the boundary evidence is for another plan or spec')
        if spec.get('factory_auto_remediation'):
            raise BackendRefused('application remediation is not authorized in the guarded arena backend (P3 default OBSERVE)')
        why = self._binding_problems()
        if why:
            raise BackendRefused('expected episode binding: %s' % '; '.join(why))
        if not self._subreaper():
            raise BackendRefused('cannot become the child subreaper (Linux prctl): orphaned runner/guard/experiment descendants '
                                 'could not be supervised')
        self._acquire_lock()
        present = self._namespace_present()
        if present is not False:
            raise BackendRefused('namespace %s is %s before the run (a fresh, unowned namespace is required)' % (
                self.namespace, 'present' if present else 'undeterminable'))
        th, rc = self._thresholds()
        for k in ('wall_clock_s', 'startup_timeout_s', 'abort_wait_s', 'cleanup_wait_s'):
            if not isinstance(th.get(k), (int, float)) or th[k] <= 0:
                raise BackendRefused('RUNNER.json threshold %s missing: no bound for supervision' % k)
        self.unwind_s = self._unwind_bound(th)
        wall = th['startup_timeout_s'] + th['wall_clock_s']
        poll_s = min(5, rc.get('interval_s') or 5)
        log = open(os.path.join(self.plan['run_dir'], 'runner-stdout.log'), 'xb')
        blanked = ambient_blanked()
        try:
            self.proc = self._popen(self.plan['launch']['runner_argv'], cwd=self.state_dir, stdout=log, stderr=subprocess.STDOUT,
                                    start_new_session=True, env=runner_env())
        finally:
            log.close()
        # names of ambient keys stripped from the runner env (only when there were any: an unstripped start records nothing new)
        self._event('RUNNER_STARTED', pid=self.proc.pid, argv=self.plan['launch']['runner_argv'],
                    **({'ambient_blanked': blanked} if blanked else {}))
        t0 = self._clock()
        while self.proc.poll() is None:
            stop = self._stop_present()
            if stop:
                self._sigint_once('STOP present: %s' % stop)
                self._wait(self.unwind_s, 'runner did not unwind after STOP')
                break
            if self._clock() - t0 > wall:
                self._sigint_once('wall bound %ss exceeded' % wall)
                self._wait(self.unwind_s, 'runner did not unwind after the wall bound')
                break
            self._sample_host()
            self._world_access_poll()
            self._sleep(poll_s)
        self._event('RUNNER_EXITED', returncode=self.proc.returncode)
        self._settle_descendants('after the runner exited')
        self.stage = self._collect()
        return {'status': self._fact('baseline'), 'stage': self.stage['summary']}

    def _collect(self):
        st = self.state_dir
        summary = dict(stage_summary(st), stopped_by_backend=self.sigint_sent)
        facts = {}
        if self.reader is not None and summary['experiment_exec_attempted']:
            try:
                facts = self.reader(st) or {}
            except Exception as e:   # noqa: BLE001 - evidence is never invented
                facts = {'reader_error': '%s: %s' % (type(e).__name__, e)}
        return {'summary': summary, 'facts': facts}

    def _fact(self, phase):
        v = (self.stage or {}).get('facts', {}).get(phase)
        return v if v in ('MEASURED', 'INJECTED', 'OBSERVED', 'NOT_OBSERVED', 'RECOVERED', 'NOT_RECOVERED', NO_FAULT) else UNKNOWN

    def inject(self, spec, step):
        s = (self.stage or {}).get('summary') or {}
        if 'BARRIER-EVIDENCE.jsonl' in s.get('evidence_missing', ['BARRIER-EVIDENCE.jsonl']):
            return {'status': UNKNOWN, 'reason': 'no barrier evidence: whether the experiment ran is unknown'}
        if not s.get('experiment_exec_attempted'):
            return {'status': 'NOT_INJECTED', 'reason': 'the barrier never released the experiment (states %s)' % s.get('barrier_states')}
        return {'status': self._fact('injection'), 'by': 'the arena executor, inside the guarded stage'}

    def inject_control(self, spec):
        """A healthy control (no step): NO_FAULT once the executor's records show its control action COMPLETED with no fault
        (executor_evidence), else what is known of the stage."""
        s = (self.stage or {}).get('summary') or {}
        if 'BARRIER-EVIDENCE.jsonl' in s.get('evidence_missing', ['BARRIER-EVIDENCE.jsonl']):
            return {'status': UNKNOWN, 'reason': 'no barrier evidence: whether the experiment ran is unknown'}
        if not s.get('experiment_exec_attempted'):
            return {'status': 'NOT_RUN', 'reason': 'the barrier never released the experiment (states %s)' % s.get('barrier_states')}
        facts = (self.stage or {}).get('facts') or {}
        return {'status': self._fact('injection'), 'control_status': facts.get('control_status'),
                'by': 'the arena executor, inside the guarded stage'}

    def observe(self, spec, timeline):
        eff = self._fact('effect')
        return {'status': 'OK' if eff != UNKNOWN else UNKNOWN,
                'effect': {'observed': True if eff == 'OBSERVED' else (False if eff == 'NOT_OBSERVED' else None)}}

    def remediate(self, spec, decision):
        raise BackendRefused('application remediation is not authorized in the guarded arena backend (P3: OBSERVE)')

    def recovery(self, spec):
        return {'status': self._fact('recovery'), 'guard_outcome': ((self.stage or {}).get('summary') or {}).get('guard_outcome')}

    def seal(self, spec):
        if self.proc is None or self.proc.poll() is None:
            return {'status': 'NOT_SEALED', 'reason': 'the stage is not finished'}
        if not os.path.isfile(os.path.join(self.state_dir, 'GUARD-RESULT.json')):
            return {'status': 'NOT_SEALED', 'reason': 'no guard result: the guard may still be running'}
        alive = self._descendants()
        if alive:
            return {'status': 'NOT_SEALED', 'reason': 'descendant processes still run, the evidence could still change: %s' % alive}
        if self.stage is not None:
            with open(os.path.join(self.state_dir, 'STAGE-SUMMARY.json'), 'x') as f:
                json.dump({'schema': SCHEMA, 'plan_sha256': self.plan_sha256, 'boundary': self.boundary, 'summary': self.stage['summary'],
                           'facts': self.stage['facts'], 'backend_events': self.events}, f, indent=1, sort_keys=True)
        lines = []
        for d, dirs, files in os.walk(self.state_dir):
            for n in files:
                p = os.path.join(d, n)
                rel = os.path.relpath(p, self.state_dir)
                if rel == sealmod.MANIFEST or os.path.islink(p):
                    continue
                lines.append('%s  %s\n' % (sealmod.sha256_file(p), rel))
        manifest = ''.join(sorted(lines, key=lambda x: x.split('  ', 1)[1].encode())).encode()
        mp = os.path.join(self.state_dir, sealmod.MANIFEST)
        fd = os.open(mp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
        try:
            os.write(fd, manifest)
        finally:
            os.close(fd)
        pin = sealmod.sha256_bytes(manifest)
        chk = sealmod.verify_structure(self.state_dir, pin=pin, full=True)   # returns a result; it never raises
        if not chk['ok']:
            return {'status': 'SEAL_FAILED', 'problems': chk['problems'], 'stage_dir': self.state_dir}
        return {'status': 'OK', 'sha256': pin, 'stage_dir': self.state_dir, 'files': chk['files']}

    def cleanup(self, spec):
        try:
            if self.proc is not None and self.proc.poll() is None:
                self._sigint_once('cleanup after a lifecycle failure')
                self._wait(self.unwind_s, 'runner did not unwind during cleanup')
            if self.proc is not None:
                self._settle_descendants('cleanup')
            present = self._namespace_present()
            s = ((self.stage or {}).get('summary') or {}) if self.proc is not None else {}
            if self.proc is None:
                status = 'NOT_STARTED'   # nothing was started by this backend; a pre-existing namespace is not ours
            elif self.surviving_descendants:
                status = 'FAILED_CLEANUP'    # a run descendant is still alive after SIGKILL
            elif self.stopped_descendants:
                status = 'CLEANUP_UNKNOWN'   # descendants had to be killed: their cleanup is not verified
            elif present is False and s.get('guard_cleanup_verified') is True and s.get('namespace_present_after') is False:
                status = 'CLEAN'
            elif present is True or s.get('namespace_present_after') is True:
                status = 'FAILED_CLEANUP'
            else:
                status = 'CLEANUP_UNKNOWN'
            access = None
            if self.world_access is not None and self.proc is not None:
                try:   # the executor's RBAC in the world goes with it, verified (local_env.WorldRbac.teardown)
                    access = self.world_access.teardown(self.namespace)
                except Exception as x:   # noqa: BLE001 - an unverified removal is reported, never raised past cleanup
                    access = {'status': 'NOT_VERIFIED', 'reason': '%s: %s' % (type(x).__name__, x)}
                if status == 'CLEAN' and access.get('status') != 'VERIFIED':
                    status = 'CLEANUP_UNKNOWN'
            rec = {'status': status, 'namespace': self.namespace, 'namespace_present_now': present,
                   'guard_cleanup_verified': s.get('guard_cleanup_verified'), 'runner_namespace_present_after': s.get('namespace_present_after'),
                   'stopped_descendants': self.stopped_descendants, 'surviving_descendants': self.surviving_descendants}
            if access is not None:
                rec['world_rbac'] = {k: access.get(k) for k in ('status', 'reason', 'verified_gone', 'remaining', 'world_record_removed')}
            if status not in ('CLEAN', 'NOT_STARTED'):
                rec['escalation'] = os.path.join(self.plan['run_dir'], 'ESCALATION.json')
                with open(rec['escalation'], 'w') as f:
                    json.dump(dict(rec, action_required='operator: verify and remove namespace %s and any fault it owns; the '
                                                         'backend never deletes (single writer)' % self.namespace), f, indent=1)
            return rec
        finally:
            self._release_lock()


def verdict_for(expected):
    """The lifecycle evaluator bound to one expected episode (F3)."""
    return lambda sealed: independent_verdict(sealed, expected)


def independent_verdict(sealed, expected=None):
    """Episode verdict from the SEALED stage only (no runner involvement). Missing evidence stays INCONCLUSIVE, never PASS.
    Without an expected episode the evidence is unbound, so it is never VALID_EXECUTION; a stage that records another
    episode, seed or fault is INVALID."""
    if not isinstance(sealed, dict) or sealed.get('status') != 'OK':
        return {'verdict': 'INCONCLUSIVE', 'reason': 'the stage was not sealed', 'execution_validity': UNKNOWN}
    chk = sealmod.verify_structure(sealed['stage_dir'], pin=sealed['sha256'], full=True)   # returns a result; never raises
    if not chk['ok']:
        return {'verdict': 'INVALID', 'reason': 'seal verification failed: %s' % '; '.join(chk['problems'][:5]),
                'execution_validity': 'INVALID'}
    d = sealed['stage_dir']
    s = stage_summary(d)            # re-derived from the sealed raw files, not from the backend's STAGE-SUMMARY
    ev = executor_evidence(d, expected)   # the executor's own episode records inside the seal, against the expected episode
    guard_ok = (s['barrier_ready'] and s['experiment_exec_attempted'] and s['runner_result'] == 'COMPLETE'
                and s['guard_outcome'] == 'EXPERIMENT_EXITED' and s['guard_cleanup_verified'] is True
                and s['namespace_present_after'] is False)
    control = isinstance(expected, dict) and bool(expected.get('control'))
    # a healthy control: no fault; its action COMPLETED (executor_evidence: injection NO_FAULT) instead of injected and removed
    exec_ok = ev['available'] and ev['injection'] == (NO_FAULT if control else 'INJECTED') and ev['fault_removed'] is True \
        and ev['cleanup_state'] == 'COMPLETE'
    missing = list(s['evidence_missing']) + ([] if ev['available'] else ['executor episode records (%s)' % ev.get('reason')])
    if not isinstance(expected, dict):
        missing.append('no expected episode binding: the evidence is not bound to an intended episode')
        exec_ok = False
    failure = [why for why, bad in (
        ('runner %s' % s['runner_result'], s['runner_result'] in ('STOPPED', 'ABORTED')),
        ('guard %s' % s['guard_outcome'], s['guard_outcome'] in ('ABORTED', 'GUARD_ERROR_ABORT', 'GUARD_LOST')),
        ('guard cleanup not verified', s['guard_cleanup_verified'] is False),
        ('namespace left behind', s['namespace_present_after'] is True),
        ('barrier refused', 'REFUSED' in s['barrier_states']),
        ('executor reports the fault not injected', ev['injection'] == 'NOT_INJECTED'),
        ('executor reports the fault not removed', ev['available'] and ev['fault_removed'] is False),
        ('the healthy control action did not complete (%s)' % ev.get('reason'),
         control and ev['available'] and ev.get('control_status') not in (None, CONTROL_COMPLETED)),
        ('the stage records another episode, seed or fault (%s)' % ev.get('reason'), ev.get('binding_mismatch') is True)) if bad]
    if guard_ok and exec_ok:
        verdict = 'VALID_EXECUTION'      # every required fact is present and positive
    elif failure:
        verdict = 'INVALID'              # an explicit failure signal
    else:
        verdict = 'INCONCLUSIVE'         # missing or unknown evidence: never upgraded
    return {'verdict': verdict, 'execution_validity': {'VALID_EXECUTION': 'VALID', 'INVALID': 'INVALID'}.get(verdict, UNKNOWN),
            'failures': failure,
            'fault_manifestation': ev['effect'] if ev['effect'] in ('OBSERVED', 'NOT_OBSERVED', NO_FAULT) else UNKNOWN,
            **({'control': ev.get('control')} if control else {}),
            'baseline': ev['baseline'], 'injection': ev['injection'], 'recovery': ev['recovery'], 'fault_removed': ev['fault_removed'],
            'episode_id': ev.get('episode_id'), 'missing': missing,
            # kept separate from execution validity and manifestation (project rule K); FACTORY never claims either
            'training_eligibility': 'NOT_ASSESSED', 'scientific_qualification': 'NOT_CLAIMED',
            'guard_outcome': s['guard_outcome'], 'barrier_states': s['barrier_states'], 'seal_sha256': sealed['sha256']}
