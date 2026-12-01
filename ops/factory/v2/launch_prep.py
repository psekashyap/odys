"""Trusted launch preparation (P3C1; odys.factory.v2.launch-plan.v1). OFFLINE: it stages files and writes a plan. It never
starts a process, never contacts a cluster, and never permits a fault.

prepare() refuses unless guard_config.derive() returns VERIFIED. That in turn requires:
- release_proof.verify artifact VERIFIED: the candidate, a separate human GO, and the installed executables at the approved
  digests;
- an ADOPTED safety policy bound to the discovered environment (safety_policy.live_admissible).
It then:
  1. reads every source as a regular, non-symlink file, through a path with no symlink component, with O_NOFOLLOW:
     - the 8 approved executables from the release bin dir;
     - the guard (pin = compiled GuardV5SHA256, which must be exactly release_proof.GUARD_V5_SHA256, staged as
       tools/guard_v5_def010.py) and the runner (pin = compiled d9live.ToolPins[ToolRunner]), both from the release
       candidate;
     each must hash to its trusted pin.
  2. stages exact copies into a NEW private run directory. It is built under a temporary name and renamed into place only
     when complete:
     - directories 0700, then 0500 for bin/ and tools/;
     - Go executables 0500, which owner-executable needs;
     - Python guard, runner and RUNNER.json 0400. The runner and guard run as `python -I <file>`, so they need no
       execute bit.
     Each copy is written O_EXCL|O_NOFOLLOW and re-hashed after writing.
  3. writes RUNNER.json from the caller's base runner config. It REPLACES `thresholds` with the derived values (never the
     template's), and sets interval_s/consecutive from the compiled live policy; namespace, step and state_dir; guard =
     the staged guard; preflight.file_sha256 = the staged pins; preflight.cluster_uid = the discovered cluster. It then
     checks the result with guard_config.check_runner_config against the staged guard bytes.
  4. writes a stamped PLAN.json binding:
     - the spec sha, the environment sha and its fingerprint, the namespace, step and stage;
     - the release (candidate and GO hashes), the policy sha, the guard-config binding sha and the RUNNER.json sha;
     - every staged file hash and mode;
     - the exact runner argv.
Its status is PREPARED at most. execution_status is always NOT_EXECUTION_VERIFIED and fault_permitted is always false.

What a PREPARED plan does NOT prove (same-UID limits):
- The owner can chmod or replace staged files after preparation. verify_staged() re-checks them, but a check is not an
  exec: a later exec by path still has a check/execute window (P3C2).
- The Python interpreter is not pinned. It is recorded as UNPINNED.
- experiment_argv tools that are not among the staged files are listed as UNSTAGED.
- The historical runner starts the experiment BEFORE the guard. See GUARD_FIRST_FINDING: until a verified guard-ready barrier
  exists, fault_permitted() refuses.

guarded=True (P3C2, opt-in):
- The pinned startup_barrier.py is staged (0400). Its pin is guard.barrier_sha256 in the APPROVED release candidate, i.e. the
  barrier bytes at the release revision.
- config/BARRIER.json (0400) binds: the original experiment_argv; namespace, step and state_dir; the staged guard, runner
  and their pins; the bound thresholds, interval_s and consecutive; heartbeat_stale_s;
  timeout_s = min(heartbeat_stale_s, startup_timeout_s); and the run's STOP path.
- RUNNER.json experiment_argv becomes the barrier invocation, so the unchanged runner registers the WAITING barrier as the
  gate. The barrier execs the original argv only after it verifies guard readiness (startup_barrier.py).
- Still offline: the plan records guard_first BARRIER_PREPARED, and fault_permitted() still refuses. Nothing here
  observed a live guard.
"""
import copy
import json
import os
import re
import shutil
import stat
import sys
import tempfile

from . import common, family_inputs, guard_config, release_proof, safety_policy, spec as specmod

SCHEMA = common.schema('launch-plan')
GUARD_REL = 'tools/' + os.path.basename(release_proof.GUARD_PY)   # tools/guard_v5_def010.py
EXE_MODE, PY_MODE, CFG_MODE, DIR_MODE, RO_DIR_MODE = 0o500, 0o400, 0o400, 0o700, 0o500
NOT_EXECUTION_VERIFIED = guard_config.NOT_EXECUTION_VERIFIED
GUARD_FIRST_FINDING = (
    'runner.py main() starts experiment_argv (EXPERIMENT_STARTED) before the guard (GUARD_STARTED). The guard then waits up '
    'to 60 s for PIDS.json["gate"] and beats only after it. The only readiness signal is the runner supervision: '
    'heartbeat_stale_s and guard exit. Nothing holds the experiment before a guard is active, so fault injection before '
    'an active guard is not excluded by construction. Proposed minimal runner change (NOT applied; P3C2): start the '
    'experiment through an exec barrier, e.g. `python -I barrier.py <READY> <timeout> -- <argv>`. The barrier is the '
    'registered gate pid and blocks before exec. Then start the guard, and wait until GUARD-LEDGER.jsonl records '
    'GUARD_STARTED with the bound config sha and a first TICK with no breach and a fresh heartbeat. Only then write '
    '<READY>, and the barrier execs the experiment as the same pid and process group. On timeout or guard loss, kill the '
    'barrier before it ever execs.')


BARRIER_REQUIREMENTS = (
    'PIDS.json gate == barrier pid; runner == barrier parent; runner cmdline = bound runner + RUNNER.json + its sha256',
    'runner ledger: valid chain, EXPERIMENT_STARTED pgid == barrier pid, one GUARD_STARTED',
    'guard ledger: valid chain from GUARD_STARTED (not before EXPERIMENT_STARTED) with config_sha256 == sha256(RUNNER.json) '
    'and the bound thresholds / interval_s / consecutive',
    'guard pid identical in PIDS.json, both ledgers, alive, cmdline = bound guard + RUNNER.json',
    'latest TICK phase STARTING, no breaching, no streak, no older than heartbeat_stale_s; GUARD-HEARTBEAT fresh',
    'no ABORT.json, GUARD-RESULT.json, terminal guard record or STOP path; timeout_s bound',
)


# experiment argv/env tokens: the only way an experiment can name an executable or input is through a staged, pinned copy.
TOKEN = re.compile(r'\{(interpreter|run|state|bin_dir|tool:[a-z0-9_]+|file:[A-Za-z0-9._-]+|bin:[a-z0-9-]+)\}')
ANY_TOKEN = re.compile(r'\{[a-z_]+(?::[^{}]*)?\}')
FILE_NAME = re.compile(r'^[A-Za-z0-9._-]{1,64}$')


def measure_interpreter():
    """The host Python that will run runner, guard, barrier and Python tools: realpath, sha256, version. HOST_MEASURED, not
    release-attested: it is re-measured at the execution boundary and listed in the runner's own preflight pins."""
    real = os.path.realpath(sys.executable)
    data = _safe_read(real)
    return {'path': sys.executable, 'realpath': real, 'sha256': _sha(data), 'version': sys.version.split()[0],
            'status': 'HOST_MEASURED'}


class PrepRefused(RuntimeError):
    pass


def _no_symlink_path(path):
    a = os.path.abspath(path)
    if os.path.realpath(a) != a:
        raise PrepRefused('%s: a path component is a symlink or the path is substituted (realpath %s)' % (a, os.path.realpath(a)))
    return a


def _safe_read(path):
    """Bytes of a regular, non-symlink file reached through no symlink, read via O_NOFOLLOW (same inode as lstat)."""
    a = _no_symlink_path(path)
    try:
        st = os.lstat(a)
    except OSError as e:
        raise PrepRefused('%s: %s' % (a, e))
    if not stat.S_ISREG(st.st_mode):
        raise PrepRefused('%s: not a regular file' % a)
    fd = os.open(a, os.O_RDONLY | os.O_NOFOLLOW)
    try:
        fst = os.fstat(fd)
        if (fst.st_ino, fst.st_dev) != (st.st_ino, st.st_dev) or not stat.S_ISREG(fst.st_mode):
            raise PrepRefused('%s: replaced while being opened' % a)
        chunks = []
        while True:
            b = os.read(fd, 1 << 20)
            if not b:
                break
            chunks.append(b)
        return b''.join(chunks)
    finally:
        os.close(fd)


def _write_exact(path, data, mode):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    try:
        common.write_all(fd, data)     # every byte, or an error: never a silently short staged file
        os.fsync(fd)
    finally:
        os.close(fd)
    os.chmod(path, mode)


def _sha(b):
    return release_proof._sha_bytes(b)


def prepare(spec, environment, release, policy, policy_store, stage, namespace, step, base_runner_config, tool_sources, run_dir,
            guarded=False, experiment=None, stop_paths=(), expected=None):
    """Returns the plan dict: status PREPARED, or status REFUSED with reasons (and nothing staged).

    experiment (P3): {'tools': [ToolPins names], 'files': {name: source path}, 'argv': [...], 'env': {k: v}}. Tools are staged
    against the release candidate's compiled d9live.ToolPins; files are run inputs bound by hash. argv/env may name executables
    and inputs only through tokens: {interpreter} {tool:NAME} {file:NAME} {bin:NAME} {bin_dir} {state} {run}. Any other
    absolute path in the rendered argv is refused. stop_paths: operator/global STOP latches (absolute) the barrier also honours.
    expected (F3): family_inputs.expected_episode(...); when given, the namespace and the rendered experiment (factory-run argv
    or the staged LAUNCH.json) must bind exactly that episode, seed and fault, and the plan records it as expected_episode
    (the guarded backend requires it)."""
    reasons = []
    try:
        sv = specmod.validate(spec)
    except Exception as e:   # noqa: BLE001
        sv = ['spec validation raised %s' % e]
    if sv:
        reasons += ['spec: %s' % x for x in sv]
    env_sha = (environment or {}).get('content_sha256')
    if not env_sha or not common.verify_stamp(environment):
        reasons.append('the environment record is unstamped or its stamp is invalid')
    elif not sv and spec['environment'].get('environment_sha256') != env_sha:
        reasons.append('the signed spec binds another environment record')
    base = base_runner_config if isinstance(base_runner_config, dict) else None
    if base is None or not isinstance(base.get('thresholds'), dict):
        reasons.append('a base runner config with a thresholds block is required (its non-threshold keys are reused)')
    if reasons:
        return _refused(reasons)

    binding = guard_config.derive(release, policy, environment, policy_store, stage, namespace, spec['experiment_id'], step,
                                  base['thresholds'])
    if binding['verdict'] != 'VERIFIED':
        return _refused(['guard configuration binding %s: %s' % (binding['verdict'], '; '.join(binding['reasons']))],
                        binding=binding)
    cand = common.read_json(release['candidate_path'])
    g = cand['guard']
    if (g.get('pin_sha256'), g.get('guard_source')) != (release_proof.GUARD_V5_SHA256, release_proof.GUARD_PY):
        return _refused(['the release guard %s (%s) is not the shipped guard v5 %s (%s)' % (
            str(g.get('pin_sha256'))[:12], g.get('guard_source'), release_proof.GUARD_V5_SHA256[:12], release_proof.GUARD_PY)],
            binding=binding)
    exp_spec = experiment if isinstance(experiment, dict) else None
    if experiment is not None and exp_spec is None:
        return _refused(['experiment must be a dict'], binding=binding)
    if any(not (isinstance(p, str) and os.path.isabs(p)) for p in stop_paths):
        return _refused(['stop_paths must be absolute paths'], binding=binding)
    pins = {GUARD_REL: (tool_sources.get('guard'), g['pin_sha256'], PY_MODE),
            'tools/runner.py': (tool_sources.get('runner'), g.get('runner_pin_sha256'), PY_MODE)}
    for n in release_proof.V2_EXECUTABLES:
        pins['bin/' + n] = (os.path.join(release['bin_dir'], n), cand['binaries'][n]['sha256'], EXE_MODE)
    if guarded:
        pins['tools/startup_barrier.py'] = (tool_sources.get('barrier'), g.get('barrier_sha256'), PY_MODE)
    tool_rel, file_rel = {}, {}
    try:
        if exp_spec is not None:
            for name in exp_spec.get('tools') or []:
                t = (cand.get('tools') or {}).get(name)
                if not t or name in ('runner', 'guard'):
                    raise PrepRefused('experiment tool %r is not a release ToolPins tool (runner/guard are staged already)' % name)
                tool_rel[name] = 'tools/' + os.path.basename(t['source'])
                pins[tool_rel[name]] = (tool_sources.get(name), t['sha256'], PY_MODE)
            for name in sorted(exp_spec.get('files') or {}):
                if not FILE_NAME.match(name):
                    raise PrepRefused('experiment file name %r' % name)
                file_rel[name] = 'inputs/' + name
        interp = measure_interpreter()
        payload = {}
        for rel, (src, want, mode) in sorted(pins.items()):
            if not src or not want:
                raise PrepRefused('%s: no source or no trusted pin' % rel)
            data = _safe_read(src)
            if _sha(data) != want:
                raise PrepRefused('%s: source %s hashes %s, trusted pin %s' % (rel, src, _sha(data)[:12], want[:12]))
            payload[rel] = (data, mode, os.path.abspath(src))
        for name, rel in file_rel.items():
            data = _safe_read(exp_spec['files'][name])
            payload[rel] = (data, CFG_MODE, os.path.abspath(exp_spec['files'][name]))
        target = os.path.abspath(run_dir)
        parent = _no_symlink_path(os.path.dirname(target))
        if os.path.lexists(target):
            raise PrepRefused('run dir %s already exists (a run is prepared once)' % target)
    except PrepRefused as e:
        return _refused([str(e)], binding=binding)

    tmp = tempfile.mkdtemp(prefix='.launch-prep-', dir=parent)
    try:
        os.chmod(tmp, DIR_MODE)
        for d in ('bin', 'tools', 'config', 'state') + (('inputs',) if file_rel else ()):
            os.mkdir(os.path.join(tmp, d), DIR_MODE)
        for rel, (data, mode, _) in payload.items():
            _write_exact(os.path.join(tmp, rel), data, mode)
        fin = lambda rel: os.path.join(target, rel)   # noqa: E731 - final paths, valid after the rename
        rc = copy.deepcopy(base)
        rc['thresholds'] = dict(binding['thresholds'])
        rc.update(interval_s=binding['interval_s'], consecutive=binding['consecutive'], namespace=namespace, step=step,
                  guard=fin(GUARD_REL), state_dir=fin('state'))
        pre_pins = {fin(rel): _sha(data) for rel, (data, _, _) in sorted(payload.items())}
        pre_pins[interp['realpath']] = interp['sha256']   # the runner re-hashes the interpreter in its own preflight
        rc['preflight'] = dict(base.get('preflight') or {}, cluster_uid=(environment.get('cluster') or {}).get('uid'),
                               file_sha256=pre_pins)
        if exp_spec is not None:
            subst = {'interpreter': interp['realpath'], 'run': target, 'state': fin('state'), 'bin_dir': fin('bin')}
            subst.update({'tool:' + n: fin(r) for n, r in tool_rel.items()})
            subst.update({'file:' + n: fin(r) for n, r in file_rel.items()})
            subst.update({'bin:' + n: fin('bin/' + n) for n in release_proof.V2_EXECUTABLES})

            def render(v):
                if not isinstance(v, str):
                    raise PrepRefused('experiment argv/env values must be strings')
                out = TOKEN.sub(lambda m: subst[m.group(1)] if m.group(1) in subst else '\0', v)
                if '\0' in out or ANY_TOKEN.search(out):
                    raise PrepRefused('experiment argv/env %r names an unknown or unstaged token' % v)
                return out
            argv = [render(a) for a in exp_spec.get('argv') or []]
            staged_exec = set(subst.values()) - {target, fin('state'), fin('bin')}
            loose = [a for a in argv if os.path.isabs(a) and a not in staged_exec]
            if not argv or not os.path.isabs(argv[0]) or loose:
                raise PrepRefused('experiment argv must start with a staged executable and name only staged files: %s' % (loose or argv[:1]))
            if expected is not None:
                launch = None
                if 'LAUNCH.json' in file_rel:
                    try:
                        launch = json.loads(payload[file_rel['LAUNCH.json']][0])
                    except ValueError:
                        raise PrepRefused('the staged LAUNCH.json is not JSON')
                why = family_inputs.expected_binding_problems(expected, namespace, argv, launch)
                if why:
                    raise PrepRefused('expected episode binding: %s' % '; '.join(why))
            rc['experiment_argv'] = argv
            rc['experiment_env'] = dict(rc.get('experiment_env') or {}, **{k: render(v) for k, v in (exp_spec.get('env') or {}).items()})
        if expected is not None and exp_spec is None:
            raise PrepRefused('an expected episode binding needs an explicit experiment')
        original_argv = copy.deepcopy(rc.get('experiment_argv'))
        barrier = None
        if guarded:
            hb = rc.get('heartbeat_stale_s')
            if not isinstance(hb, (int, float)) or isinstance(hb, bool) or hb <= 0:
                raise PrepRefused('guarded launch needs the runner heartbeat_stale_s (> 0) to bound the barrier wait')
            if not (isinstance(original_argv, list) and original_argv and all(isinstance(a, str) for a in original_argv)
                    and os.path.isabs(original_argv[0])):
                raise PrepRefused('guarded launch needs an experiment_argv with an absolute executable path')
            bcfg = {'schema': 'odys.factory.v2.startup-barrier-config.v1', 'namespace': namespace, 'step': step,
                    'state_dir': fin('state'), 'runner_config_path': fin('config/RUNNER.json'),
                    'runner_path': fin('tools/runner.py'), 'runner_sha256': _sha(payload['tools/runner.py'][0]),
                    'guard_path': fin(GUARD_REL), 'guard_sha256': _sha(payload[GUARD_REL][0]),
                    'barrier_path': fin('tools/startup_barrier.py'), 'thresholds': dict(binding['thresholds']),
                    'interval_s': binding['interval_s'], 'consecutive': binding['consecutive'], 'heartbeat_stale_s': hb,
                    'timeout_s': min(hb, binding['thresholds']['startup_timeout_s']), 'stop_paths': [fin('STOP')] + list(stop_paths),
                    'experiment_argv': original_argv}
            bbytes = (json.dumps(bcfg, indent=1, sort_keys=True) + '\n').encode()
            _write_exact(os.path.join(tmp, 'config', 'BARRIER.json'), bbytes, CFG_MODE)
            rc['experiment_argv'] = [interp['realpath'], '-I', '-B', fin('tools/startup_barrier.py'), fin('config/BARRIER.json'), _sha(bbytes)]
            barrier = {'config': bcfg, 'config_sha256': _sha(bbytes), 'source_pin_sha256': g.get('barrier_sha256'),
                       'argv': rc['experiment_argv']}
        chk = guard_config.check_runner_config(rc, binding, payload[GUARD_REL][0])
        if chk['status'] != 'CONFIG_MATCHES_BINDING':
            raise PrepRefused('RUNNER.json does not match the binding: %s' % '; '.join(chk['problems']))
        rc_bytes = (json.dumps(rc, indent=1, sort_keys=True) + '\n').encode()
        _write_exact(os.path.join(tmp, 'config', 'RUNNER.json'), rc_bytes, CFG_MODE)
        staged = {}
        for rel, (data, mode, src) in sorted(payload.items()):
            back = _safe_read(os.path.join(tmp, rel))
            if _sha(back) != _sha(data):
                raise PrepRefused('%s: staged copy does not hash to its source' % rel)
            staged[rel] = {'sha256': _sha(data), 'mode': oct(mode), 'source': src}
        staged['config/RUNNER.json'] = {'sha256': _sha(rc_bytes), 'mode': oct(CFG_MODE), 'source': 'derived'}
        if barrier:
            staged['config/BARRIER.json'] = {'sha256': barrier['config_sha256'], 'mode': oct(CFG_MODE), 'source': 'derived'}
        exp = original_argv or []
        staged_paths = {fin(r) for r in staged}
        # the interpreter is accounted separately: HOST_MEASURED, re-measured at the boundary, pinned in the runner preflight
        unstaged = [a for a in exp if isinstance(a, str) and os.path.isabs(a) and a not in staged_paths and a != interp['realpath']]
        plan = {'schema': SCHEMA, 'status': 'PREPARED', 'execution_status': NOT_EXECUTION_VERIFIED, 'fault_permitted': False,
                'run_dir': target,
                'binding': {'spec_sha256': specmod.spec_sha256(spec), 'experiment_id': spec['experiment_id'],
                            'environment_sha256': env_sha, 'fingerprint': safety_policy.fingerprint(environment),
                            'namespace': namespace, 'step': step, 'stage': stage},
                'release': {'release_id': cand['release_id'], 'candidate_sha256': binding['release']['candidate_sha256'],
                            'revision': cand['source']['revision'], 'assurance': binding['release'].get('assurance')},
                'policy': dict(binding['policy']),
                'guard_config': {'binding_sha256': binding['content_sha256'], 'thresholds_sha256': binding['thresholds_sha256'],
                                 'template_conflicts': binding['template_conflicts']},
                'runner_config_sha256': _sha(rc_bytes),
                'staged': staged,
                'launch': {'interpreter': interp,
                           'runner_argv': [interp['realpath'], '-I', '-B', fin('tools/runner.py'), fin('config/RUNNER.json'), _sha(rc_bytes)],
                           'guard_argv_by_runner': [interp['realpath'], '-I', fin(GUARD_REL), fin('config/RUNNER.json')],
                           'experiment_argv': exp, 'experiment_argv_unstaged': unstaged},
                'experiment': {'tools': {n: {'path': fin(r), 'sha256': staged[r]['sha256']} for n, r in tool_rel.items()},
                               'files': {n: {'path': fin(r), 'sha256': staged[r]['sha256']} for n, r in file_rel.items()},
                               'explicit': exp_spec is not None},
                'stop_paths': [fin('STOP')] + list(stop_paths),
                'expected_episode': copy.deepcopy(expected),
                'runner_monitor': {'heartbeat_stale_s': rc.get('heartbeat_stale_s'),
                                   'note': 'runner-only key bounding the monitor-loss window; no policy limit exists for it'},
                'guard_first': ({'status': 'NOT_IMPLEMENTED', 'finding': GUARD_FIRST_FINDING} if not barrier else
                                {'status': 'BARRIER_PREPARED', 'live_verified': False,
                                 'original_experiment_argv': original_argv, 'barrier_argv': barrier['argv'],
                                 'barrier_source_pin_sha256': barrier['source_pin_sha256'],
                                 'barrier_config_sha256': barrier['config_sha256'], 'timeout_s': barrier['config']['timeout_s'],
                                 'heartbeat_stale_s': barrier['config']['heartbeat_stale_s'],
                                 'stop_paths': barrier['config']['stop_paths'], 'readiness_requirements': list(BARRIER_REQUIREMENTS),
                                 'expected_guard': {'path': barrier['config']['guard_path'], 'sha256': barrier['config']['guard_sha256']},
                                 'expected_runner': {'path': barrier['config']['runner_path'], 'sha256': barrier['config']['runner_sha256']}}),
                'limits': ['PREPARED is not execution: nothing here started or observed a process',
                           'same-UID actors can replace or chmod staged files after preparation; verify_staged() is a check, '
                           'not an exec binding (P3C2)',
                           'the Python interpreter is HOST_MEASURED (re-measured at the boundary), not release-attested']}
        plan = common.stamp(plan)
        _write_exact(os.path.join(tmp, 'PLAN.json'), (json.dumps(plan, indent=1, sort_keys=True) + '\n').encode(), CFG_MODE)
        for d in ('bin', 'tools', 'config') + (('inputs',) if file_rel else ()):
            os.chmod(os.path.join(tmp, d), RO_DIR_MODE)
        os.rename(tmp, target)
        return plan
    except BaseException as e:   # noqa: BLE001 - nothing half-staged is left behind
        _rmtree(tmp)
        if isinstance(e, PrepRefused):
            return _refused([str(e)], binding=binding)
        raise


def _rmtree(path):
    for d, dirs, files in os.walk(path):
        os.chmod(d, 0o700)
    shutil.rmtree(path, ignore_errors=True)


def _refused(reasons, binding=None):
    return {'schema': SCHEMA, 'status': 'REFUSED', 'reasons': reasons, 'execution_status': NOT_EXECUTION_VERIFIED,
            'fault_permitted': False, 'guard_config_verdict': (binding or {}).get('verdict')}


def verify_staged(plan):
    """Re-hash every staged file against the plan (a check, not an exec binding). Returns problems."""
    why = []
    if not isinstance(plan, dict) or plan.get('schema') != SCHEMA or not common.verify_stamp(plan) or plan.get('status') != 'PREPARED':
        return ['not a stamped PREPARED launch plan']
    for rel, s in sorted(plan['staged'].items()):
        p = os.path.join(plan['run_dir'], rel)
        try:
            b = _safe_read(p)
        except PrepRefused as e:
            why.append(str(e))
            continue
        if _sha(b) != s['sha256']:
            why.append('%s hashes %s, staged %s' % (rel, _sha(b)[:12], s['sha256'][:12]))
        if oct(stat.S_IMODE(os.lstat(p).st_mode)) != s['mode']:
            why.append('%s mode %s, staged %s' % (rel, oct(stat.S_IMODE(os.lstat(p).st_mode)), s['mode']))
    return why


def fault_permitted(plan, guard_ready=None):
    """Whether fault injection may proceed. In P3C1 the answer is always no; the reasons say why."""
    why = []
    if not isinstance(plan, dict) or plan.get('status') != 'PREPARED' or not common.verify_stamp(plan):
        why.append('no stamped PREPARED launch plan')
    else:
        why += verify_staged(plan)
    if guard_ready is None:
        why.append('no guard-ready evidence: a planned guard process is not an active guard')
    if isinstance(plan, dict) and (plan.get('guard_first') or {}).get('status') == 'BARRIER_PREPARED':
        why.append('fault injection refused: the guard-first barrier is prepared offline only; no trusted executor path has '
                   'run it and observed guard readiness (P3C3)')
    else:
        why.append('fault injection refused: no verified guard-first barrier exists in the runner (P3C2): '
                   + GUARD_FIRST_FINDING[:120] + '...')
    return {'permitted': False, 'reasons': why, 'execution_status': NOT_EXECUTION_VERIFIED}


BOUNDARY_SCHEMA = common.schema('boundary-verification')


def verify_boundary(plan_path, release, policy, environment, policy_store, stop_paths=()):
    """Execution-boundary verification of a PREPARED guarded plan (odys.factory.v2.boundary-verification.v1), re-derived
    from the trusted verifiers at call time rather than from anything the plan claims. VERIFIED requires all of:
    - the plan: stamped, PREPARED, guarded (BARRIER_PREPARED), with an explicit experiment and no unstaged argv;
    - every staged file still hashes to the plan (verify_staged);
    - the release artifact verifies again (separate human GO plus installed digests) and is the plan's candidate;
    - guard_config.derive() again yields VERIFIED, i.e. the policy is still ADOPTED for this environment, with the same
      thresholds; the staged RUNNER.json still matches that binding and the staged guard bytes;
    - the environment record is the one the plan is bound to;
    - the interpreter still measures as the plan recorded;
    - no STOP latch exists (the plan's and the caller's).
    It does not observe a running guard; the startup barrier does that at run time (BARRIER-EVIDENCE.jsonl)."""
    checks = []

    def add(cid, ok, detail):
        checks.append({'id': cid, 'status': 'VERIFIED' if ok else 'FAILED', 'detail': detail})

    try:
        raw = _safe_read(plan_path)
        plan = json.loads(raw)
    except (PrepRefused, ValueError) as e:
        return {'schema': BOUNDARY_SCHEMA, 'verdict': 'NOT_VERIFIED', 'checks': [{'id': 'plan', 'status': 'NOT_VERIFIED',
                                                                                 'detail': 'plan unreadable: %s' % e}],
                'plan_sha256': None}
    ok_plan = (isinstance(plan, dict) and plan.get('schema') == SCHEMA and common.verify_stamp(plan) and plan.get('status') == 'PREPARED'
               and plan.get('run_dir') == os.path.dirname(os.path.abspath(plan_path)))
    add('plan', ok_plan, 'stamped PREPARED plan in its own run dir' if ok_plan else 'not a stamped PREPARED plan in its run dir')
    if not ok_plan:
        return {'schema': BOUNDARY_SCHEMA, 'verdict': 'FAILED', 'checks': checks, 'plan_sha256': _sha(raw)}
    guarded = (plan.get('guard_first') or {}).get('status') == 'BARRIER_PREPARED'
    explicit = (plan.get('experiment') or {}).get('explicit') is True and not plan['launch'].get('experiment_argv_unstaged')
    add('guarded_explicit', guarded and explicit, 'guard-first barrier and explicit staged experiment' if guarded and explicit
        else 'refused: only a guarded plan with an explicit, fully staged experiment may run (no unguarded fallback)')
    vs = verify_staged(plan)
    add('staged', not vs, '; '.join(vs) or 'every staged file hashes to the plan')
    try:
        rv = release_proof.verify(release.get('candidate_path'), release.get('approved_root'), release.get('approval_rel'),
                                  release.get('bin_dir'), environment=environment,
                                  assurance=release.get('assurance', release_proof.ASSURANCE_INDEPENDENT))
    except Exception as e:   # noqa: BLE001
        rv = {'verdict': 'FAILED', 'candidate_sha256': None, 'checks': [{'id': 'release', 'status': 'FAILED', 'detail': str(e)}]}
    add('release', rv['verdict'] == 'VERIFIED' and rv.get('candidate_sha256') == plan['release']['candidate_sha256'],
        'release artifact %s, candidate %s (plan %s)' % (rv['verdict'], str(rv.get('candidate_sha256'))[:12],
                                                         plan['release']['candidate_sha256'][:12]))
    # the boundary requires the same assurance profile the plan was prepared under (a plan without one is INDEPENDENT_REBUILD)
    want = ((plan['release'].get('assurance') or {}).get('required')) or release_proof.ASSURANCE_INDEPENDENT
    got = release.get('assurance', release_proof.ASSURANCE_INDEPENDENT)
    add('release_assurance', want == got and ((rv.get('assurance') or {}).get('achieved') is not None),
        'release assurance %s (plan %s, achieved %s)' % (got, want, (rv.get('assurance') or {}).get('achieved')))
    b = plan['binding']
    add('environment', (environment or {}).get('content_sha256') == b['environment_sha256'] and common.verify_stamp(environment or {}),
        'environment record %s (plan %s)' % (str((environment or {}).get('content_sha256'))[:12], b['environment_sha256'][:12]))
    try:
        rc = json.loads(_safe_read(os.path.join(plan['run_dir'], 'config', 'RUNNER.json')))
        gbytes = _safe_read(os.path.join(plan['run_dir'], GUARD_REL))
        binding = guard_config.derive(release, policy, environment, policy_store, b['stage'], b['namespace'], b['experiment_id'],
                                      b['step'], rc.get('thresholds'))
        chk = guard_config.check_runner_config(rc, binding, gbytes)
        ok = (binding['verdict'] == 'VERIFIED' and binding['thresholds_sha256'] == plan['guard_config']['thresholds_sha256']
              and binding['policy']['policy_sha256'] == plan['policy']['policy_sha256'] and chk['status'] == 'CONFIG_MATCHES_BINDING')
        detail = 'guard config re-derived %s, thresholds %s, RUNNER.json %s%s' % (
            binding['verdict'], 'same' if binding.get('thresholds_sha256') == plan['guard_config']['thresholds_sha256'] else 'DIFFERENT',
            chk['status'], ('; ' + '; '.join(binding['reasons'] + chk['problems'])) if not ok else '')
    except (PrepRefused, ValueError, KeyError, TypeError) as e:
        ok, detail = False, 'guard config could not be re-derived: %s' % e
    add('guard_config_and_policy', ok, detail)
    try:
        now = measure_interpreter()
        want = plan['launch']['interpreter']
        add('interpreter', (now['realpath'], now['sha256']) == (want.get('realpath'), want.get('sha256')),
            'interpreter %s %s (plan %s)' % (now['realpath'], now['sha256'][:12], str(want.get('sha256'))[:12]))
    except PrepRefused as e:
        add('interpreter', False, str(e))
    try:   # the guard and the startup barrier read /proc: they only run on Linux, on the release architecture
        import platform
        cand = common.read_json(release.get('candidate_path'))
        tc = cand.get('toolchain') or {}
        host = release_proof.host_goarch()
        bad = []
        if platform.system() != 'Linux' or not os.path.isfile('/proc/self/stat'):
            bad.append('host is %s without Linux /proc: run the Factory inside a Linux host or VM' % platform.system())
        if tc.get('goos') != 'linux' or tc.get('goarch') != host:
            bad.append('release is %s/%s, host is linux/%s' % (tc.get('goos'), tc.get('goarch'), host))
        for n in release_proof.V2_EXECUTABLES:
            arch, w = release_proof.elf_goarch(_safe_read(os.path.join(plan['run_dir'], 'bin', n))[:64])
            if w or arch != host:
                bad.append('bin/%s: %s' % (n, w or 'ELF %s, host %s' % (arch, host)))
        add('platform', not bad, '; '.join(bad) or 'Linux /proc, release and staged ELF executables are %s' % host)
    except (PrepRefused, OSError, ValueError, TypeError) as e:
        add('platform', False, 'platform could not be verified: %s' % e)
    latches = list(plan.get('stop_paths') or []) + list(stop_paths)
    present = [p for p in latches if os.path.lexists(p)]
    add('stop', not present, 'STOP present: %s' % present if present else 'no STOP latch among %d' % len(latches))
    st = {c['status'] for c in checks}
    return {'schema': BOUNDARY_SCHEMA, 'verdict': 'VERIFIED' if st == {'VERIFIED'} else 'FAILED', 'checks': checks,
            'plan_sha256': _sha(raw), 'spec_sha256': b['spec_sha256'], 'run_dir': plan['run_dir'],
            'execution_status': NOT_EXECUTION_VERIFIED}
