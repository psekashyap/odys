"""Common experiment lifecycle (odys.factory.v2.lifecycle.v1).

DISCOVERY -> ADMISSION -> BASELINE -> FAULT_INJECTION -> OBSERVATION -> REMEDIATION -> RECOVERY_EVALUATION
          -> INDEPENDENT_VERDICT -> EVIDENCE_FINALIZATION -> CLEANUP

One lifecycle serves every family, profile and compound spec. The experiment WRITER is the backend (the deterministic arena
executor in production); this module sequences it, journals every transition into an append-only hash-chained event log, and
enforces the invariants that do not depend on the backend:
  - the remediation mode is read once from the signed spec; any attempt to change it mid-run raises ModeLocked;
  - an emergency STOP latch is checked before every phase; on STOP, or on any exception, the run jumps to CLEANUP;
  - CLEANUP (experiment-safety restoration: fault removal, namespace destroy) always runs and is never skipped or disabled, in
    both remediation modes; application REMEDIATION is a separate phase that runs only when the mode is true;
  - the independent verdict is supplied by an evaluator callable that receives the sealed evidence, never by the runner;
  - nothing proceeds past ADMISSION unless the admission verdict is ADMISSIBLE.

Execution mode (P2C). `execution_mode` is separate from FACTORY_AUTO_REMEDIATION, is chosen when the Run is built and is
locked for its lifetime (ModeLocked):
  None (legacy)  the gate is admission['verdict'] == 'ADMISSIBLE', exactly as before.
  QUALIFY        the admission record must be bound to this run (stamp, spec sha, stamped environment sha, mode) and its
                 QUALIFY mode_decision is re-projected here from the record's causes. Nothing is waived, so the legacy
                 verdict and the re-projection must both be ADMISSIBLE.
  FACTORY        the same binding checks, plus execution_admission ADMISSIBLE and every EXECUTION_SAFETY_PREREQUISITES
                 entry VERIFIED in the record. The record's safety claims are NOT trusted:
                 - Without factory_inputs the lifecycle has no trusted verifier, and FACTORY refuses before any backend call.
                 - With factory_inputs ({policy, policy_store, launch}) the lifecycle runs admission.execution_safety ITSELF,
                   at the ADMISSION boundary: release re-verified, guard config re-derived from the ADOPTED policy, staged
                   plan, interpreter and STOP via launch_prep.verify_boundary. It re-projects the record's causes with that
                   trusted result, and requires the backend to be the guarded arena backend bound to exactly that verified
                   plan (backend.guarded_plan_sha256). There is no unguarded fallback, flag or override.
                 A stamp is integrity, not authorization.
A cleanup status of FAILED* or CLEANUP_UNKNOWN makes the run FAILED: a failed cleanup is never a COMPLETE run.
Interruption (F5): a KeyboardInterrupt, a SystemExit or a SIGTERM delivered to the lifecycle process while execute() runs
(SIGTERM is turned into an exception while execute runs in the main thread) ends the workflow INTERRUPTED: CLEANUP still runs
(further SIGTERM / SIGINT during CLEANUP are deferred until the record is written, S12),
EPISODE.json is still written (atomically: temp file + rename, so an interruption never leaves a truncated record), the
episode is never VALID, and the interruption is re-raised to the caller afterwards.

Workflow vs episode (P4): `outcome` (kept for legacy callers, also `workflow_status`) says only how the WORKFLOW ended. Whether an
EPISODE succeeded is `episode_result`:
  NOT_RUN               refused, or no fault step was ever reported;
  VALID_EPISODE         workflow COMPLETE, every fault step INJECTED, independent verdict VALID_EXECUTION with a known fault
                        manifestation (OBSERVED / NOT_OBSERVED), cleanup CLEAN;
  INVALID_EPISODE       the independent verdict says INVALID;
  INCONCLUSIVE_EPISODE  anything else (missing evidence, unknown injection or manifestation, unverified cleanup).
`experiment_success` is true only for VALID_EPISODE with manifestation OBSERVED. Neither is a P3 acceptance claim.
"""
import json
import os
import signal
import threading

from . import admission as admission_mod, common, spec as specmod

PHASES = ('DISCOVERY', 'ADMISSION', 'BASELINE', 'FAULT_INJECTION', 'OBSERVATION', 'REMEDIATION', 'RECOVERY_EVALUATION',
          'INDEPENDENT_VERDICT', 'EVIDENCE_FINALIZATION', 'CLEANUP')
TERMINAL = ('COMPLETE', 'REFUSED', 'STOPPED', 'FAILED', 'INTERRUPTED')
EXECUTION_MODES = admission_mod.MODES


class ModeLocked(RuntimeError):
    pass


class Terminated(BaseException):
    """SIGTERM delivered to the lifecycle process while execute() runs."""


def _raise_terminated(signum, frame):
    raise Terminated('signal %d' % signum)


class Stopped(RuntimeError):
    pass


class EventLog:
    """Append-only JSONL with a sha256 chain (each event carries prev and its own hash)."""

    def __init__(self, path):
        self.path = path
        self.head = '0' * 64
        self.seq = 0
        if os.path.exists(path):
            for line in open(path):
                e = json.loads(line)
                self.head, self.seq = e['sha256'], e['seq']

    def append(self, kind, **data):
        self.seq += 1
        e = {'seq': self.seq, 'at': common.utcnow(), 'kind': kind, 'prev': self.head}
        e.update(data)
        e['sha256'] = common.sha256_obj(e)
        with open(self.path, 'a') as f:
            f.write(json.dumps(e, sort_keys=True) + '\n')
            f.flush()
            os.fsync(f.fileno())
        self.head = e['sha256']
        return e


def verify_log(path):
    prev, seq, errs = '0' * 64, 0, []
    with open(path) as f:
        lines = f.readlines()
    for i, line in enumerate(lines, 1):
        e = json.loads(line)
        body = {k: v for k, v in e.items() if k != 'sha256'}
        if e.get('prev') != prev:
            errs.append('line %d: prev mismatch' % i)
        if common.sha256_obj(body) != e.get('sha256'):
            errs.append('line %d: hash mismatch' % i)
        if e.get('seq') != seq + 1:
            errs.append('line %d: seq gap' % i)
        prev, seq = e.get('sha256'), e.get('seq', seq + 1)
    return {'ok': not errs, 'errors': errs, 'events': seq, 'head': prev}


class Backend:
    """The experiment writer. Implementations: ArenaBackend (production executor), FakeBackend (tests)."""

    def baseline(self, spec):
        raise NotImplementedError

    def inject(self, spec, step):
        raise NotImplementedError

    def observe(self, spec, timeline):
        raise NotImplementedError

    def remediate(self, spec, decision):
        raise NotImplementedError

    def recovery(self, spec):
        raise NotImplementedError

    def seal(self, spec):
        raise NotImplementedError

    def cleanup(self, spec):
        raise NotImplementedError


class Run:
    def __init__(self, spec, run_dir, backend, evaluator, remediation_policy, stop_paths=(), execution_mode=None,
                 factory_inputs=None):
        why = specmod.validate(spec)
        if why:
            raise ValueError('invalid spec: %s' % '; '.join(why))
        if execution_mode is not None and execution_mode not in EXECUTION_MODES:
            raise ValueError('execution_mode %r is not one of %s (or None for the legacy gate)' % (execution_mode, EXECUTION_MODES))
        self._execution_mode = execution_mode
        self._factory_inputs = factory_inputs if isinstance(factory_inputs, dict) else None
        os.makedirs(run_dir, exist_ok=True)
        self.spec = spec
        self.spec_sha256 = specmod.spec_sha256(spec)
        self._mode = bool(spec['factory_auto_remediation'])
        self.backend, self.evaluator, self.policy = backend, evaluator, remediation_policy
        self.stop_paths = tuple(stop_paths) + (os.path.join(run_dir, 'STOP'),)
        self.log = EventLog(os.path.join(run_dir, 'EVENTS.jsonl'))
        self.run_dir = run_dir
        self.state = 'CREATED'
        self.record = {'schema': common.schema('episode'), 'experiment_id': spec['experiment_id'], 'seed': spec['seed'],
                       'spec_sha256': self.spec_sha256, 'factory_auto_remediation': self._mode,
                       'environment': spec['environment'], 'profile': spec['profile'],
                       'steps': [{'step_id': s['step_id'], 'family': s['family'], 'target': s['target']} for s in spec['steps']],
                       'phases': {}, 'remediation': None, 'verdict': None, 'cleanup': None}
        if isinstance(spec.get('control'), dict) and not spec['steps']:
            self.record['control'] = dict(spec['control'])     # a healthy control: what ran instead of a fault (no step)
        if execution_mode is not None:
            self.record['execution_mode'] = execution_mode

    @property
    def factory_auto_remediation(self):
        return self._mode

    @factory_auto_remediation.setter
    def factory_auto_remediation(self, value):
        raise ModeLocked('FACTORY_AUTO_REMEDIATION is fixed by the signed spec (%s) and cannot change during a run' % self._mode)

    @property
    def execution_mode(self):
        return self._execution_mode

    @execution_mode.setter
    def execution_mode(self, value):
        raise ModeLocked('execution_mode is fixed when the Run is built (%s) and cannot change during a run' % self._execution_mode)

    def _admission_gate(self, environment, admission):
        """Explicit-mode gate. Returns (admit, result). Never raises: any error refuses."""
        mode, reasons = self._execution_mode, []
        md, claimed_safety, trusted_safety = {}, None, None
        try:
            if not isinstance(admission, dict) or admission.get('schema') != common.schema('admission'):
                reasons.append('not an %s record' % common.schema('admission'))
                admission = admission if isinstance(admission, dict) else {}
            if not admission.get('content_sha256') or not common.verify_stamp(admission):
                reasons.append('admission stamp missing or invalid (content_sha256 does not match the record)')
            if admission.get('spec_sha256') != self.spec_sha256:
                reasons.append('admission binds spec %s, this run is %s' % (str(admission.get('spec_sha256'))[:12],
                                                                             self.spec_sha256[:12]))
            env_sha = (environment or {}).get('content_sha256')
            if not env_sha or not common.verify_stamp(environment):
                reasons.append('the discovered environment record is unstamped or its stamp is invalid')
            if admission.get('environment_sha256') != env_sha:
                reasons.append('admission binds environment %s, the run was given %s' % (
                    str(admission.get('environment_sha256'))[:12], str(env_sha)[:12]))
            if self.spec['environment'].get('environment_sha256') != env_sha:
                reasons.append('the signed spec binds another environment record')
            md = admission.get('mode_decision') if isinstance(admission.get('mode_decision'), dict) else {}
            if not md:
                reasons.append('admission has no mode_decision (re-run admission with mode=%s)' % mode)
            if md and md.get('schema') != common.schema('mode-admission'):
                reasons.append('mode_decision schema %r' % md.get('schema'))
            if md and md.get('mode') != mode:
                reasons.append('mode_decision is for %r, this run is %s' % (md.get('mode'), mode))
            verdict, causes = admission.get('verdict'), admission.get('causes')
            if not isinstance(causes, list):
                reasons.append('admission causes missing')
                causes = []
            implied = next((c for c in admission_mod.PRECEDENCE if any(isinstance(x, dict) and x.get('class') == c
                                                                       for x in causes)), 'ADMISSIBLE')
            if verdict != implied:
                reasons.append('verdict %r is not the verdict its causes imply (%s)' % (verdict, implied))
            if md and md.get('legacy_verdict') != verdict:
                reasons.append('mode_decision.legacy_verdict %r != verdict %r' % (md.get('legacy_verdict'), verdict))
            # Re-project here from the causes. The public projection never accepts safety claims.
            mine = admission_mod.mode_decision(causes, verdict, mode, self.spec)
            if md and md.get('execution_admission') != mine['execution_admission'] and mode == 'QUALIFY':
                reasons.append('mode_decision.execution_admission %r disagrees with the re-projection %r' % (
                    md.get('execution_admission'), mine['execution_admission']))
            if md.get('execution_admission') != 'ADMISSIBLE':
                reasons.append('execution_admission is %r' % md.get('execution_admission'))
            if mode == 'QUALIFY':
                if verdict != 'ADMISSIBLE':
                    reasons.append('QUALIFY waives nothing: verdict is %r' % verdict)
                if mine['execution_admission'] != 'ADMISSIBLE':
                    reasons.append('re-projected QUALIFY decision is %r' % mine['execution_admission'])
            else:
                es = md.get('execution_safety') if isinstance(md.get('execution_safety'), dict) else {}
                claimed_safety = es.get('verdict')
                if claimed_safety != 'VERIFIED':
                    reasons.append('execution_safety.verdict is %r' % claimed_safety)
                got = {p.get('id'): p.get('status') for p in es.get('prerequisites') or [] if isinstance(p, dict)}
                for pid in admission_mod.EXECUTION_SAFETY_PREREQUISITES:
                    if got.get(pid) != 'VERIFIED':
                        reasons.append('execution_safety.%s is %r' % (pid, got.get(pid)))
                unknown = sorted(str(k) for k in got if k not in admission_mod.EXECUTION_SAFETY_PREREQUISITES)
                if unknown:
                    reasons.append('unknown execution_safety prerequisites %s (fail closed)' % unknown)
                # Trust boundary: the record's claims are not evidence.
                fi = self._factory_inputs
                if fi is None:
                    if mine['execution_admission'] != 'ADMISSIBLE':
                        reasons.append('lifecycle re-projection without untrusted safety claims is %r' % mine['execution_admission'])
                    reasons.append('FACTORY execution refused: no trusted runtime guard/release verifier is available to '
                                   'the lifecycle (no factory_inputs); admission-record safety claims are not trusted')
                else:
                    self._check_stop()
                    # the shared projection (admission.lifecycle_projection): admit()'s governed lifts, verified again here
                    trusted, proj = admission_mod.lifecycle_projection(admission, self.spec, environment, fi.get('policy'),
                                                                       fi.get('policy_store'), fi.get('launch'))
                    trusted_safety = trusted['verdict']
                    self.record['trusted_execution_safety'] = trusted
                    for p in trusted['prerequisites']:
                        if p['status'] != 'VERIFIED':
                            reasons.append('lifecycle-verified %s is %s: %s' % (p['id'], p['status'], p['detail'][:300]))
                    if proj['execution_admission'] != 'ADMISSIBLE':
                        reasons.append('lifecycle projection with lifecycle-verified safety is %r: %s' % (
                            proj['execution_admission'], [b['check'] for b in proj['blocking_causes']][:8]))
                    rb = next((p for p in trusted['prerequisites'] if p['id'] == 'runtime_guard_binding'), {})
                    plan_sha = (rb.get('evidence') or {}).get('plan_sha256')
                    if not plan_sha or getattr(self.backend, 'guarded_plan_sha256', None) != plan_sha:
                        reasons.append('FACTORY needs the guarded arena backend bound to the verified launch plan '
                                       '(no unguarded fallback)')
        except Exception as e:  # noqa: BLE001 - a gate error never admits
            reasons.append('admission gate raised %s: %s (refused)' % (type(e).__name__, e))
        admit = not reasons
        result = {'status': 'ADMISSIBLE' if admit else 'REFUSED', 'execution_mode': mode,
                  'admission_sha256': (admission or {}).get('content_sha256') if isinstance(admission, dict) else None,
                  'legacy_verdict': (admission or {}).get('verdict') if isinstance(admission, dict) else None,
                  'claimed_execution_admission': md.get('execution_admission'),
                  'claimed_execution_safety': claimed_safety,
                  'trusted_execution_safety': None if mode == 'QUALIFY' else (trusted_safety or 'NOT_VERIFIED'),
                  'checked_by': 'lifecycle.Run._admission_gate', 'reasons': reasons}
        return admit, result

    def _check_stop(self):
        for p in self.stop_paths:
            if os.path.exists(p):
                raise Stopped('STOP latch %s' % p)

    def _enter(self, phase, **data):
        self._check_stop()
        self.state = phase
        self.log.append('PHASE_ENTER', phase=phase, **data)

    def _exit(self, phase, result):
        self.record['phases'][phase] = result
        self.log.append('PHASE_EXIT', phase=phase, status=(result or {}).get('status', 'OK'))

    def execute(self, environment, admission):
        extra = {} if self._execution_mode is None else {'execution_mode': self._execution_mode}
        self.log.append('RUN_START', spec_sha256=self.spec_sha256, factory_auto_remediation=self._mode,
                        environment_sha256=environment.get('content_sha256'), **extra)
        outcome, interrupted = 'FAILED', None
        prev = None
        if threading.current_thread() is threading.main_thread():
            prev = signal.signal(signal.SIGTERM, _raise_terminated)
        try:
            self._enter('DISCOVERY')
            self._exit('DISCOVERY', {'status': 'OK', 'environment_sha256': environment.get('content_sha256')})
            self._enter('ADMISSION')
            if self._execution_mode is None:
                self._exit('ADMISSION', {'status': admission['verdict'], 'admission_sha256': admission.get('content_sha256')})
                admitted = admission['verdict'] == 'ADMISSIBLE'
            else:
                admitted, gate = self._admission_gate(environment, admission)
                self.record['admission_gate'] = gate
                self.log.append('ADMISSION_GATE', **{k: gate[k] for k in (
                    'execution_mode', 'admission_sha256', 'status', 'legacy_verdict', 'claimed_execution_admission',
                    'claimed_execution_safety', 'trusted_execution_safety', 'reasons')})
                self._exit('ADMISSION', gate)
            if not admitted:
                outcome = 'REFUSED'
                try:
                    return self._finish(outcome, cleanup_needed=False)
                finally:
                    # this early return skips the restore below: put the caller's SIGTERM handler back here too, so a
                    # refused episode never leaves _raise_terminated installed in a long-lived (campaign) process
                    if prev is not None:
                        signal.signal(signal.SIGTERM, prev)
            tl = specmod.timeline(self.spec)
            self._enter('BASELINE')
            self._exit('BASELINE', self.backend.baseline(self.spec))
            self._enter('FAULT_INJECTION', timeline_kind=tl['kind'])
            inj = {}
            for sid in tl['order']:
                step = next(s for s in self.spec['steps'] if s['step_id'] == sid)
                inj[sid] = self.backend.inject(self.spec, step)
                self.log.append('FAULT_STEP', step=sid, family=step['family'], start_s=tl['start_s'][sid],
                                result=inj[sid].get('status'))
            if tl['kind'] == 'control':
                # a healthy control injects nothing: the phase records the executor's own no-fault fact (NO_FAULT once the
                # control action completed) and the control it ran, never a step
                ctl = self.backend.inject_control(self.spec) if hasattr(self.backend, 'inject_control') else {'status': 'UNKNOWN'}
                self.log.append('CONTROL', control=(self.spec.get('control') or {}).get('kind'), result=ctl.get('status'))
                self._exit('FAULT_INJECTION', {'status': 'NO_FAULT' if ctl.get('status') == 'NO_FAULT' else 'PARTIAL', 'steps': {},
                                               'control': dict(ctl, kind=(self.spec.get('control') or {}).get('kind'))})
            else:
                self._exit('FAULT_INJECTION', {'status': 'OK' if all(v.get('status') == 'INJECTED' for v in inj.values())
                                               else 'PARTIAL', 'steps': inj})
            self._enter('OBSERVATION')
            obs = self.backend.observe(self.spec, tl)
            self._exit('OBSERVATION', obs)
            self._enter('REMEDIATION', factory_auto_remediation=self._mode)
            decision = self.policy.decide(self.spec, obs, self._mode)
            if decision.get('action') and self._mode:
                self.log.append('REMEDIATION_STARTED', action=decision['action'], targets=decision.get('targets'))
                res = self.backend.remediate(self.spec, decision)
                self.log.append('REMEDIATION_FINISHED', outcome=res.get('status'))
            else:
                res = {'status': 'NOT_PERFORMED', 'reason': decision.get('reason')}
            self.record['remediation'] = {'decision': decision, 'result': res, 'mode': self._mode}
            self._exit('REMEDIATION', res)
            self._enter('RECOVERY_EVALUATION')
            rec = self.backend.recovery(self.spec)
            sealed = self.backend.seal(self.spec)  # raw evidence sealed BEFORE anyone judges it
            rec = dict(rec, sealed=sealed)
            self._exit('RECOVERY_EVALUATION', rec)
            self._enter('INDEPENDENT_VERDICT')
            verdict = self.evaluator(sealed)
            self.record['verdict'] = verdict
            self._exit('INDEPENDENT_VERDICT', {'status': verdict.get('verdict', 'NONE')})
            self._enter('EVIDENCE_FINALIZATION')
            self.record['evidence'] = {'sealed': sealed, 'verdict_sha256': common.sha256_obj(verdict)}
            self._exit('EVIDENCE_FINALIZATION', {'status': 'OK'})
            outcome = 'COMPLETE'
        except Stopped as e:
            self.log.append('STOPPED', reason=str(e))
            outcome = 'STOPPED'
        except Exception as e:  # noqa: BLE001 - any failure still cleans up
            self.log.append('FAILED', error='%s: %s' % (type(e).__name__, e))
            outcome = 'FAILED'
        except (KeyboardInterrupt, SystemExit, Terminated) as e:
            self.log.append('INTERRUPTED', error='%s: %s' % (type(e).__name__, e))
            outcome, interrupted = 'INTERRUPTED', e
        deferred, prev_int = [], None
        if prev is not None:   # S12: a further SIGTERM or SIGINT must not abort CLEANUP: deferred, re-raised afterwards
            signal.signal(signal.SIGTERM, lambda signum, frame: deferred.append(signum))
            prev_int = signal.signal(signal.SIGINT, lambda signum, frame: deferred.append(signum))
        try:
            return self._finish(outcome, cleanup_needed=True)
        finally:
            if prev is not None:
                signal.signal(signal.SIGTERM, prev)
                signal.signal(signal.SIGINT, prev_int)
            if interrupted is not None:
                raise interrupted
            if deferred:
                if deferred[0] == signal.SIGINT:
                    raise KeyboardInterrupt('SIGINT deferred until cleanup finished')
                raise Terminated('signal %d (deferred until cleanup finished)' % deferred[0])

    def _episode_result(self, outcome):
        v = self.record.get('verdict') if isinstance(self.record.get('verdict'), dict) else {}
        steps = (self.record['phases'].get('FAULT_INJECTION') or {}).get('steps') or {}
        cleanup = (self.record.get('cleanup') or {}).get('status')
        manifestation = v.get('fault_manifestation') if v.get('fault_manifestation') in ('OBSERVED', 'NOT_OBSERVED') else 'UNKNOWN'
        if isinstance(self.spec.get('control'), dict) and not self.spec.get('steps') and outcome != 'REFUSED':
            return self._control_result(outcome, v, cleanup)
        if outcome == 'REFUSED' or not steps:
            return {'result': 'NOT_RUN', 'fault_manifestation': 'UNKNOWN', 'reasons': ['no fault step was reported']}
        why = []
        if outcome != 'COMPLETE':
            why.append('workflow %s' % outcome)
        bad = sorted(k for k, s in steps.items() if (s or {}).get('status') != 'INJECTED')
        if bad:
            why.append('injection not established for %s' % bad)
        if v.get('verdict') != 'VALID_EXECUTION':
            why.append('independent verdict %r' % v.get('verdict'))
        if manifestation == 'UNKNOWN':
            why.append('fault manifestation unknown')
        if cleanup != 'CLEAN':
            why.append('cleanup %r' % cleanup)
        result = 'VALID_EPISODE' if not why else (
            'INVALID_EPISODE' if v.get('verdict') == 'INVALID' or v.get('execution_validity') == 'INVALID' else 'INCONCLUSIVE_EPISODE')
        return {'result': result, 'fault_manifestation': manifestation, 'reasons': why}

    def _control_result(self, outcome, v, cleanup):
        """A healthy control's result: VALID_EPISODE when the workflow completed, the independent verdict is VALID_EXECUTION
        (no fault in the executor's records, the control action COMPLETED) and cleanup is CLEAN; its manifestation is
        NO_FAULT (there is nothing to manifest)."""
        ctl = (self.record['phases'].get('FAULT_INJECTION') or {}).get('control') or {}
        why = []
        if outcome != 'COMPLETE':
            why.append('workflow %s' % outcome)
        if ctl.get('status') != 'NO_FAULT':
            why.append('control action not completed (%s)' % (ctl.get('status') or 'not reported'))
        if v.get('verdict') != 'VALID_EXECUTION':
            why.append('independent verdict %r' % v.get('verdict'))
        if cleanup != 'CLEAN':
            why.append('cleanup %r' % cleanup)
        result = 'VALID_EPISODE' if not why else (
            'INVALID_EPISODE' if v.get('verdict') == 'INVALID' or v.get('execution_validity') == 'INVALID' else 'INCONCLUSIVE_EPISODE')
        return {'result': result, 'fault_manifestation': 'NO_FAULT' if v.get('fault_manifestation') == 'NO_FAULT' else 'UNKNOWN',
                'reasons': why, 'control': (self.spec.get('control') or {}).get('kind')}

    def _finish(self, outcome, cleanup_needed):
        if cleanup_needed:
            self.state = 'CLEANUP'
            self.log.append('PHASE_ENTER', phase='CLEANUP', reason=outcome)
            try:
                c = self.backend.cleanup(self.spec)
            except Exception as e:  # noqa: BLE001
                c = {'status': 'FAILED_CLEANUP', 'error': str(e)}
                outcome = 'FAILED'
            if str(c.get('status', '')).startswith('FAILED') or c.get('status') == 'CLEANUP_UNKNOWN':
                outcome = 'FAILED'   # a failed or unverifiable cleanup is never a COMPLETE run
            self.record['cleanup'] = c
            self.log.append('PHASE_EXIT', phase='CLEANUP', status=c.get('status'))
        self.state = outcome
        self.record['outcome'] = outcome
        self.record['workflow_status'] = outcome
        self.record['episode_result'] = self._episode_result(outcome)
        self.record['experiment_success'] = (self.record['episode_result']['result'] == 'VALID_EPISODE'
                                             and self.record['episode_result']['fault_manifestation'] in ('OBSERVED', 'NO_FAULT'))
        self.record['events'] = {'path': os.path.basename(self.log.path), 'head': self.log.head, 'count': self.log.seq}
        self.log.append('RUN_END', outcome=outcome)
        rec = common.stamp(self.record)
        path = os.path.join(self.run_dir, 'EPISODE.json')
        with open(path + '.tmp', 'w') as f:
            json.dump(rec, f, indent=1, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        os.replace(path + '.tmp', path)
        return rec
