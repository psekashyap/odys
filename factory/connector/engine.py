"""Connector decision engine: brain-request.v1 -> brain-response.v1 under the one remediation policy (policy.py).

Pipeline (each step journaled in the hash-chained append-only AUDIT.jsonl):
  validate (schema + authenticated principal) -> dedupe (idempotency_key -> the same stored response; a reused key with other
  bytes or a reused decision_id is REJECTED) -> TTL (issued_at + ttl_s; EXPIRED, re-checked right before execution) -> mode
  -> assessment under the policy -> executor -> outcome measurement hook -> response.
Mode: the policy's one switch (auto | observe, ODYS_REMEDIATION_MODE overrides), read on EVERY request: auto = AUTO_RECOVER,
observe = OBSERVE; an unreadable or invalid policy = OBSERVE. effective = min(policy mode, requested): a request can only lower it.
  OBSERVE      record only; never assessed for execution, never executed.
  SHADOW       full assessment; would_execute recorded; never executed (replayed and synthetic decisions).
  AUTO_RECOVER executed only when every check passes, the executor is bound to its pinned runtime inputs and the request came
               through governance (governed=True: governance owns the token buckets, cooldowns, dedup and blast-radius window).
Assessment (one path; every failed check is listed):
  POLICY_VALID, ACTION_ALLOWED (the policy names the action), TTL_WITHIN_POLICY (ttl_s <= the action's ttl_s),
  EFFECT_OBSERVED first for every cluster action (effect_observed_at at least min_effect_observed_s ago and not after the
  request was issued; ported from remediation.Controller.Decide: nothing else is weighed until the effect is observed),
  WORLD_NAMESPACE (arena-*), EPISODE_NAMESPACE (the namespace is arena-<episode>, correlation.experiment_id),
  NAMESPACE_OWNED (exists, not deleting, both ownership labels; read live),
  ONE_ACTION_PER_EPISODE (global.max_actions_per_episode executed actions per episode; ported MaxHandoffActions),
  writer-lock and in-episode-controller conflicts (the Factory WRITER.lock passes held only by the request's own episode
  run, Conflicts.own_episode_holder), TARGET_STATE_READ, PARAMS_WITHIN_POLICY (scale bounds, load-shed level),
  BLAST_RADIUS (pods affected <= the action's blast_radius.max_pods), NO_ROLLOUT_IN_PROGRESS, CAPACITY_HEADROOM (scale up),
  APPROVAL (a HIGH action: an unexpired, unused approval of its decision hash, approvals.py).
Status: REJECTED = malformed or outside the policy; BLOCKED = allowed in principle but a safety precondition fails now; EXPIRED;
ACCEPTED = recorded/assessed or executed with measurement pending; COMPLETED = executed and outcome final. An execution is never
retried: an EXECUTION_STARTED without EXECUTION found at start-up becomes EXECUTION_INDETERMINATE.
Before every cluster action the executor re-reads namespace ownership and writes the durable pre-intervention record
(executor.InterventionAudit); the config bytes, the policy mode, the STOP latch of the factory_store, the one-action cap, the
TTL and, for a HIGH action, its approval (unexpired, unused, the very record assessed) are checked again right before it.
"""
import contextlib
import fcntl
import hashlib
import json
import os
import stat
import threading
import time

from .. import common, store as store_mod
from ..smoke.f06_smoke import V1_LOCK, V2_LOCK, V2_ROOT, proc_locks_holders
from . import approvals as appr, executor as ex, policy as pol, schemas, trust

CONFIG_SCHEMA = common.schema('connector-config')
GENESIS = '0' * 64
MAX_CONFIG = 1 << 20
SHA_RE = appr.HASH_RE
WORLD_SCHEMA = 'odys.remediation-world.v1'
CAPACITY_MARGIN, ENVIRONMENT_MAX_AGE_S = 0.2, 900  # scale-up headroom: 20 % margin over a discovered environment <= 15 min old


PENDING_CODES = ('EXECUTED', 'MEASUREMENT_FAILED', 'MEASUREMENT_REFUSED', 'RESPONSE_RECOVERED')  # superseded by the outcome


def now():
    """The connector's clock (wall clock): the one time source of a live submission (request TTL, evidence freshness, the final
    pre-execution boundary). Governance never reads a clock of its own; its live entry point injects this one."""
    return time.time()


class EngineRefused(RuntimeError):
    pass


class AuditLog:
    """Append-only JSONL; each entry carries seq, prev and its own sha256 over the canonical entry."""

    def __init__(self, path):
        self.path, self.entries = path, []
        if os.path.exists(path):
            v = verify_audit(path)
            if not v['ok']:
                raise EngineRefused('audit log does not verify: %s' % v['errors'][:3])
            with open(path) as f:
                self.entries = [json.loads(x) for x in f]

    @property
    def head(self):
        return self.entries[-1]['sha256'] if self.entries else GENESIS

    def append(self, kind, ts, **data):
        e = dict(data, seq=len(self.entries) + 1, at=schemas.iso(ts), ts=ts, kind=kind, prev=self.head)
        e['sha256'] = common.sha256_obj(e)
        fd = os.open(self.path, os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        try:
            os.write(fd, (json.dumps(e, sort_keys=True) + '\n').encode())
            os.fsync(fd)
        finally:
            os.close(fd)
        self.entries.append(e)
        return {'seq': e['seq'], 'sha256': e['sha256']}


def verify_audit(path):
    prev, errs, n = GENESIS, [], 0
    with open(path) as f:
        for n, line in enumerate(f, 1):
            try:
                e = json.loads(line)
            except ValueError:
                errs.append('line %d: not JSON' % n)
                continue
            if e.get('prev') != prev:
                errs.append('line %d: prev mismatch' % n)
            if e.get('seq') != n:
                errs.append('line %d: seq gap' % n)
            if common.sha256_obj({k: v for k, v in e.items() if k != 'sha256'}) != e.get('sha256'):
                errs.append('line %d: hash mismatch' % n)
            prev = e.get('sha256')
    return {'ok': not errs, 'errors': errs, 'entries': n, 'head': prev}


def load_config(path):
    """(config, problems). Only a 0600/0400 regular file of this user counts (it pins the executor's runtime inputs)."""
    cfg, p, _ = load_config_bound(path)
    return cfg, p


CONFIG_PATHS = ('factory_store', 'environment_path', 'policy_path', 'worlds_dir', 'intervention_audit_dir')


def load_config_bound(path):
    """(config, problems, sha256 of the exact bytes parsed). The bytes are read once from the descriptor that was checked
    (O_NOFOLLOW, same inode as the lstat), so the identity names exactly the configuration the caller then consumes."""
    try:
        st = os.lstat(path)
    except OSError:
        return None, ['CONFIG_MISSING'], None
    if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o077 or st.st_uid != os.getuid():
        return None, ['CONFIG_NOT_OWNED_0600'], None
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        try:
            fs = os.fstat(fd)
            if (fs.st_dev, fs.st_ino) != (st.st_dev, st.st_ino) or not stat.S_ISREG(fs.st_mode) or fs.st_mode & 0o077 \
                    or fs.st_uid != os.getuid():
                return None, ['CONFIG_NOT_OWNED_0600'], None
            raw = os.read(fd, MAX_CONFIG + 1)
        finally:
            os.close(fd)
        if len(raw) > MAX_CONFIG:
            return None, ['CONFIG_UNREADABLE'], None
        sha = hashlib.sha256(raw).hexdigest()
        cfg = json.loads(raw.decode('utf-8'))
    except (OSError, ValueError):
        return None, ['CONFIG_UNREADABLE'], None
    p = []
    if not isinstance(cfg, dict) or cfg.get('schema') != CONFIG_SCHEMA:
        return None, ['CONFIG_SCHEMA'], sha
    if 'mode' in cfg:
        p.append('CONFIG_MODE_MOVED_TO_POLICY')  # one mode switch: the remediation policy
    if 'approvals_dir' in cfg:
        p.append('CONFIG_APPROVALS_DIR_IS_THE_ONE_ROOT')  # one approvals root: approvals.default_root (ODYS_APPROVALS_DIR)
    if not isinstance(cfg.get('executor'), dict):
        p.append('CONFIG_EXECUTOR')
    if not schemas.REF_ID_RE.fullmatch(str(cfg.get('principal'))):
        p.append('CONFIG_PRINCIPAL')
    for k in CONFIG_PATHS:
        if k in cfg and not (isinstance(cfg[k], str) and os.path.isabs(cfg[k])):
            p.append('CONFIG_%s' % k.upper())
    return (None if p else cfg), p, sha


def is_default_executor(factory):
    """Whether `factory` is the Engine's own production executor (None selects executor_from_config): the real kubectl."""
    return factory is None or factory is executor_from_config


EXECUTOR_PINS = ('kubectl', 'kubectl_sha256', 'kubeconfig', 'kubeconfig_sha256', 'context')


def executor_binding_problems(exe):
    """Why the executor block does not bind the runtime inputs: an absolute kubectl and kubeconfig, each pinned by the sha256 of
    its bytes, an explicit context, and a kubeconfig that is the executor's own bounded service-account identity (no client
    certificate: executor.kubeconfig_identity_problems; its expiry is checked where it runs). [] when bound."""
    exe = exe if isinstance(exe, dict) else {}
    p = ['executor.%s' % k for k in ('kubectl', 'kubeconfig') if not (isinstance(exe.get(k), str) and os.path.isabs(exe[k]))]
    p += ['executor.%s' % k for k in ('kubectl_sha256', 'kubeconfig_sha256') if not SHA_RE.fullmatch(str(exe.get(k)))]
    if 'executor.kubeconfig' not in p:
        try:
            fd = os.open(exe['kubeconfig'], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            with os.fdopen(fd, 'rb') as f:
                raw = f.read(ex.KUBECONFIG_MAX_BYTES + 1) if stat.S_ISREG(os.fstat(fd).st_mode) else None
            refs = ['<not a regular file: unverifiable>'] if raw is None else ex.kubeconfig_external_refs(raw)
            who = [] if raw is None or refs else ex.kubeconfig_identity_problems(raw)
        except OSError:
            refs, who = [], []  # an unreadable kubeconfig is refused where its pinned bytes are read (executor.read_pinned)
        if refs:
            p.append('executor.kubeconfig references external credential material (%s)' % ', '.join(refs))
        if who:
            p.append('executor.kubeconfig is not the executor\'s own bounded identity (%s)' % '; '.join(who))
    return p + ([] if isinstance(exe.get('context'), str) and exe['context'] else ['executor.context'])


def executor_from_config(cfg, escalation_dir):
    exe = cfg['executor']
    if exe.get('kind') != 'kubectl':
        raise EngineRefused('executor.kind must be kubectl')
    p = executor_binding_problems(exe)
    if p:
        raise EngineRefused('the executor is not bound to pinned runtime inputs (%s)' % ', '.join(p))
    return ex.KubectlRemediationExecutor(escalation_dir, exe['context'], kubectl=exe['kubectl'], kubeconfig=exe['kubeconfig'],
                                         kubectl_sha256=exe['kubectl_sha256'], kubeconfig_sha256=exe['kubeconfig_sha256'])


WORLD_POSTGRES = 'postgres'   # the generic dependency name of the world's one PostgreSQL (_assess_postgres)


def world_binding(worlds_dir, namespace):
    """The world record written when the world's RBAC was generated (local_env.world_rbac): {namespace, postgres: {dependency,
    pod, container, user, database}}. None when absent or unreadable."""
    if not worlds_dir or not pol.WORLD_NS_RE.fullmatch(str(namespace)):
        return None
    try:
        rec = trust.read_json(os.path.join(worlds_dir, '%s.json' % namespace), trust.MAX_SMALL, 'world record', owner=False)
    except trust.Untrusted:
        return None
    return rec if isinstance(rec, dict) and rec.get('schema') == WORLD_SCHEMA and rec.get('namespace') == namespace else None


# The guarded Factory backend's record of who holds <store>/WRITER.lock (arena_episode.GuardedArenaBackend writes it right
# after it takes the lock and removes it at release; the same names there). INTERFACES §3: the one scoped exception below.
WRITER_HOLDER = 'WRITER-HOLDER.json'
WRITER_HOLDER_SCHEMA = 'odys.factory.writer-holder.v1'


def pid_alive(pid):
    """Whether a process with this pid exists (signal 0; a process of another user exists too)."""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


class Conflicts:
    """Single-writer and controller-conflict probes (read-only: /proc/locks and the V2 store's public files)."""

    def __init__(self, v1_lock=V1_LOCK, v2_lock=V2_LOCK, v2_store=V2_ROOT, lock_holders=proc_locks_holders, pid_alive=pid_alive):
        self.v1_lock, self.v2_lock, self.v2_store, self.lock_holders = v1_lock, v2_lock, v2_store, lock_holders
        self.pid_alive = pid_alive

    def running_inepisode_remediation(self):
        d = os.path.join(self.v2_store, 'experiments')
        out = []
        for n in sorted(os.listdir(d))[:10000] if os.path.isdir(d) else []:
            try:  # bounded, non-blocking, regular files only (a FIFO never hangs the engine)
                pub = trust.read_json(os.path.join(d, n, 'PUBLIC.json'), trust.MAX_SMALL, 'PUBLIC.json', owner=False)
            except trust.Untrusted:
                continue
            if isinstance(pub, dict) and pub.get('lifecycle_state') == 'RUNNING' and pub.get('factory_auto_remediation') is True:
                out.append(n)
        return out

    def own_episode_holder(self, factory_store, held, request):
        """The writer holder record when the Factory WRITER.lock is held by the guarded run of THIS request's own episode
        (INTERFACES §3), else None: the /proc/locks holders are exactly {holder.pid}, that pid is alive, holder.namespace is
        the request's target namespace and holder.episode_id (lower case) is its correlation.experiment_id. The record must be
        a trusted file (regular, bounded, owned by this uid, not group- or world-writable)."""
        if not isinstance(request, dict) or not held:
            return None
        path = os.path.join(os.path.dirname(store_mod.paths(factory_store)['writer_lock']), WRITER_HOLDER)
        try:
            h = trust.read_json(path, trust.MAX_SMALL, 'writer holder')
        except trust.Untrusted:
            return None
        if not isinstance(h, dict) or h.get('schema') != WRITER_HOLDER_SCHEMA:
            return None
        pid, ep, ns = h.get('pid'), h.get('episode_id'), h.get('namespace')
        if not (isinstance(pid, int) and not isinstance(pid, bool) and pid > 0 and isinstance(ep, str) and ep
                and isinstance(ns, str) and ns):
            return None
        target, corr = request.get('target') or {}, request.get('correlation') or {}
        if set(held) != {pid} or ns != target.get('namespace') or ep.lower() != corr.get('experiment_id') \
                or not self.pid_alive(pid):
            return None
        return h

    def checks(self, factory_store=None, request=None):
        """factory_store: the store (store.py) whose WRITER.lock the guarded Factory backend holds while it changes a world (fault
        injection, cleanup). Without it the Factory writer cannot be checked, so the check fails closed. request: the request
        being assessed; a held lock passes only when it is held by that request's own episode run (own_episode_holder,
        INTERFACES §3), never without a request."""
        c = []
        for name, path in (('V1_WRITER_LOCK_FREE', self.v1_lock), ('V2_EXPERIMENT_WRITER_LOCK_FREE', self.v2_lock)):
            held = self.lock_holders(path)
            c.append((name, not held, 'held by %d process(es)' % len(held) if held else 'free'))
        if not factory_store:
            c.append(('FACTORY_WRITER_LOCK_FREE', False, 'no factory_store configured: the Factory writer lock cannot be checked'))
        else:
            held = self.lock_holders(store_mod.paths(factory_store)['writer_lock'])
            own = self.own_episode_holder(factory_store, held, request)
            if own:
                c.append(('FACTORY_WRITER_LOCK_FREE', True, "held by this episode's own run (pid %d, %s)" % (own['pid'], own['episode_id'])))
            else:
                c.append(('FACTORY_WRITER_LOCK_FREE', not held, 'held by %d process(es)' % len(held) if held else 'free'))
        live = self.running_inepisode_remediation()
        c.append(('NO_INEPISODE_FACTORY_REMEDIATION', not live,
                  'FACTORY_AUTO_REMEDIATION=true experiment(s) running: %s' % live[:5] if live else 'none'))
        return [{'check': n, 'ok': bool(ok), 'class': 'BLOCK', 'detail': d} for n, ok, d in c]


class Engine:
    def __init__(self, state_dir, config_path, cluster=None, executor_factory=None, measure=None, conflicts=None, clock=time.time,
                 config_sha256=None, governed=False, env=None):
        if config_sha256 is not None and not SHA_RE.fullmatch(str(config_sha256)):
            raise EngineRefused('config_sha256 must be a sha256')
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        self.state_dir, self.config_path, self.clock, self.env = state_dir, config_path, clock, env
        self.config_sha256 = config_sha256  # the identity of the config bytes governance bound the submission to
        self.governed = governed            # True only for governance's submission (it owns the rate limits)
        self._lockf = open(os.path.join(state_dir, 'ENGINE.lock'), 'a')
        try:
            fcntl.flock(self._lockf, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            self._lockf.close()
            raise EngineRefused('another connector engine holds %s/ENGINE.lock' % state_dir)
        self.cluster, self.measure, self.conflicts = cluster, measure, conflicts or Conflicts()
        self.executor_factory = executor_factory or executor_from_config
        self.escalation_dir = os.path.join(state_dir, 'escalations')
        try:
            self.audit = AuditLog(os.path.join(state_dir, 'AUDIT.jsonl'))
        except EngineRefused:
            self._lockf.close()
            raise
        self._mu = threading.Lock()
        self._poisoned = None  # why this engine accepts nothing more (an unanswered execution it could not journal)
        self.by_key, self.by_decision = {}, {}
        for e in self.audit.entries:
            if e['kind'] == 'RESPONSE' and e['indexed']:
                self._index(dict(e['response'], audit=dict(e['response']['audit'] or {}, response={'seq': e['seq'], 'sha256': e['sha256']})))
        self._recover_unanswered(0, 'engine restarted during execution; not retried',
                                 'engine restarted after execution, before its response; receipt recovered, not retried')

    def close(self):
        self._lockf.close()

    def _recover_unanswered(self, since, why_started, why_executed):
        """Never retry (every caller): each EXECUTION_STARTED journaled from audit entry `since` on whose decision has no indexed
        response gets one now. A journaled EXECUTION keeps its receipt (an ok execution stays PENDING_MEASUREMENT, so
        record_outcome can still finalize it); without one the outcome is EXECUTION_INDETERMINATE."""
        ref = lambda e: {'seq': e['seq'], 'sha256': e['sha256']}  # noqa: E731
        started, executed, scheduled = {}, {}, set()
        for e in self.audit.entries[since:]:
            if e['kind'] == 'EXECUTION_STARTED':
                started.setdefault(e['decision_id'], e)
            elif e['kind'] == 'EXECUTION':
                executed[e['decision_id']] = e
            elif e['kind'] == 'CLEANUP_SCHEDULED':
                scheduled.add(e['decision_id'])
        for did, st in started.items():
            if did in self.by_decision:
                continue
            req, xe = self._request(did), executed.get(did)
            audit = {'execution_started': ref(st)}
            if st.get('revert') and did not in scheduled and (xe is None or xe['record'].get('ok')):
                self._schedule_restoration(did, st)  # the action may have happened: its journaled restoration stays due
            if xe is None:
                self._respond(schemas.response(req, 'COMPLETED', [{'code': 'EXECUTION_INDETERMINATE', 'detail': why_started}],
                                               final_outcome='EXECUTION_INDETERMINATE', audit=audit), self.clock())
                continue
            xr, audit['execution'] = xe['record'], ref(xe)
            if xr.get('ok'):
                status, out, tail = 'ACCEPTED', 'PENDING_MEASUREMENT', ('EXECUTED', 'recovery measurement pending')
            else:
                status, out = 'COMPLETED', 'EXECUTION_TIMEOUT' if xr.get('timed_out') else 'EXECUTION_FAILED'
                tail = ('EXECUTION_FAILED', 'timeout' if xr.get('timed_out') else 'rc %s' % xr.get('rc'))
            self._respond(schemas.response(req, status, [{'code': 'RESPONSE_RECOVERED', 'detail': why_executed},
                                                         {'code': tail[0], 'detail': tail[1]}],
                                           final_outcome=out, execution_record=dict(xr, audit=audit['execution']), audit=audit),
                          self.clock())

    def _config(self):
        """(config, problems, sha256) of the config as read now; bytes that are not the identity governance bound
        (config_sha256) do not bind, exactly like an invalid config."""
        cfg, p, sha = load_config_bound(self.config_path)
        if cfg is not None and self.config_sha256 is not None and sha != self.config_sha256:
            return None, p + ['CONFIG_IDENTITY_MISMATCH'], sha
        return cfg, p, sha

    def policy(self, cfg=None):
        """(policy document or None, problems)."""
        if cfg is None:
            cfg, _, _ = self._config()
        try:
            return pol.load((cfg or {}).get('policy_path'), self.env), []
        except pol.PolicyRefused as e:
            return None, [str(e)]

    def _policy_mode(self, doc):
        """The engine mode of the policy's switch (OBSERVE when the policy or its override is unusable)."""
        if doc is None:
            return 'OBSERVE'
        try:
            return pol.ENGINE_MODE[pol.mode(doc, self.env)]
        except pol.PolicyRefused:
            return 'OBSERVE'

    def approvals(self):
        """The one approvals root (approvals.default_root of this Engine's env: ODYS_APPROVALS_DIR, else
        <local home>/connector/approvals), the same governance, pending/approve/deny and the brain server use."""
        return appr.Approvals(appr.default_root(self.env))

    # ---------------------------------------------------------------- state
    def _index(self, r):
        self.by_key[r['idempotency_key']] = r['decision_id']
        self.by_decision[r['decision_id']] = r

    def _request(self, did):
        return next(e['request'] for e in self.audit.entries if e['kind'] == 'REQUEST' and e.get('decision_id') == did and e['valid'])

    def _respond(self, r, ts, index=True):
        ref = self.audit.append('RESPONSE', ts, decision_id=r.get('decision_id'), response=r, indexed=index)
        r = dict(r, audit=dict(r.get('audit') or {}, response=ref))
        if index:
            self._index(r)
        return r

    def mode(self):
        cfg, p, _ = self._config()
        doc, pp = self.policy(cfg)
        configured = self._policy_mode(doc)
        return {'configured': configured, 'default': 'OBSERVE', 'policy_valid': doc is not None, 'policy_problems': pp,
                'config_valid': cfg is not None, 'config_problems': p,
                'executor_bound': bool(cfg and not executor_binding_problems(cfg.get('executor'))),
                'audit': {'entries': len(self.audit.entries), 'head': self.audit.head}}

    def policy_summary(self):
        doc, p = self.policy()
        return pol.summary(doc) if doc else {'valid': False, 'problems': len(p)}

    def get(self, decision_id):
        return self.by_decision.get(decision_id)

    def _executions(self):
        return [e for e in self.audit.entries if e['kind'] == 'EXECUTION_STARTED']

    def _episode_actions(self, episode):
        return [e for e in self._executions() if e.get('episode') == episode and e.get('action') != 'escalate']

    # ---------------------------------------------------------------- pipeline
    def _schedule_restoration(self, did, st):
        return self.audit.append('CLEANUP_SCHEDULED', self.clock(), decision_id=did, op=st['revert'], due_ts=st['due_ts'],
                                 target=st.get('target'))

    def handle(self, req, principal):
        with self._mu:
            if self._poisoned:
                raise EngineRefused('the audit log could not answer a started execution (%s); this engine accepts nothing '
                                    'more: a restart recovers from the audit on disk' % self._poisoned)
            n = len(self.audit.entries)
            try:
                return self._handle(req, principal)
            except BaseException as x:  # whatever failed after an action began, that decision is answered and never retried
                try:
                    self._recover_unanswered(n, 'execution failed in process before its receipt; not retried',
                                             'failed after execution, before its response; receipt recovered, not retried')
                except BaseException as y:  # noqa: BLE001 - the answer is not journaled: refuse everything until a restart
                    self._poisoned = '%s, then %s' % (type(x).__name__, type(y).__name__)
                raise

    def _handle(self, req, principal):
        now = self.clock()
        reqsha = common.sha256_obj(req)
        problems = schemas.validate_request(req)
        if not problems and req['authorization_context']['principal'] != principal:
            problems = ['authorization_context.principal does not equal the authenticated principal']
        if problems:
            a = self.audit.append('REQUEST', now, decision_id=None, request_sha256=reqsha, valid=False, problems=problems[:50])
            return self._respond(schemas.response(req, 'REJECTED', [{'code': 'SCHEMA_INVALID', 'detail': x} for x in problems[:50]],
                                                  audit={'request': a}), now, index=False)
        did, key = req['decision_id'], req['idempotency_key']
        if any(e['decision_id'] not in self.by_decision for e in self._executions()):  # started, never answered: answer first
            self._recover_unanswered(0, 'execution started without a journaled answer; not retried',
                                     'executed without a journaled answer; receipt recovered, not retried')
        if key in self.by_key:
            prior = self.by_decision[self.by_key[key]]
            if prior['request_sha256'] == reqsha:
                self.audit.append('DEDUPE', now, decision_id=did, request_sha256=reqsha, response_ref=prior['audit']['response'])
                return prior
            return self._reject(req, now, 'IDEMPOTENCY_KEY_REUSED', 'the key was used for a different request')
        if did in self.by_decision:
            return self._reject(req, now, 'DECISION_ID_REUSED', 'the decision_id was used with another idempotency_key')
        dh = appr.decision_hash(req)
        refs = {'request': self.audit.append('REQUEST', now, decision_id=did, request_sha256=reqsha, valid=True, request=req,
                                             decision_hash=dh)}
        base = {'audit': refs, 'received_at': schemas.iso(now), 'decision_hash': dh,
                'evidence_refs': [{'kind': 'brain_evidence', 'ref': req['evidence_ref']}]}
        issued = schemas.parse_ts(req['issued_at'])
        if issued > now + schemas.CLOCK_SKEW_S:
            return self._finish(req, 'REJECTED', [('ISSUED_IN_FUTURE', 'issued_at is beyond the %ds skew' % schemas.CLOCK_SKEW_S)], now, base)
        deadline = issued + req['ttl_s']
        base['expires_at'] = schemas.iso(deadline)
        if now >= deadline:
            return self._finish(req, 'EXPIRED', [('TTL_EXPIRED', 'expired at %s' % schemas.iso(deadline))], now, base)
        cfg, cfg_p, cfg_sha = self._config()
        doc, pol_p = self.policy(cfg)
        configured = self._policy_mode(doc)
        eff = schemas.MODES[min(schemas.mode_rank(configured), schemas.mode_rank(req['requested_mode']))]
        base['mode'] = {'configured': configured, 'requested': req['requested_mode'], 'effective': eff, 'config_problems': cfg_p}
        reasons = []
        if schemas.mode_rank(req['requested_mode']) > schemas.mode_rank(configured):
            reasons.append(('MODE_RAISE_REFUSED', 'a request can only lower the policy mode %s' % configured))
        if eff == 'OBSERVE':
            return self._finish(req, 'ACCEPTED', reasons + [('MODE_OBSERVE', 'recorded; no action executes in observe mode')], now,
                                base, final_outcome='RECORDED_OBSERVE_ONLY')
        checks, plan = self._assess(req, cfg, doc, pol_p, now)
        base['checks'] = checks
        base['policy'] = {'sha256': pol.sha256(doc), 'tier': pol.tier(doc, req['action']['type'])} if doc else None
        base['evidence_refs'] += (plan or {}).get('evidence', [])
        refs['checks'] = self.audit.append('CHECKS', now, decision_id=did, checks=checks, plan=plan)
        failed = [c for c in checks if not c['ok']]
        verdict = 'REJECTED' if any(c['class'] == 'REJECT' for c in failed) else 'BLOCKED' if failed else None
        reasons += [(c['check'], c['detail']) for c in failed]
        if eff == 'AUTO_RECOVER' and not self.governed and req['action']['type'] != 'escalate':
            reasons.append(('GOVERNED_AUTHORITY_REQUIRED', 'an action executes only through governance (its token buckets, '
                                                           'cooldowns and dedup); assessed and recorded, never executed here'))
            eff = 'SHADOW'
            base['mode'] = dict(base['mode'], effective=eff, capped_by=['GOVERNED_AUTHORITY_REQUIRED'])
        if eff == 'SHADOW':
            refs['decision'] = self.audit.append('DECISION', now, decision_id=did, mode=eff, would_execute=not failed,
                                                 config_sha256=cfg_sha)
            return self._finish(req, verdict or 'ACCEPTED', reasons + [('MODE_SHADOW', 'assessed and recorded; never executed in SHADOW')],
                                now, base, would_execute=not failed,
                                final_outcome='SHADOW_WOULD_NOT_EXECUTE' if failed else 'SHADOW_WOULD_EXECUTE')
        executor = None
        if not failed:
            if cfg is None:
                verdict, reasons = 'BLOCKED', reasons + [('EXECUTOR_UNAVAILABLE', 'the connector config does not load')]
            elif req['action']['type'] == 'load_shed' and is_default_executor(self.executor_factory):
                verdict, reasons = 'BLOCKED', reasons + [('RESTORATION_UNAVAILABLE', 'load shedding needs its restoration '
                                                          '(run_cleanup), which has no reliable production caller: the production '
                                                          'executor never sheds load')]
            else:
                try:
                    executor = self.executor_factory(cfg, self.escalation_dir)
                except (EngineRefused, ex.ExecutorRefused, ValueError) as e:
                    verdict, reasons = 'BLOCKED', reasons + [('EXECUTOR_UNAVAILABLE', str(e)[:200])]
        refs['decision'] = self.audit.append('DECISION', now, decision_id=did, mode=eff, execute=executor is not None, verdict=verdict,
                                             config_sha256=cfg_sha)
        if executor is None:
            return self._finish(req, verdict, reasons, now, base, would_execute=not failed)
        t = self.clock()
        if t >= deadline:
            return self._finish(req, 'EXPIRED', [('TTL_EXPIRED', 'expired before execution')], t, base)
        cfg2, _, sha2 = load_config_bound(self.config_path)
        if sha2 != cfg_sha or cfg2 is None:  # the executor was built from cfg: execute only under those bytes
            return self._finish(req, 'BLOCKED', [('CONFIG_CHANGED', 'the connector config changed between assessment and execution')],
                                t, base)
        doc2, _ = self.policy(cfg2)
        if self._policy_mode(doc2) != 'AUTO_RECOVER':  # the user may have switched to observe during assessment
            return self._finish(req, 'BLOCKED', [('MODE_CHANGED', 'the policy mode changed before execution')], t, base)
        fs = cfg2.get('factory_store')  # the STOP latch (store.paths), lexists like every other reader; fails closed without it.
        # An escalation (a notification, no infrastructure change) is not withheld.
        if req['action']['type'] != 'escalate' and (not fs or os.path.lexists(store_mod.paths(fs)['stop'])):
            return self._finish(req, 'BLOCKED', [('OPERATOR_STOP', 'the STOP latch is set (or no factory_store names it): no new '
                                                                   'action begins')], self.clock(), base)
        episode = req['correlation']['experiment_id']
        cap = doc2['global']['max_actions_per_episode']
        if req['action']['type'] != 'escalate' and len(self._episode_actions(episode)) >= cap:
            return self._finish(req, 'BLOCKED', [('ONE_ACTION_PER_EPISODE', 'episode %s already used its %d action(s)'
                                                  % (episode, cap))], t, base)
        t = self.clock()  # the instant the action begins: the deadline holds at it, and it stamps the journal
        if t >= deadline:
            return self._finish(req, 'EXPIRED', [('TTL_EXPIRED', 'expired before execution')], t, base)
        if plan['tier'] == 'HIGH':  # the approval assessed must still hold now: unexpired, unused, the same record
            used = {e.get('approval_sha256') for e in self._executions() if e.get('approval_sha256')}
            p, ev = self._approval_check(dh, t, used)
            if p or (ev or {}).get('sha256') != plan.get('approval_sha256'):
                return self._finish(req, 'BLOCKED', [('APPROVAL', 'the approval no longer holds at execution: %s'
                                                      % ('; '.join(p) or 'it is not the approval assessed'))], t, base)
            try:  # consumed in the one approvals root, under this Engine's lock, before the action: no other Engine uses it
                self.approvals().consume(dh, plan['approval_sha256'], t, decision_id=did, state_dir=self.state_dir)
            except appr.ApprovalRefused as e:
                return self._finish(req, 'BLOCKED', [('APPROVAL', 'the approval no longer holds at execution: %s' % e)], t, base)
        rv = {'revert': plan['revert'], 'due_ts': t + plan['max_duration_s']} if plan.get('revert') else {}
        refs['execution_started'] = self.audit.append('EXECUTION_STARTED', t, decision_id=did, op=plan['op'], target=plan['target_key'],
                                                      action=req['action']['type'], episode=episode, decision_hash=dh,
                                                      approval_sha256=plan.get('approval_sha256'), config_sha256=sha2, **rv)
        authority = {'decision_hash': dh, 'tier': plan['tier'], 'approval': plan.get('approval'), 'policy_sha256': pol.sha256(doc2)}
        try:
            xr = executor.execute(plan['op'], did, doc2['global']['executor_timeout_s'], target=req['target'],
                                  namespace_view=self._namespace_view, audit=self._intervention_audit(cfg2), authority=authority,
                                  stop=lambda: not fs or os.path.lexists(store_mod.paths(fs)['stop']),
                                  action_lock=lambda: store_mod.action_lock(fs),  # STOP setters and namespace release take it too
                                  writer_check=lambda: self._writer_problem(fs, req))   # the writer, re-read under that lock
        except ex.ExecutorRefused as e:  # the executor's independent guard refused: recorded, never retried
            xr = {'ok': False, 'rc': None, 'timed_out': False, 'refused': str(e)[:200], 'refused_code': getattr(e, 'code', None)}
        except Exception as e:  # noqa: BLE001 - the action may have happened: answered indeterminate, never retried
            if rv:  # and its restoration stays due
                refs['cleanup_scheduled'] = self._schedule_restoration(did, dict(rv, target=req['target']))
            return self._finish(req, 'COMPLETED', reasons + [('EXECUTION_INDETERMINATE', 'execute raised %s; not retried'
                                                              % type(e).__name__)], self.clock(), base,
                                final_outcome='EXECUTION_INDETERMINATE')
        refs['execution'] = self.audit.append('EXECUTION', self.clock(), decision_id=did, record=xr)
        base['execution_record'] = dict(xr, audit=refs['execution'])
        if rv and not xr.get('refused'):  # a failed action may have partly applied: its restoration still runs
            refs['cleanup_scheduled'] = self._schedule_restoration(did, dict(rv, target=req['target']))
        if not xr['ok']:
            return self._finish(req, 'COMPLETED', reasons + [('EXECUTION_FAILED', 'timeout' if xr['timed_out'] else 'rc %s' % xr['rc'])],
                                self.clock(), base, final_outcome='EXECUTION_TIMEOUT' if xr['timed_out'] else 'EXECUTION_FAILED')
        m, why = None, None  # a measurement failure never causes another infrastructure action: the receipt stays bound
        if self.measure:
            try:
                m = self.measure(req, plan, xr)
            except Exception as e:  # noqa: BLE001
                why = ('MEASUREMENT_FAILED', 'the measurement hook raised %s; executed once, measurement pending' % type(e).__name__)
        if m is not None and why is None and schemas.validate_measurement(m):
            why = ('MEASUREMENT_REFUSED', '; '.join(schemas.validate_measurement(m)[:3])[:300])
        if m is None or why:
            return self._finish(req, 'ACCEPTED', reasons + [('EXECUTED', 'recovery measurement pending')] + ([why] if why else []),
                                self.clock(), base, final_outcome='PENDING_MEASUREMENT')
        return self._outcome(req, base, m, reasons)

    def _namespace_view(self, ns):
        if self.cluster is None:
            raise LookupError('no cluster view configured')
        return self.cluster.namespace(ns)

    def _intervention_audit(self, cfg):
        return ex.InterventionAudit(cfg.get('intervention_audit_dir') or os.path.join(self.state_dir, 'interventions'))

    def _reject(self, req, now, code, detail):
        a = self.audit.append('REQUEST', now, decision_id=req['decision_id'], request_sha256=common.sha256_obj(req), valid=False,
                              problems=[code])
        return self._respond(schemas.response(req, 'REJECTED', [{'code': code, 'detail': detail}], audit={'request': a}), now, index=False)

    def _finish(self, req, status, reasons, ts, base, **kw):
        r = schemas.response(req, status, [{'code': c, 'detail': d} for c, d in reasons], **dict(base, decided_at=schemas.iso(ts), **kw))
        return self._respond(r, ts)

    def _outcome(self, req, base, m, reasons):
        mp = schemas.validate_measurement(m)
        if mp:
            raise EngineRefused('measurement refused: %s' % '; '.join(mp[:5]))
        mref = {'ref': m['ref'], 'sha256': m.get('sha256'), 'outcome': m['outcome']}
        ev = {'outcome': m['outcome'], 'measurement_ref': m['ref'], 'measurement_sha256': m.get('sha256'),
              'evaluator': m.get('evaluator'), 'evaluation_result_sha256': m.get('evaluation_result_sha256'),
              'disposition': m.get('disposition'), 'time_to_recovery_s': m.get('time_to_recovery_s'),
              'evaluated_at': m.get('evaluated_at')}
        base['audit']['outcome'] = self.audit.append('OUTCOME', self.clock(), decision_id=req['decision_id'], measurement=mref,
                                                     evaluation=ev)
        base['recovery_measurement_ref'] = mref
        base['outcome_evaluation'] = ev
        base['evidence_refs'] = base.get('evidence_refs', []) + [dict(mref, kind='recovery_measurement')]
        if m.get('evaluation_result_sha256'):
            base['evidence_refs'] += [{'kind': 'evaluation_result', 'sha256': m['evaluation_result_sha256']}]
        return self._finish(req, 'COMPLETED', reasons + [('OUTCOME_MEASURED', m['outcome'])], self.clock(), base, final_outcome=m['outcome'])

    def record_outcome(self, decision_id, measurement):
        """Finalize an executed decision whose measurement was pending (ACCEPTED -> COMPLETED)."""
        with self._mu:
            r = self.by_decision.get(decision_id)
            if not r or r['final_outcome'] != 'PENDING_MEASUREMENT':
                raise EngineRefused('decision %s has no pending measurement' % decision_id)
            req = self._request(decision_id)
            base = {k: r[k] for k in ('audit', 'received_at', 'expires_at', 'mode', 'checks', 'policy', 'evidence_refs',
                                      'execution_record', 'would_execute', 'decision_hash') if k in r}
            base['audit'] = {k: v for k, v in base['audit'].items() if k != 'response'}
            return self._outcome(req, base, measurement, [(x['code'], x['detail']) for x in r['reasons']
                                                          if x['code'] not in PENDING_CODES])

    WRITER_CHECKS = ('V1_WRITER_LOCK_FREE', 'V2_EXPERIMENT_WRITER_LOCK_FREE', 'FACTORY_WRITER_LOCK_FREE')

    def _writer_problem(self, factory_store, req):
        """None, or why a Kubernetes writer other than this episode's own run holds a writer lock now: the executor asks it
        under the STOP/action lock right before its kubectl call, which the Factory backend also takes to acquire WRITER.lock,
        so the writer cannot change between this answer and the call (formal: NoActionUnderForeignWriter)."""
        for c in self.conflicts.checks(factory_store, req):
            if c['check'] in self.WRITER_CHECKS and not c['ok']:
                return '%s: %s' % (c['check'], c['detail'])
        return None

    def run_cleanup(self):
        """Execute due load-shed reverts (restoration; runs whenever the executor and the policy are usable)."""
        with self._mu:
            now, done = self.clock(), {e['decision_id'] for e in self.audit.entries if e['kind'] == 'CLEANUP_DONE'}
            due = [e for e in self.audit.entries if e['kind'] == 'CLEANUP_SCHEDULED' and e['decision_id'] not in done and e['due_ts'] <= now]
            cfg, _ = load_config(self.config_path)
            doc, p = self.policy(cfg)
            out = []
            for e in due:
                if not cfg or p:
                    out.append(self.audit.append('CLEANUP_BLOCKED', now, decision_id=e['decision_id'], why='no config or no policy'))
                    continue
                # one intervention record per attempt (never reused), so a failed restoration can be tried again
                attempt = 1 + sum(1 for x in self.audit.entries if x['kind'] in ('CLEANUP_FAILED', 'CLEANUP_DONE')
                                  and x['decision_id'] == e['decision_id'])
                fs = cfg.get('factory_store')  # restoration asks no STOP (it is cleanup), but shares the action lock when a store is named
                try:
                    xr = self.executor_factory(cfg, self.escalation_dir).execute(
                        e['op'], '%s-restore-%d' % (e['decision_id'], attempt), doc['global']['executor_timeout_s'],
                        target=e.get('target'),
                        namespace_view=self._namespace_view, audit=self._intervention_audit(cfg),
                        action_lock=(lambda: store_mod.action_lock(fs)) if fs else contextlib.nullcontext)
                except (EngineRefused, ex.ExecutorRefused) as x:
                    xr = {'ok': False, 'refused': str(x)[:200]}
                out.append(self.audit.append('CLEANUP_DONE' if xr['ok'] else 'CLEANUP_FAILED', self.clock(), decision_id=e['decision_id'],
                                             attempt=attempt, record=xr))
            return out

    # ---------------------------------------------------------------- assessment
    def _assess(self, req, cfg, doc, pol_problems, now):
        """(checks, plan) under the one remediation policy."""
        checks = []

        def add(name, ok, detail, cls):
            checks.append({'check': name, 'ok': bool(ok), 'class': cls, 'detail': detail if not ok else 'ok'})
            return ok
        if not add('POLICY_VALID', doc is not None, '; '.join(pol_problems)[:300], 'BLOCK'):
            return checks, None
        a, t = req['action'], req['target']
        kind, prm, ns = a['type'], a.get('params', {}), t['namespace']
        g = doc['global']
        if kind != 'escalate':  # remediation is weighed only once the effect is observed (before the catalogue)
            seen = req.get('effect_observed_at')
            age = now - schemas.parse_ts(seen) if seen else None
            late = seen is not None and schemas.parse_ts(seen) > schemas.parse_ts(req['issued_at'])
            if not add('EFFECT_OBSERVED', age is not None and age >= g['min_effect_observed_s'] and not late,
                       'the incident effect was not observed' if age is None else 'the effect was observed after the request '
                       'was issued' if late else 'the effect was observed %.0f s ago (< %d s)' % (age, g['min_effect_observed_s']),
                       'BLOCK'):
                return checks, None
        rule = pol.action(doc, kind)
        if not add('ACTION_ALLOWED', rule is not None, 'the policy does not allow %s' % kind, 'REJECT'):
            return checks, None
        add('TTL_WITHIN_POLICY', req['ttl_s'] <= rule['ttl_s'], 'ttl_s %d > the policy ttl_s %d of %s' % (req['ttl_s'], rule['ttl_s'], kind),
            'REJECT')
        tk = schemas.target_key(t)
        plan = {'target_key': tk, 'tier': rule['tier'], 'evidence': []}
        if kind == 'escalate':
            plan['op'] = {'op': 'escalate', 'severity': prm['severity'], 'summary': prm['summary'], 'target': t}
            return checks, plan
        if not add('WORLD_NAMESPACE', pol.WORLD_NS_RE.fullmatch(ns), 'namespace %s is not an ODYS world namespace (arena-*)' % ns,
                   'REJECT'):
            return checks, None
        episode = req['correlation']['experiment_id']
        if not add('EPISODE_NAMESPACE', ns == 'arena-' + episode, 'namespace %s is not the episode %s namespace arena-%s'
                   % (ns, episode, episode), 'REJECT'):
            return checks, None
        evidence = set(rule['required_evidence']) | pol.EVIDENCE_FLOOR[kind]   # the floors hold even if a loader is bypassed
        used = len(self._episode_actions(episode))
        add('ONE_ACTION_PER_EPISODE', used < g['max_actions_per_episode'], 'episode %s already used %d of %d action(s)'
            % (episode, used, g['max_actions_per_episode']), 'BLOCK')
        try:
            env = common.read_json(cfg['environment_path']) if cfg and cfg.get('environment_path') else None
        except (OSError, ValueError):
            env = None
        checks += self.conflicts.checks((cfg or {}).get('factory_store'), req)
        try:
            nsv = self._namespace_view(ns)
            err = None
        except Exception as e:  # noqa: BLE001 - any read failure blocks (fail closed)
            nsv, err = None, 'cluster read failed (%s)' % type(e).__name__
        own = [err] if err else pol.ownership_problems(ns, nsv)
        if not add('NAMESPACE_OWNED', not own, '; '.join(own), 'BLOCK'):
            return checks, None
        if kind == 'terminate_db_connections':
            return self._assess_postgres(req, cfg, rule, plan, checks, add, now)
        w = t.get('workload')
        if not add('TARGET_IS_WORKLOAD', isinstance(w, dict), '%s acts on a workload target' % kind, 'REJECT'):
            return checks, None
        try:
            wl = self.cluster.workload(ns, w['kind'], w['name'])
            err = None
        except Exception as e:  # noqa: BLE001
            wl, err = None, 'cluster read failed (%s)' % type(e).__name__
        if not add('TARGET_STATE_READ', wl is not None, err, 'BLOCK'):
            return checks, None
        cur = wl['replicas']
        affected, ok, why, add_pods = cur, True, '', 0
        if kind == 'restart':
            plan['op'] = {'op': 'rollout_restart', 'kind': w['kind'], 'name': w['name'], 'namespace': ns}
        elif kind == 'rollback':
            ok, why = w['kind'] == 'deployment', 'rollback acts on deployments only'
            plan['op'] = {'op': 'rollout_undo', 'name': w['name'], 'namespace': ns, 'to_revision': prm.get('to_revision')}
        elif kind == 'scale':
            new, b = prm['replicas'], rule['bounds']
            ok = b['min_replicas'] <= new <= b['max_replicas'] and abs(new - cur) <= b['max_step']
            why = 'replicas %d outside %d..%d or step |%d| > %d' % (new, b['min_replicas'], b['max_replicas'], new - cur, b['max_step'])
            affected, add_pods = abs(new - cur), max(0, new - cur)
            plan['op'] = {'op': 'scale', 'kind': w['kind'], 'name': w['name'], 'namespace': ns, 'replicas': new, 'current_replicas': cur}
        else:  # load_shed (annotate; restored after max_duration_s)
            b, lvl = rule['bounds'], prm['level_pct']
            ok, why, affected = 0 < lvl <= b['max_level_pct'], 'level_pct must be 1..%d' % b['max_level_pct'], 0
            plan['max_duration_s'] = b['max_duration_s']
            plan['op'] = {'op': 'annotate', 'kind': w['kind'], 'name': w['name'], 'namespace': ns, 'key': b['annotation_key'], 'value': str(lvl)}
            plan['revert'] = dict(plan['op'], value=None)
        add('PARAMS_WITHIN_POLICY', ok, why, 'REJECT')
        mx = rule['blast_radius']['max_pods']
        add('BLAST_RADIUS', affected <= mx, 'affects %d pods (max %d for %s)' % (affected, mx, kind), 'REJECT')
        if 'no_rollout_in_progress' in evidence:
            add('NO_ROLLOUT_IN_PROGRESS', not wl.get('rollout_in_progress'), 'a rollout is in progress on the target', 'BLOCK')
        if add_pods and 'capacity_headroom' in evidence:
            hp = pol.capacity_headroom(env, wl.get('pod_requests'), add_pods, CAPACITY_MARGIN, now, ENVIRONMENT_MAX_AGE_S)
            add('CAPACITY_HEADROOM', not hp, '; '.join(hp), 'BLOCK')
        self._approval(req, cfg, rule, plan, add, now)
        return checks, plan

    def _assess_postgres(self, req, cfg, rule, plan, checks, add, now):
        t, ns = req['target'], req['target']['namespace']
        world = world_binding((cfg or {}).get('worlds_dir'), ns)
        pg = (world or {}).get('postgres') or {}
        # dependency/postgres (WORLD_POSTGRES) names the world's one PostgreSQL: the world record binds at most one
        # (local_env.world_postgres refuses several), and the Brain-safe view never carries the resource name
        ok = isinstance(t.get('dependency'), str) and t['dependency'] in (pg.get('dependency'), WORLD_POSTGRES) and \
            schemas.DNS_RE.fullmatch(str(pg.get('pod'))) and pol.PG_IDENT_RE.fullmatch(str(pg.get('database'))) and \
            pol.PG_IDENT_RE.fullmatch(str(pg.get('user'))) and schemas.DNS_RE.fullmatch(str(pg.get('container')))
        if not add('WORLD_POSTGRES_BOUND', ok, 'the world record (generated with its RBAC) names no PostgreSQL %r'
                   % t.get('dependency'), 'BLOCK'):
            return checks, None
        plan['op'] = {'op': 'pg_terminate', 'namespace': ns, 'dependency': t['dependency'], 'pod': pg['pod'],
                      'container': pg['container'], 'user': pg['user'], 'database': pg['database']}
        add('BLAST_RADIUS', 1 <= rule['blast_radius']['max_pods'], 'the policy blast radius admits no pod for %s'
            % req['action']['type'], 'REJECT')
        self._approval(req, cfg, rule, plan, add, now)
        return checks, plan

    def _approval_check(self, h, now, used):
        """approvals.check of the one root; a root that cannot be named (a relative ODYS_APPROVALS_DIR) is a problem."""
        try:
            return self.approvals().check(h, now, used)
        except appr.ApprovalRefused as e:
            return [str(e)], None

    def _approval(self, req, cfg, rule, plan, add, now):
        if rule['tier'] != 'HIGH':
            return
        used = {e.get('approval_sha256') for e in self._executions() if e.get('approval_sha256')}
        p, ev = self._approval_check(appr.decision_hash(req), now, used)
        add('APPROVAL', not p, '; '.join(p), 'BLOCK')
        if ev and not p:
            plan['evidence'].append({k: ev[k] for k in ('kind', 'decision_hash', 'sha256')})
            plan['approval_sha256'] = ev['sha256']
            plan['approval'] = {k: ev[k] for k in ('approver', 'approver_kind', 'sha256', 'expires_at')}
            if ev.get('source'):
                plan['approval']['source'] = ev['source']   # an auto-approval's provenance
