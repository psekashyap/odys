"""Connector decision engine: brain-request.v1 -> brain-response.v1 under operator mode, adopted policy and conflict checks.

Pipeline (each step journaled in the hash-chained append-only AUDIT.jsonl):
  validate (schema + authenticated principal) -> dedupe (idempotency_key -> the same stored response; a reused key with other
  bytes or a reused decision_id is REJECTED) -> TTL (issued_at + ttl_s; EXPIRED, re-checked right before execution) -> mode gate
  -> single-writer/conflict checks -> policy checks -> executor -> outcome measurement hook -> response.
Mode: read from the operator-owned config file (regular, owned by this user, 0600/0400) on EVERY request, so lowering it is
immediate; missing or invalid config = OBSERVE. effective = min(configured, requested): a Brain can only lower the mode.
  OBSERVE      record only; never assessed for execution, never executed.
  SHADOW       full assessment; would_execute recorded; never executed.
  AUTO_RECOVER executed only when every check passes AND the operator config enables the executor.
A Brain request is never authorization: approval-required classes need a human approval record (policy.verify_approval).
Status: REJECTED = malformed or outside the adopted policy; BLOCKED = allowed in principle but a safety precondition fails now
(conflict, rollout, budget, cooldown, capacity, approval, no policy, executor disabled); EXPIRED; ACCEPTED = recorded/assessed or
executed with measurement pending; COMPLETED = executed and outcome final. An execution is never retried: an EXECUTION_STARTED
without EXECUTION found at start-up becomes EXECUTION_INDETERMINATE.

Experiment worlds (arena-* targets) never go through the remediation policy. They are assessed ONLY under an ADOPTED
experiment-remediation-grant.v1 (grant.py) found in the operator-configured grants_dir. NOT_AN_EXPERIMENT_NAMESPACE is replaced
by the grant checks only for the grant's own arena-ep-* namespace, and only while the grant is unexpired, its experiment, principal,
episode and frozen-contract sha256 match the running experiment's evidence identity, and the experiment is in a granted lifecycle
state. Without a valid grant an arena-* target is REJECTED.
  Arbitration: while FACTORY_AUTO_REMEDIATION=true is active (the granted experiment's own mode, an unknown mode, or any RUNNING
  mode-true experiment in the V2 store) the connector is SHADOW-only for experiment targets: the in-episode Go catalogue acts and
  the connector records. A catalogue-v2 observe_only verb (restart) is likewise SHADOW-only.
  Budgets and cooldowns are per episode (counted over that episode's executions only) and never shared with the policy budgets.
  Every grant-path CHECKS / DECISION / EXECUTION_STARTED / EXECUTION / OUTCOME audit entry carries the evidence identity
  (seed, case_id, contract_sha256, episode_id, ...) and its sha256; the Brain sees only the sha256 and the grant identity.
  The grant, the experiment state and the arbitration are re-checked right before execution.
  Trust root: a grant binds only if its I8 content_sha256 is in the operator config's grant_sha256s allowlist, and every grant /
  delegation / review / contract / run-dir file passes trust.py (owner = connector uid, no group/world write, regular, bounded).
  One state_dir per episode: the first grant-path assessment claims EPISODE-<episode_id>.json in the operator-owned
  episode_ledger_dir (O_EXCL); another state_dir is refused for that episode, so budgets, cooldowns and dedupe cannot be split.
  Re-grants only tighten: the effective max_actions / per_workload_max are the minimum, cooldown_s the maximum, over every
  pinned grant of the episode and every limit already recorded in its EXECUTION_STARTED entries.
  Blinding (review M2/m4): Brain-visible grant-path checks never carry live target state or the lifecycle / arbitration outcome.
  Those checks (experiment state, episode, contract, lifecycle, cover, episode claim, target state, blast radius) collapse into
  one GRANT_CONDITIONS check whose failure code is NOT_PERMITTED; the arbitration cap is reported as NOT_PERMITTED too. The full
  checks stay in the CHECKS audit entry. observe_only verbs never read live target state at all.
"""
import fcntl
import hashlib
import json
import os
import stat
import threading
import time

from .. import common, remediation, store as store_mod
from ..smoke.f06_smoke import V1_LOCK, V2_LOCK, V2_ROOT, proc_locks_holders
from . import executor as ex, grant as grant_mod, policy as pol, schemas, trust

CONFIG_SCHEMA = common.schema('connector-config')
GENESIS = '0' * 64
MAX_CONFIG = 1 << 20


PENDING_CODES = ('EXECUTED', 'MEASUREMENT_FAILED', 'MEASUREMENT_REFUSED', 'RESPONSE_RECOVERED')  # superseded by the outcome


def now():
    """The connector's clock (wall clock): the one time source of a live submission (request TTL, evidence freshness, the final
    pre-execution boundary). Governance never reads a clock of its own; its operator live entry point injects this one."""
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
    """(config, problems). Only an operator-owned 0600/0400 regular file counts; anything else -> OBSERVE."""
    cfg, p, _ = load_config_bound(path)
    return cfg, p


def load_config_bound(path):
    """(config, problems, sha256 of the exact bytes parsed). The bytes are read once from the descriptor that was checked
    (O_NOFOLLOW, same inode as the lstat), so the identity names exactly the configuration the caller then consumes."""
    try:
        st = os.lstat(path)
    except OSError:
        return None, ['CONFIG_MISSING'], None
    if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o077 or st.st_uid != os.getuid():
        return None, ['CONFIG_NOT_OPERATOR_OWNED_0600'], None
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        try:
            fs = os.fstat(fd)
            if (fs.st_dev, fs.st_ino) != (st.st_dev, st.st_ino) or not stat.S_ISREG(fs.st_mode) or fs.st_mode & 0o077 \
                    or fs.st_uid != os.getuid():
                return None, ['CONFIG_NOT_OPERATOR_OWNED_0600'], None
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
    if cfg.get('mode') not in schemas.MODES:
        p.append('CONFIG_MODE')
    exe = cfg.get('executor')
    if not isinstance(exe, dict) or not isinstance(exe.get('enabled'), bool):
        p.append('CONFIG_EXECUTOR')
    if not schemas.REF_ID_RE.fullmatch(str(cfg.get('principal'))):
        p.append('CONFIG_PRINCIPAL')
    for k in ('grants_dir', 'experiment_runs_dir', 'episode_ledger_dir', 'factory_store'):
        if k in cfg and not (isinstance(cfg[k], str) and os.path.isabs(cfg[k])):
            p.append('CONFIG_%s' % k.upper())
    pins = cfg.get('grant_sha256s', [])
    if not isinstance(pins, list) or len(pins) > 1000 or any(not (isinstance(x, str) and grant_mod.SHA_RE.fullmatch(x)) for x in pins):
        p.append('CONFIG_GRANT_SHA256S')
    return (None if p else cfg), p, sha


def is_default_executor(factory):
    """Whether `factory` is the Engine's own production executor (None selects executor_from_config): the real kubectl."""
    return factory is None or factory is executor_from_config


EXECUTOR_PINS = ('kubectl', 'kubectl_sha256', 'kubeconfig', 'kubeconfig_sha256', 'context')


def executor_binding_problems(exe):
    """Why the operator executor block does not bind the runtime inputs: an absolute kubectl and kubeconfig, each pinned by
    the sha256 of its bytes, and an explicit context. [] when bound."""
    exe = exe if isinstance(exe, dict) else {}
    p = ['executor.%s' % k for k in ('kubectl', 'kubeconfig') if not (isinstance(exe.get(k), str) and os.path.isabs(exe[k]))]
    p += ['executor.%s' % k for k in ('kubectl_sha256', 'kubeconfig_sha256') if not grant_mod.SHA_RE.fullmatch(str(exe.get(k)))]
    if 'executor.kubeconfig' not in p:
        try:
            fd = os.open(exe['kubeconfig'], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            with os.fdopen(fd, 'rb') as f:
                refs = ex.kubeconfig_external_refs(f.read(ex.KUBECONFIG_MAX_BYTES + 1)) if stat.S_ISREG(os.fstat(fd).st_mode) \
                    else ['<not a regular file: unverifiable>']
        except OSError:
            refs = []  # an unreadable kubeconfig is refused where its pinned bytes are read (executor.read_pinned)
        if refs:
            p.append('executor.kubeconfig references external credential material (%s)' % ', '.join(refs))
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


class Conflicts:
    """Single-writer and controller-conflict probes (read-only: /proc/locks, the V2 store's public files, namespace labels)."""

    def __init__(self, v1_lock=V1_LOCK, v2_lock=V2_LOCK, v2_store=V2_ROOT, lock_holders=proc_locks_holders):
        self.v1_lock, self.v2_lock, self.v2_store, self.lock_holders = v1_lock, v2_lock, v2_store, lock_holders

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

    def checks(self, ns, ns_view, env, factory_store=None):
        """factory_store (F2): the operator store (store.py) whose WRITER.lock the guarded Factory backend holds while an
        experiment runs. Without it the Factory writer cannot be checked, so the check fails closed."""
        c = []
        for name, path in (('V1_WRITER_LOCK_FREE', self.v1_lock), ('V2_EXPERIMENT_WRITER_LOCK_FREE', self.v2_lock)):
            held = self.lock_holders(path)
            c.append((name, not held, 'held by %d process(es)' % len(held) if held else 'free'))  # no host paths to the Brain
        if not factory_store:
            c.append(('FACTORY_WRITER_LOCK_FREE', False, 'no factory_store configured: the Factory writer lock cannot be checked'))
        else:
            held = self.lock_holders(store_mod.paths(factory_store)['writer_lock'])
            c.append(('FACTORY_WRITER_LOCK_FREE', not held, 'held by %d process(es)' % len(held) if held else 'free'))
        labels = (ns_view or {}).get('labels') or {}
        exp = pol.WORLD_NS_RE.fullmatch(ns) or labels.get('arena.aiops/owned') == 'true' or \
            labels.get('app.kubernetes.io/managed-by') == 'arena-ctl' or ns in ((env or {}).get('experiment_namespaces_active') or [])
        c.append(('NOT_AN_EXPERIMENT_NAMESPACE', not exp, 'a Factory experiment owns %s' % ns if exp else 'ok'))
        live = self.running_inepisode_remediation()
        c.append(('NO_INEPISODE_FACTORY_REMEDIATION', not live,
                  'FACTORY_AUTO_REMEDIATION=true experiment(s) running: %s' % live[:5] if live else 'none'))
        return [{'check': n, 'ok': bool(ok), 'class': 'BLOCK', 'detail': d} for n, ok, d in c]


class Engine:
    def __init__(self, state_dir, config_path, cluster=None, executor_factory=None, measure=None, conflicts=None, clock=time.time,
                 experiments=None, config_sha256=None):
        if config_sha256 is not None and not grant_mod.SHA_RE.fullmatch(str(config_sha256)):
            raise EngineRefused('config_sha256 must be a sha256')
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        self.state_dir, self.config_path, self.clock = state_dir, config_path, clock
        self.config_sha256 = config_sha256  # the operator-authorized identity of the config bytes (None: bound per decision only)
        self.experiments = experiments  # grant.ExperimentView; None = RunDirExperimentView(config experiment_runs_dir) per request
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
        record_outcome can still finalize it); without one the outcome is EXECUTION_INDETERMINATE. Either way the idempotency
        and decision indexes answer every later submission with this response, so nothing executes again."""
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
        """(config, problems, sha256) of the operator config as read now; a config whose bytes are not the operator-authorized
        identity (config_sha256) does not bind (-> OBSERVE), exactly like an invalid one."""
        cfg, p, sha = load_config_bound(self.config_path)
        if cfg is not None and self.config_sha256 is not None and sha != self.config_sha256:
            return None, p + ['CONFIG_IDENTITY_MISMATCH'], sha
        return cfg, p, sha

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
        return {'configured': cfg['mode'] if cfg else 'OBSERVE', 'default': 'OBSERVE', 'config_valid': cfg is not None,
                'config_problems': p, 'executor_enabled': bool(cfg and cfg['executor']['enabled'] and cfg['mode'] == 'AUTO_RECOVER'),
                'audit': {'entries': len(self.audit.entries), 'head': self.audit.head}}

    def policy(self, cfg=None):
        if cfg is None:
            cfg, _, _ = self._config()
        if not cfg or not cfg.get('policy_path'):
            return None, ['NO_POLICY_CONFIGURED']
        return pol.load(cfg['policy_path'], cfg.get('policy_sha256'))

    def get(self, decision_id):
        return self.by_decision.get(decision_id)

    def _executions(self):
        return [e for e in self.audit.entries if e['kind'] == 'EXECUTION_STARTED']

    # ---------------------------------------------------------------- pipeline
    def _schedule_restoration(self, did, st):
        return self.audit.append('CLEANUP_SCHEDULED', self.clock(), decision_id=did, op=st['revert'], due_ts=st['due_ts'])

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
        refs = {'request': self.audit.append('REQUEST', now, decision_id=did, request_sha256=reqsha, valid=True, request=req)}
        base = {'audit': refs, 'received_at': schemas.iso(now), 'evidence_refs': [{'kind': 'brain_evidence', 'ref': req['evidence_ref']}]}
        issued = schemas.parse_ts(req['issued_at'])
        if issued > now + schemas.CLOCK_SKEW_S:
            return self._finish(req, 'REJECTED', [('ISSUED_IN_FUTURE', 'issued_at is beyond the %ds skew' % schemas.CLOCK_SKEW_S)], now, base)
        deadline = issued + req['ttl_s']
        base['expires_at'] = schemas.iso(deadline)
        if now >= deadline:
            return self._finish(req, 'EXPIRED', [('TTL_EXPIRED', 'expired at %s' % schemas.iso(deadline))], now, base)
        cfg, cfg_p, cfg_sha = self._config()
        configured = cfg['mode'] if cfg else 'OBSERVE'
        eff = schemas.MODES[min(schemas.mode_rank(configured), schemas.mode_rank(req['requested_mode']))]
        base['mode'] = {'configured': configured, 'requested': req['requested_mode'], 'effective': eff, 'config_problems': cfg_p}
        reasons = []
        if schemas.mode_rank(req['requested_mode']) > schemas.mode_rank(configured):
            reasons.append(('MODE_RAISE_REFUSED', 'a request can only lower the operator mode %s' % configured))
        if eff == 'OBSERVE':
            return self._finish(req, 'ACCEPTED', reasons + [('MODE_OBSERVE', 'recorded; no action executes in OBSERVE')], now,
                                base, final_outcome='RECORDED_OBSERVE_ONLY')
        checks, plan, rec, body, ctx = self._assess(req, cfg, now)
        full_checks, checks = checks, self._brain_checks(checks)
        base['checks'] = checks
        gx = self._grant_audit(ctx)
        if ctx['scope'] == 'grant':
            base['grant'] = ctx.get('grant_ref')
            base['evidence_identity_sha256'] = ctx.get('evidence_identity_sha256')
        else:
            base['policy'] = {'policy_id': body['policy_id'], 'version': body['version'], 'content_sha256': rec['content_sha256']} if body else None
        base['evidence_refs'] += (plan or {}).get('evidence', [])
        refs['checks'] = self.audit.append('CHECKS', now, decision_id=did, checks=full_checks, plan=plan,
                                           **(dict(gx, scope='grant', grant_assessment=ctx['operator_detail'])
                                              if ctx['scope'] == 'grant' else {}))
        failed = [c for c in checks if not c['ok']]
        verdict = 'REJECTED' if any(c['class'] == 'REJECT' for c in failed) else 'BLOCKED' if failed else None
        reasons += [('NOT_PERMITTED' if c['check'] == 'GRANT_CONDITIONS' else c['check'], c['detail']) for c in failed]
        caps = ctx.get('mode_caps') or []  # [(brain code, brain detail, operator code)]
        if caps:
            seen = []
            for b, d, _ in caps:
                if (b, d) not in seen:
                    seen.append((b, d))
            reasons += seen
            bound = 'OBSERVE' if ctx.get('max_mode') == 'OBSERVE' else 'SHADOW'
            if schemas.mode_rank(eff) > schemas.mode_rank(bound):
                eff = bound
                base['mode'] = dict(base['mode'], effective=bound, capped_by=sorted({b for b, _, _ in caps}))
            gx = dict(gx, mode_caps=[o for _, _, o in caps])
        if eff == 'AUTO_RECOVER' and ctx['scope'] != 'grant' and not self.config_sha256 and req['action']['type'] != 'escalate':
            # a direct entry (server.py builds an Engine with no governance pin): a product action needs the governed authority
            reasons.append(('GOVERNED_AUTHORITY_REQUIRED', 'a product action executes only through governance, which pins the '
                                                           'operator config identity; assessed and recorded, never executed here'))
            eff = 'SHADOW'
            base['mode'] = dict(base['mode'], effective=eff,
                                capped_by=sorted(set(base['mode'].get('capped_by', [])) | {'GOVERNED_AUTHORITY_REQUIRED'}))
        if eff == 'OBSERVE':  # a grant max_mode OBSERVE: recorded only, never executed (the checks stay in the audit)
            return self._finish(req, verdict or 'ACCEPTED', reasons, now, base, final_outcome='RECORDED_OBSERVE_ONLY')
        if eff == 'SHADOW':
            refs['decision'] = self.audit.append('DECISION', now, decision_id=did, mode=eff, would_execute=not failed,
                                                 config_sha256=cfg_sha, **gx)
            return self._finish(req, verdict or 'ACCEPTED', reasons + [('MODE_SHADOW', 'assessed and recorded; never executed in SHADOW')],
                                now, base, would_execute=not failed,
                                final_outcome='SHADOW_WOULD_NOT_EXECUTE' if failed else 'SHADOW_WOULD_EXECUTE')
        executor = None
        if not failed:
            if not (cfg and cfg['executor']['enabled']):
                verdict, reasons = 'BLOCKED', reasons + [('EXECUTOR_DISABLED', 'the operator config does not enable the executor')]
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
                                             config_sha256=cfg_sha, **gx)
        if executor is None:
            return self._finish(req, verdict, reasons, now, base, would_execute=not failed)
        t = self.clock()
        if t >= deadline:
            return self._finish(req, 'EXPIRED', [('TTL_EXPIRED', 'expired before execution')], t, base)
        cfg2, _, sha2 = load_config_bound(self.config_path)  # the operator may have lowered the mode during assessment
        if not (cfg2 and cfg2['mode'] == 'AUTO_RECOVER' and cfg2['executor']['enabled']):
            return self._finish(req, 'BLOCKED', [('MODE_CHANGED', 'operator mode/executor changed before execution')], t, base)
        if sha2 != cfg_sha:  # the executor was built from cfg (whose bytes matched any operator pin): execute only under those bytes
            return self._finish(req, 'BLOCKED', [('CONFIG_CHANGED', 'the operator config changed between assessment and execution')],
                                t, base)
        xkw = {}
        if ctx['scope'] == 'grant':
            rp, fresh = self._grant_recheck(req, cfg2, ctx, t, deadline)
            if rp:
                refs['grant_recheck'] = self.audit.append('GRANT_RECHECK_FAILED', t, decision_id=did, problems=rp[:20], **gx)
                return self._finish(req, 'BLOCKED', [('NOT_PERMITTED', 'not permitted under the experiment grant now; not executed')],
                                    t, base)
            xkw = {'grant': ctx['grant_rec'], 'lifecycle_state': fresh['lifecycle_state']}
        fs = cfg2.get('factory_store')  # the existing ODYS STOP latch (store.paths), checked as lexists like every other reader;
        # every scope and entry fails closed without a store naming it. An escalation (a notification, no infrastructure
        # change) is not withheld.
        if req['action']['type'] != 'escalate' and (not fs or os.path.lexists(store_mod.paths(fs)['stop'])):
            return self._finish(req, 'BLOCKED', [('OPERATOR_STOP', 'the operator STOP latch is set (or no factory_store names it): '
                                                                   'no new action begins')], self.clock(), base)
        t = self.clock()  # the instant the action begins: the deadline holds at it, and it stamps the journal
        if t >= deadline:
            return self._finish(req, 'EXPIRED', [('TTL_EXPIRED', 'expired before execution')], t, base)
        rv = {'revert': plan['revert'], 'due_ts': t + plan['max_duration_s']} if plan.get('revert') else {}
        refs['execution_started'] = self.audit.append('EXECUTION_STARTED', t, decision_id=did, op=plan['op'], target=plan['target_key'],
                                                      action=req['action']['type'], approval_sha256=plan.get('approval_sha256'),
                                                      config_sha256=sha2, **rv,
                                                      **(dict(gx, scope='grant', episode_id=ctx['episode_id'], limits=ctx['limits'])
                                                         if gx else {}))
        if req['action']['type'] in ('restart', 'rollback', 'scale'):  # the op acts on the request's own target workload
            xkw['target'] = req['target']
        try:
            xr = executor.execute(plan['op'], did, body['executor_timeout_s'], **xkw)
        except ex.ExecutorRefused as e:  # the executor's independent guard refused: recorded, never retried
            xr = {'ok': False, 'rc': None, 'timed_out': False, 'refused': str(e)[:200]}
        except Exception as e:  # noqa: BLE001 - the action may have happened: answered indeterminate, never retried
            if rv:  # and its restoration stays due
                refs['cleanup_scheduled'] = self._schedule_restoration(did, dict(rv))
            return self._finish(req, 'COMPLETED', reasons + [('EXECUTION_INDETERMINATE', 'execute raised %s; not retried'
                                                              % type(e).__name__)], self.clock(), base,
                                final_outcome='EXECUTION_INDETERMINATE')
        refs['execution'] = self.audit.append('EXECUTION', self.clock(), decision_id=did, record=xr, **gx)
        base['execution_record'] = dict(xr, audit=refs['execution'])
        if rv and xr['ok']:
            refs['cleanup_scheduled'] = self._schedule_restoration(did, dict(rv))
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
              'evaluated_at': m.get('evaluated_at'), 'evidence_identity_sha256': base.get('evidence_identity_sha256'),
              'grant': base.get('grant')}
        gx = {}
        if base.get('evidence_identity_sha256'):
            ei = next((e.get('evidence_identity') for e in reversed(self.audit.entries)
                       if e.get('decision_id') == req['decision_id'] and e.get('evidence_identity')), None)
            gx = {'evidence_identity': ei, 'evidence_identity_sha256': base['evidence_identity_sha256'], 'grant': base.get('grant')}
        base['audit']['outcome'] = self.audit.append('OUTCOME', self.clock(), decision_id=req['decision_id'], measurement=mref,
                                                     evaluation=ev, **gx)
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
                                      'execution_record', 'would_execute', 'grant', 'evidence_identity_sha256') if k in r}
            base['audit'] = {k: v for k, v in base['audit'].items() if k != 'response'}
            return self._outcome(req, base, measurement, [(x['code'], x['detail']) for x in r['reasons']
                                                          if x['code'] not in PENDING_CODES])

    def run_cleanup(self):
        """Execute due load-shed reverts (experiment-independent restoration; runs whenever the executor is enabled)."""
        with self._mu:
            now, done = self.clock(), {e['decision_id'] for e in self.audit.entries if e['kind'] == 'CLEANUP_DONE'}
            due = [e for e in self.audit.entries if e['kind'] == 'CLEANUP_SCHEDULED' and e['decision_id'] not in done and e['due_ts'] <= now]
            cfg, _ = load_config(self.config_path)
            rec, p = self.policy()
            out = []
            for e in due:
                if not (cfg and cfg['executor']['enabled']) or p:
                    out.append(self.audit.append('CLEANUP_BLOCKED', now, decision_id=e['decision_id'], why='executor disabled or no policy'))
                    continue
                xr = self.executor_factory(cfg, self.escalation_dir).execute(e['op'], e['decision_id'], rec['body']['executor_timeout_s'])
                out.append(self.audit.append('CLEANUP_DONE' if xr['ok'] else 'CLEANUP_FAILED', self.clock(), decision_id=e['decision_id'], record=xr))
            return out

    # ---------------------------------------------------------------- assessment
    def _assess(self, req, cfg, now):
        if pol.WORLD_NS_RE.fullmatch(req['target']['namespace']):
            return self._assess_grant(req, cfg, now)
        return self._assess_policy(req, cfg, now) + ({'scope': 'policy'},)

    def _assess_policy(self, req, cfg, now):
        checks = []

        def add(name, ok, detail, cls):
            checks.append({'check': name, 'ok': bool(ok), 'class': cls, 'detail': detail if not ok else 'ok'})
            return ok
        rec, problems = self.policy(cfg)
        if problems:  # full problems (may name host paths) go to the operator audit only
            self.audit.append('POLICY_PROBLEMS', now, decision_id=req['decision_id'], problems=problems[:50])
        if not add('POLICY_ADOPTED', not problems, 'the configured policy does not bind (%d problems; see the audit)' % len(problems), 'BLOCK'):
            return checks, None, rec, None
        body, t, a = rec['body'], req['target'], req['action']
        prm = a.get('params', {})
        add('PRINCIPAL_ALLOWED', req['authorization_context']['principal'] in body['principals'], 'principal not in policy', 'REJECT')
        add('TTL_WITHIN_POLICY', req['ttl_s'] <= body['max_ttl_s'], 'ttl_s > max_ttl_s %d' % body['max_ttl_s'], 'REJECT')
        add('NAMESPACE_ALLOWED', t['namespace'] in body['namespaces_allowed'], 'namespace not allowed by policy', 'REJECT')
        rule = pol.match_rule(body, t)
        if not add('ACTION_ALLOWED', rule and a['type'] in rule['actions'], 'no rule allows %s on %s' % (a['type'], schemas.target_key(t)), 'REJECT'):
            return checks, None, rec, body
        tk = schemas.target_key(t)
        plan = {'target_key': tk, 'rule_id': rule['rule_id'], 'evidence': []}
        if a['type'] == 'escalate':
            plan['op'] = {'op': 'escalate', 'severity': prm['severity'], 'summary': prm['summary'], 'target': t}
            return checks, plan, rec, body
        try:
            env = common.read_json(cfg['environment_path']) if cfg.get('environment_path') else None
        except (OSError, ValueError):
            env = None
        ns, w = t['namespace'], t['workload']
        try:
            if self.cluster is None:
                raise LookupError('no cluster view configured')
            nsv = self.cluster.namespace(ns)
            wl = self.cluster.workload(ns, w['kind'], w['name']) if nsv.get('exists') and not nsv.get('deleting') else None
            gate = self.cluster.workload(ns, 'deployment', rule['load_shed']['gate']) \
                if a['type'] == 'load_shed' and rule['load_shed']['mechanism'] == 'gate_scale' and wl else None
            err = None if wl else 'namespace missing or deleting'
        except Exception as e:  # noqa: BLE001 - any read failure blocks (fail closed)
            nsv, wl, gate, err = None, None, None, 'cluster read failed (%s)' % type(e).__name__
        checks += self.conflicts.checks(ns, nsv, env, cfg.get('factory_store'))
        if not add('TARGET_STATE_READ', wl is not None, err, 'BLOCK'):
            return checks, None, rec, body
        cur = wl['replicas']
        affected, reduction, ok, why, add_pods = cur, 0.0, True, '', 0
        if a['type'] == 'restart':
            plan['op'] = {'op': 'rollout_restart', 'kind': w['kind'], 'name': w['name'], 'namespace': ns}
        elif a['type'] == 'rollback':
            plan['op'] = {'op': 'rollout_undo', 'name': w['name'], 'namespace': ns, 'to_revision': prm.get('to_revision')}
        elif a['type'] == 'scale':
            new, sc = prm['replicas'], rule['scale']
            ok = sc['min_replicas'] <= new <= sc['max_replicas'] and abs(new - cur) <= sc['max_step']
            why = 'replicas %d outside %d..%d or step |%d| > %d' % (new, sc['min_replicas'], sc['max_replicas'], new - cur, sc['max_step'])
            affected, reduction, add_pods = abs(new - cur), (cur - new) / cur if new < cur and cur else 0.0, max(0, new - cur)
            plan['op'] = {'op': 'scale', 'kind': w['kind'], 'name': w['name'], 'namespace': ns, 'replicas': new, 'current_replicas': cur}
        else:  # load_shed
            ls, lvl = rule['load_shed'], prm['level_pct']
            ok, why, reduction, plan['max_duration_s'] = 0 < lvl <= ls['max_level_pct'], 'level_pct must be 1..%d' % ls['max_level_pct'], lvl / 100.0, ls['max_duration_s']
            if ls['mechanism'] == 'annotate':
                affected = 0
                plan['op'] = {'op': 'annotate', 'kind': w['kind'], 'name': w['name'], 'namespace': ns, 'key': ls['annotation_key'], 'value': str(lvl)}
                plan['revert'] = dict(plan['op'], value=None)
            else:
                gr = gate['replicas']
                affected = max(0, gr - ls['shed_replicas'])
                plan['op'] = {'op': 'scale', 'kind': 'deployment', 'name': ls['gate'], 'namespace': ns, 'replicas': ls['shed_replicas'], 'current_replicas': gr}
                plan['revert'] = dict(plan['op'], replicas=gr, current_replicas=ls['shed_replicas'])
        add('PARAMS_WITHIN_RULE', ok, why, 'REJECT')
        br = body['blast_radius']
        add('BLAST_RADIUS', affected <= br['max_pods_affected'] and reduction <= br['max_capacity_reduction_fraction'] + 1e-9,
            'affects %d pods (max %d), capacity reduction %.2f (max %.2f)' % (affected, br['max_pods_affected'], reduction,
                                                                             br['max_capacity_reduction_fraction']), 'REJECT')
        add('NO_ROLLOUT_IN_PROGRESS', not wl.get('rollout_in_progress') and not (gate or {}).get('rollout_in_progress'),
            'a rollout is in progress on the target', 'BLOCK')
        execs = [e for e in self._executions() if e['action'] != 'escalate' and e.get('episode_id') is None]  # grant budgets are per episode
        for name, scope in (('BUDGET_GLOBAL', None), ('BUDGET_PER_SERVICE', tk)):
            b = body['budgets']['global' if scope is None else 'per_service']
            n = sum(1 for e in execs if e['ts'] > now - b['window_s'] and (scope is None or e['target'] == scope))
            add(name, n < b['max'], '%d executions in %ds >= budget %d' % (n, b['window_s'], b['max']), 'BLOCK')
        cd = body['cooldowns']
        last_t = max([e['ts'] for e in execs if e['target'] == tk] or [-1e18])
        last_g = max([e['ts'] for e in execs] or [-1e18])
        add('COOLDOWN', now - last_t >= cd['per_target_s'] and now - last_g >= cd['global_s'],
            'cooldown: %.0fs since target, %.0fs since any (need %d / %d)' % (now - last_t, now - last_g, cd['per_target_s'], cd['global_s']), 'BLOCK')
        if add_pods:
            cp = body['capacity']
            hp = pol.capacity_headroom(env, wl.get('pod_requests'), add_pods, cp['safety_margin'], now, cp['max_environment_age_s'])
            add('CAPACITY_HEADROOM', not hp, '; '.join(hp), 'BLOCK')
        if a['type'] in body['approval_required']:
            ar = req['authorization_context'].get('approval_ref')
            if ar is None:
                add('HUMAN_APPROVAL', False, '%s requires a human approval_ref' % a['type'], 'BLOCK')
            else:
                used = {e.get('approval_sha256') for e in self._executions()}
                ap, aref = pol.verify_approval(body, ar, req, now, used)
                add('HUMAN_APPROVAL', not ap, '; '.join(ap), 'BLOCK')
                if aref:
                    plan['evidence'].append(aref)
                    plan['approval_sha256'] = aref['sha256']
        return checks, plan, rec, body

    # ---------------------------------------------------------------- experiment-world grant path
    @staticmethod
    def _grant_audit(ctx):
        """Operator-audit linkage for a grant-path entry: the grant identity and the full evidence identity (seed included)."""
        if ctx.get('scope') != 'grant' or not ctx.get('grant_ref'):
            return {}
        return {'grant': ctx['grant_ref'], 'evidence_identity': ctx.get('evidence_identity'),
                'evidence_identity_sha256': ctx.get('evidence_identity_sha256')}

    def _view(self, cfg):
        if self.experiments is not None:
            return self.experiments
        return grant_mod.RunDirExperimentView(cfg['experiment_runs_dir']) if cfg.get('experiment_runs_dir') else None

    @staticmethod
    def _brain_checks(checks):
        """The Brain-visible projection: checks marked brain=False (live target state, lifecycle, episode/contract binding, cover,
        episode claim) are replaced by ONE GRANT_CONDITIONS check with a generic detail; the full list goes to the audit only."""
        vis = [{k: v for k, v in c.items() if k != 'brain'} for c in checks if c.get('brain', True)]
        masked = [c for c in checks if not c.get('brain', True)]
        if masked:
            ok = all(c['ok'] for c in masked)
            vis.append({'check': 'GRANT_CONDITIONS', 'ok': ok, 'class': 'BLOCK',
                        'detail': 'ok' if ok else 'not permitted under the experiment grant now'})
        return vis

    def _select_grant(self, cfg, req, now):
        """(path, adoption record, operator_problems, peers). Only grants whose I8 content_sha256 is operator-pinned in the config
        (grant_sha256s) and which verify can bind. Among those for this namespace and experiment, the one whose validity window
        contains now binds (latest issued_at; a tie is ambiguous and refused); with none current, the latest is returned so its
        expiry is reported. peers = every pinned verifying grant of this episode (for the tighten-only limits)."""
        ns, xid = req['target']['namespace'], req['correlation']['experiment_id']
        if not cfg.get('grants_dir'):
            return None, None, ['NO_GRANTS_DIR_CONFIGURED'], []
        pins = set(cfg.get('grant_sha256s') or [])
        if not pins:
            return None, None, ['NO_GRANT_PINS_CONFIGURED: the config pins no grant_sha256s'], []
        dp = trust.dir_problems(cfg['grants_dir'], 'grants_dir')
        if dp:
            return None, None, dp, []
        found = grant_mod.find(cfg['grants_dir'], ns) if grant_mod.EPISODE_NS_RE.fullmatch(ns) else []
        if not found:
            return None, None, ['no grant names %s' % ns], []
        good, why = [], []
        for p, r, pr in found:
            if pr:
                why.append('%s: %s' % (os.path.basename(p), '; '.join(pr)))
            elif r['grant']['content_sha256'] not in pins:
                why.append('%s: grant %s is not operator-pinned' % (os.path.basename(p), r['grant']['content_sha256'][:12]))
            elif r['grant']['experiment_id'] != xid:
                why.append('%s: another experiment' % os.path.basename(p))
            else:
                good.append((p, r))
        if not good:
            return None, None, why[:20], []
        cur = [(p, r) for p, r in good if not grant_mod.time_problems(r['grant'], now)] or good
        top = max(schemas.parse_ts(r['grant']['issued_at']) for _, r in cur)
        cur = [(p, r) for p, r in cur if schemas.parse_ts(r['grant']['issued_at']) == top]
        if len(cur) > 1:
            return None, None, ['GRANT_AMBIGUOUS: %s' % sorted(os.path.basename(p) for p, _ in cur)], []
        return cur[0][0], cur[0][1], [], [r for _, r in good]

    def _limits(self, episode, grant, peers):
        """Tighten-only: min max_actions / per_workload_max and max cooldown_s over every pinned grant of the episode and every limit
        already recorded for it in the audit (a later, looser re-grant never raises a cap or shortens the cooldown)."""
        ls = [{'max_actions': g['budget']['max_actions'], 'per_workload_max': g['budget']['per_workload_max'],
               'cooldown_s': g['cooldown_s']} for g in [grant] + [r['grant'] for r in peers]]
        ls += [e['limits'] for e in self._executions() if e.get('episode_id') == episode and isinstance(e.get('limits'), dict)]
        return {'max_actions': min(x['max_actions'] for x in ls), 'per_workload_max': min(x['per_workload_max'] for x in ls),
                'cooldown_s': max(x['cooldown_s'] for x in ls)}

    def _claim_episode(self, cfg, episode, now):
        """Problems ([] = this state_dir holds the episode). The claim file is created once (O_EXCL, 0444) in the operator-owned
        episode_ledger_dir; a claim by another state_dir refuses this engine for that episode."""
        d = cfg.get('episode_ledger_dir')
        if not d:
            return ['NO_EPISODE_LEDGER_CONFIGURED']
        dp = trust.dir_problems(d, 'episode_ledger_dir')
        if dp:
            return dp
        path = os.path.join(d, 'EPISODE-%s.json' % episode)  # episode matches the I8 namespace rule: [a-z0-9-] only
        me = os.path.realpath(self.state_dir)
        body = {'schema': common.schema('connector-episode-claim'), 'episode_id': episode, 'state_dir': me,
                'claimed_at': schemas.iso(now)}
        try:
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
        except FileExistsError:
            try:
                rec = trust.read_json(path, 1 << 16, 'episode claim')
            except trust.Untrusted as e:
                return [str(e)]
            if not isinstance(rec, dict) or rec.get('episode_id') != episode or rec.get('state_dir') != me:
                return ['episode %s is held by another connector state_dir' % episode]
            return []
        except OSError as e:
            return ['episode claim failed (%s)' % type(e).__name__]
        try:
            os.write(fd, (json.dumps(body, sort_keys=True) + '\n').encode())
            os.fsync(fd)
        finally:
            os.close(fd)
        self.audit.append('EPISODE_CLAIMED', now, episode_id=episode, claim=body)
        return []

    def _assess_grant(self, req, cfg, now):
        checks, op_detail = [], {}
        ctx = {'scope': 'grant', 'operator_detail': op_detail, 'mode_caps': []}

        def add(name, ok, detail, cls, operator=None, brain=True):
            c = {'check': name, 'ok': bool(ok), 'class': cls, 'detail': detail if not ok else 'ok'}
            if not brain:
                c['brain'] = False
            checks.append(c)
            if operator is not None and not ok:
                op_detail[name] = operator
            return ok
        t, a = req['target'], req['action']
        ns = t['namespace']
        path, rec, gp, peers = self._select_grant(cfg, req, now)
        if gp:
            self.audit.append('GRANT_PROBLEMS', now, decision_id=req['decision_id'], namespace=ns, problems=gp[:50])
        if rec is None:  # the blanket refusal stands unless a valid, pinned grant binds this namespace and experiment
            add('NOT_AN_EXPERIMENT_NAMESPACE', False, 'an experiment world namespace needs a valid, operator-pinned adopted '
                'experiment-remediation-grant.v1 for this experiment (see the audit)', 'REJECT', gp[:20])
            return checks, None, None, None, ctx
        g, gpol = rec['grant'], rec['policy']
        episode = grant_mod.episode_id(g)
        ctx.update(grant_rec=rec, grant_path=path, grant_ref=grant_mod.ref(rec), episode_id=episode)
        add('EXPERIMENT_GRANT', True, 'ok', 'REJECT')
        add('GRANT_PRINCIPAL', req['authorization_context']['principal'] in gpol['principals'], 'principal not in the grant', 'REJECT')
        add('TTL_WITHIN_GRANT', req['ttl_s'] <= gpol['max_request_ttl_s'], 'ttl_s > max_request_ttl_s %d' % gpol['max_request_ttl_s'],
            'REJECT')
        deadline = schemas.parse_ts(req['issued_at']) + req['ttl_s']
        tp = grant_mod.time_problems(g, now, deadline)
        add('GRANT_UNEXPIRED', not tp, '; '.join(tp), 'REJECT')
        w, prm = t.get('workload'), a.get('params', {})
        if not add('ACTION_ALLOWED', bool(w) and grant_mod.granted(g, w['kind'], w['name'], a['type']),
                   'the grant does not allow %s on %s' % (a['type'], schemas.target_key(t)), 'REJECT'):
            return checks, None, rec, gpol, ctx
        if a['type'] == 'rollback':
            add('PARAMS_WITHIN_GRANT', 'to_revision' not in prm, 'catalogue v2 rollout_undo is a plain undo (no to_revision)', 'REJECT')
        tk = schemas.target_key(t)
        plan = {'target_key': tk, 'grant_id': g['grant_id'], 'evidence': []}
        cp = self._claim_episode(cfg, episode, now)
        add('EPISODE_LEDGER', not cp, 'not permitted', 'BLOCK', cp, brain=False)
        view = self._view(cfg)
        try:
            if view is None:
                raise LookupError('no experiment view configured')
            st = view.state(g['experiment_id'])
            eip = grant_mod.validate_evidence_identity(st.get('evidence_identity'))
            if eip:
                raise LookupError('; '.join(eip))
            err = None
        except Exception as e:  # noqa: BLE001 - any read failure blocks (fail closed)
            st, err = None, '%s: %s' % (type(e).__name__, str(e)[:200])
        if not add('EXPERIMENT_STATE_READ', st is not None, 'not permitted', 'BLOCK', err, brain=False):
            return checks, None, rec, gpol, ctx
        ei = st['evidence_identity']
        ctx.update(evidence_identity=ei, evidence_identity_sha256=common.sha256_obj(ei), lifecycle_state=st.get('lifecycle_state'))
        add('GRANT_EPISODE', ei['episode_id'] == episode, 'not permitted', 'REJECT', {'running': ei['episode_id'], 'granted': episode},
            brain=False)
        cpp = grant_mod.contract_problems(rec, ei)
        add('GRANT_CONTRACT_SHA', not cpp, 'not permitted', 'REJECT', cpp, brain=False)
        add('LIFECYCLE_STATE', st.get('lifecycle_state') in g['allowed_lifecycle_states'], 'not permitted', 'BLOCK', {'state': st.get('lifecycle_state'),
                                                               'granted': g['allowed_lifecycle_states']}, brain=False)
        cov = grant_mod.cover_problems(g, st.get('services'))
        add('GRANT_COVER', not cov, 'not permitted', 'REJECT', cov, brain=False)
        # arbitration with in-episode FACTORY_AUTO_REMEDIATION: mode true (or unknown) -> SHADOW-only (the Go catalogue acts)
        live = self.conflicts.running_inepisode_remediation()
        mode = st.get('factory_auto_remediation')
        if mode is not False or live or g['in_episode_auto_remediation']:
            ctx['mode_caps'].append(('NOT_PERMITTED', 'not permitted under the experiment grant now; recorded only',
                                     'INEPISODE_REMEDIATION_SHADOW_ONLY'))
            op_detail['ARBITRATION'] = {'experiment_mode': mode, 'grant_declares': g['in_episode_auto_remediation'],
                                        'running_mode_true': live[:5]}
        if schemas.mode_rank(g['max_mode']) < schemas.mode_rank('AUTO_RECOVER'):
            ctx['mode_caps'].append(('GRANT_MAX_MODE', 'the grant bounds the connector mode to %s' % g['max_mode'], 'GRANT_MAX_MODE'))
            ctx['max_mode'] = g['max_mode']
        observe_only = not grant_mod.GRANT_VERBS[a['type']]['executes']
        if observe_only:
            ctx['mode_caps'].append((remediation.OBSERVE_ONLY_REASON, '%s is observe_only in %s: assessed and recorded, never '
                                     'executed' % (a['type'], grant_mod.CATALOGUE_VERSION), remediation.OBSERVE_ONLY_REASON))
        held = self.conflicts.lock_holders(self.conflicts.v1_lock)
        add('V1_WRITER_LOCK_FREE', not held, 'held by %d process(es)' % len(held), 'BLOCK')
        if a['type'] == 'escalate':
            plan['op'] = {'op': 'escalate', 'severity': prm['severity'], 'summary': prm['summary'], 'target': t}
        elif observe_only:  # never executed: live target state is neither read nor reported (no oracle over the cover)
            plan['op'] = {'op': 'rollout_restart', 'kind': w['kind'], 'name': w['name'], 'namespace': ns}
        else:
            try:
                if self.cluster is None:
                    raise LookupError('no cluster view configured')
                nsv = self.cluster.namespace(ns)
                wl = self.cluster.workload(ns, w['kind'], w['name']) if nsv.get('exists') and not nsv.get('deleting') else None
                err = None if wl else 'namespace missing or deleting'
            except Exception as e:  # noqa: BLE001
                wl, err = None, 'cluster read failed (%s)' % type(e).__name__
            if not add('TARGET_STATE_READ', wl is not None, 'not permitted', 'BLOCK', err, brain=False):
                return checks, None, rec, gpol, ctx
            # rollback: a stuck bad rollout is the very fault rollout_undo remediates, so rollout-in-progress does not block
            plan['op'] = {'op': 'rollout_undo', 'name': w['name'], 'namespace': ns, 'to_revision': None}
            mx = gpol['blast_radius']['max_pods_affected']
            add('BLAST_RADIUS', wl['replicas'] <= mx, 'not permitted', 'REJECT',
                'affects %d pods (max %d)' % (wl['replicas'], mx), brain=False)
        lim = self._limits(episode, g, peers)
        ctx['limits'] = lim
        if lim != {'max_actions': g['budget']['max_actions'], 'per_workload_max': g['budget']['per_workload_max'],
                   'cooldown_s': g['cooldown_s']}:
            op_detail['REGRANT_TIGHTEN_ONLY'] = {'effective': lim}
        execs = [e for e in self._executions() if e.get('episode_id') == episode]
        add('BUDGET_EPISODE', len(execs) < lim['max_actions'],
            '%d actions in this episode >= budget %d' % (len(execs), lim['max_actions']), 'BLOCK')
        nt = sum(1 for e in execs if e['target'] == tk)
        add('BUDGET_WORKLOAD', nt < lim['per_workload_max'], '%d actions on this workload in this episode >= budget %d'
            % (nt, lim['per_workload_max']), 'BLOCK')
        last = max([e['ts'] for e in execs] or [-1e18])
        add('COOLDOWN', now - last >= lim['cooldown_s'], 'episode cooldown: %.0fs since the last action (need %d)'
            % (now - last, lim['cooldown_s']), 'BLOCK')
        if a['type'] in gpol['approval_required']:
            ar = req['authorization_context'].get('approval_ref')
            if ar is None:
                add('HUMAN_APPROVAL', False, '%s requires a human approval_ref under this grant' % a['type'], 'BLOCK')
            else:
                used = {e.get('approval_sha256') for e in self._executions()}
                ap, aref = pol.verify_approval(gpol, ar, req, now, used)
                add('HUMAN_APPROVAL', not ap, '; '.join(ap), 'BLOCK')
                if aref:
                    plan['evidence'].append(aref)
                    plan['approval_sha256'] = aref['sha256']
        return checks, plan, rec, gpol, ctx

    def _grant_recheck(self, req, cfg, ctx, t, deadline):
        """Problems ([] = still valid) right before execution: the same grant still binds, is unexpired, the experiment is still in a
        granted state under the same evidence identity, and no in-episode remediation became active."""
        path, rec, gp, peers = self._select_grant(cfg, req, t)
        if gp or rec['content_sha256'] != ctx['grant_ref']['adoption_sha256']:
            return ['grant changed or no longer verifies'] + gp[:5], None
        g = rec['grant']
        p = grant_mod.time_problems(g, t, deadline)
        if self._limits(ctx['episode_id'], g, peers) != ctx['limits']:
            p.append('the effective episode limits changed')
        p += self._claim_episode(cfg, ctx['episode_id'], t)
        try:
            st = self._view(cfg).state(g['experiment_id'])
        except Exception as e:  # noqa: BLE001
            return p + ['experiment state unreadable (%s)' % type(e).__name__], None
        if common.sha256_obj(st.get('evidence_identity')) != ctx['evidence_identity_sha256']:
            p.append('evidence identity changed')
        if st.get('lifecycle_state') not in g['allowed_lifecycle_states']:
            p.append('lifecycle state %s not granted' % st.get('lifecycle_state'))
        if st.get('factory_auto_remediation') is not False or self.conflicts.running_inepisode_remediation():
            p.append('in-episode remediation active')
        p += grant_mod.cover_problems(g, st.get('services'))
        return p + grant_mod.contract_problems(rec, st.get('evidence_identity')), st
