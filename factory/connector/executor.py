"""The one remediation executor of ODYS and the read-only cluster view the engine assesses against.

An Executor runs exactly one planned op. Ops are built by the engine from the remediation policy, never from Brain text:
  rollout_restart {kind, name, namespace} | scale {kind, name, namespace, replicas, current_replicas}
  rollout_undo {name, namespace, to_revision?} | annotate {kind, name, namespace, key, value|None (=remove)}
  pg_terminate {namespace, dependency, pod, container, user, database}: pg_terminate_backend for every session of that database
      on the world's PostgreSQL pod except the executor's own (pid <> pg_backend_pid());
  escalate {severity, summary, target}  -- an escalation record + a notify line; no cluster call, same for every executor.
Every cluster op (ported from arena/internal/remediation, which this replaces):
  - acts only in an ODYS world namespace (arena-*, policy.WORLD_NS_RE) that exists, is not being deleted and carries both
    ownership labels, read live right before the action (policy.ownership_problems; remediation/kubectl.go KubectlExecutor.Run);
  - is preceded by a durable, write-once PRE-INTERVENTION.json in the intervention audit and followed by its
    INTERVENTION-OUTCOME.json bound to it by sha256 (InterventionAudit; arena-gate intervention_audit.go and
    remediation/audit.go). A pre record that fails, or takes more than AUDIT_WRITE_TIMEOUT_S, refuses the action; STOP seen
    after the pre record and before the action gives NO_ACTION (interrupted); the outcome record is always attempted after the
    action, under the same bound, and its failure is recorded without failing the answer. A guard of the executor that refuses
    after the pre record and before kubectl runs (pins, identity, target) is recorded REFUSED with its code, never INTERRUPTED.
    A pre record without its outcome is an intervention whose result is unknown (InterventionAudit.result).
    The live ownership read, the pre record, the last STOP check and the kubectl call run under the store's STOP/action lock
    (store.action_lock), which setting STOP (store.set_stop) and releasing a world namespace also take: STOP set, or the
    namespace released, after the last check cannot reach the cluster before the action.
KubectlRemediationExecutor is the only cluster writer: explicit --context, a fixed verb allowlist, every token re-validated, a
per-op timeout, never a retry, and only the kubectl and kubeconfig bytes pinned by sha256 in the connector config (read_pinned)
on the request's own target (target_problem). It runs only as its own service account: the kubeconfig carries one bounded-lifetime
bearer token and no client certificate or password (kubeconfig_identity_problems); before every op the API server is asked who
that token is (`kubectl auth whoami`, a SelfSubjectReview), which must be the executor ServiceAccount (EXECUTOR_SUBJECT), and
whether it holds cluster-admin rights or can read secrets, anywhere or in the op's world namespace, or do anything there
(MUST_DENY, MUST_DENY_IN_NAMESPACE); another user, a `yes`, or an answer that is not a plain `no` refuses.
"""
import base64
import binascii
import hashlib
import json
import os
import re
import shutil
import stat
import subprocess
import tempfile
import threading
import time

from .. import common, local_env
from . import policy as pol, schemas

KUBECTL_VERBS = {'rollout_restart': ('rollout', 'restart'), 'scale': ('scale',), 'rollout_undo': ('rollout', 'undo'),
                 'annotate': ('annotate',), 'pg_terminate': ('exec',)}
ANN_KEY_RE = re.compile(r'[a-z0-9.-]{1,63}/[a-z0-9-]{1,63}')
PRE_INTERVENTION, INTERVENTION_OUTCOME = 'PRE-INTERVENTION.json', 'INTERVENTION-OUTCOME.json'
PRE_SCHEMA, OUTCOME_SCHEMA = 'odys.pre-intervention.v1', 'odys.intervention-outcome.v1'
AUDIT_WRITE_TIMEOUT_S = 10          # = arena-gate: a record not durable within 10 s counts as unwritable
NO_RECORD, RESULT_UNKNOWN = 'NO_RECORD', 'RESULT_UNKNOWN'


def _bounded(fn, timeout_s):
    """fn() on a daemon thread, waited for at most timeout_s: its value, its exception, or TimeoutError. A write that
    overruns finishes (or fails) on its own; the caller has already refused or recorded it."""
    box = {}

    def run():
        try:
            box['v'] = fn()
        except BaseException as e:  # noqa: BLE001 - handed to the caller
            box['e'] = e
    t = threading.Thread(target=run, daemon=True)
    t.start()
    t.join(timeout_s)
    if t.is_alive():
        raise TimeoutError('not durable within %ss' % timeout_s)
    if 'e' in box:
        raise box['e']
    return box['v']
AUDIT_UNWRITABLE = 'INTERVENTION_AUDIT_UNWRITABLE'


class ExecutorRefused(RuntimeError):
    """A refusal before anything ran; `code` names it in the intervention outcome (REFUSED)."""

    def __init__(self, msg, code='EXECUTOR_REFUSED'):
        super().__init__(msg)
        self.code = code


def pg_terminate_sql(database):
    """The one statement pg_terminate runs: every other session of `database`, never the executor's own."""
    if not pol.PG_IDENT_RE.fullmatch(str(database)):
        raise ExecutorRefused('database name refused')
    return ("SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()"
            % database)


def check_op(op):
    """Refuse any op outside the allowlist, outside an ODYS world namespace or with an invalid token (defense in depth; the
    engine already validated)."""
    o = op.get('op')
    if o == 'escalate':
        return
    if o not in KUBECTL_VERBS:
        raise ExecutorRefused('op %r is not allowlisted' % (o,))
    ns = op.get('namespace')
    if not schemas.DNS_RE.fullmatch(str(ns)) or not pol.WORLD_NS_RE.fullmatch(str(ns)):
        raise ExecutorRefused('namespace %r refused: not an ODYS world namespace' % (ns,))
    if o == 'pg_terminate':
        if not schemas.DNS_RE.fullmatch(str(op.get('pod'))) or not pol.PG_IDENT_RE.fullmatch(str(op.get('user'))) \
                or not schemas.DNS_RE.fullmatch(str(op.get('container'))):
            raise ExecutorRefused('pg_terminate target refused')
        pg_terminate_sql(op.get('database'))
        return
    if not schemas.DNS_RE.fullmatch(str(op.get('name'))) or op.get('kind', 'deployment') not in schemas.WORKLOAD_KINDS:
        raise ExecutorRefused('workload refused')
    if o == 'scale' and not all(isinstance(op.get(k), int) and not isinstance(op.get(k), bool) and 0 <= op[k] <= 1000
                                for k in ('replicas', 'current_replicas')):
        raise ExecutorRefused('scale replicas refused')
    if o == 'annotate' and (not ANN_KEY_RE.fullmatch(str(op.get('key'))) or
                            (op.get('value') is not None and not re.fullmatch(r'[0-9]{1,3}', str(op['value'])))):
        raise ExecutorRefused('annotation refused')
    if o == 'rollout_undo' and op.get('to_revision') is not None and not isinstance(op['to_revision'], int):
        raise ExecutorRefused('to_revision refused')


def _nested(path, base):
    return path == base or path.startswith(base.rstrip(os.sep) + os.sep)


class InterventionAudit:
    """The intervention audit (ported from arena-gate intervention_audit.go): <root>/<decision>/PRE-INTERVENTION.json written,
    fsynced and made read-only BEFORE the action, INTERVENTION-OUTCOME.json after it (succeeded, failed or interrupted), each
    written once and bound by sha256. The root is an absolute directory of this user that no one else can write and that lies
    apart from every directory the Brain reads (`apart`). One directory per decision, never reused."""

    def __init__(self, root, apart=()):
        if not (isinstance(root, str) and os.path.isabs(root)):
            raise ExecutorRefused('the intervention audit root must be an absolute path')
        os.makedirs(root, mode=0o700, exist_ok=True)
        st = os.lstat(root)
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o022:
            raise ExecutorRefused('the intervention audit root must be a directory of this user without group/world write')
        real = os.path.realpath(root)
        for other in apart:
            ro = os.path.realpath(other)
            if _nested(real, ro) or _nested(ro, real):
                raise ExecutorRefused('the intervention audit overlaps a directory the Brain reads')
        self.root = real

    def _dir(self, decision_id):
        name = re.sub(r'[^A-Za-z0-9._-]', '_', str(decision_id))
        if name in ('', '.', '..'):
            raise ExecutorRefused('decision id is not a path element')
        return os.path.join(self.root, name)

    def before(self, decision_id, record, timeout_s=None):
        """The pre-intervention record, durable before the action: any error or a write slower than timeout_s refuses."""
        d = self._dir(decision_id)

        def write():
            os.mkdir(d, 0o700)  # one directory per decision, never shared or reused
            return self._write(d, PRE_INTERVENTION, dict(record, schema=PRE_SCHEMA, decision_id=decision_id))
        try:
            return _bounded(write, AUDIT_WRITE_TIMEOUT_S if timeout_s is None else timeout_s)
        except (OSError, TimeoutError, ValueError) as e:
            raise ExecutorRefused('%s: %s' % (AUDIT_UNWRITABLE, type(e).__name__))

    def after(self, decision_id, pre_sha256, record, timeout_s=None):
        """The outcome record (sha256), under the same bound; raises when it is not durable in time."""
        return _bounded(lambda: self._write(self._dir(decision_id), INTERVENTION_OUTCOME, dict(
            record, schema=OUTCOME_SCHEMA, decision_id=decision_id, pre_intervention_sha256=pre_sha256)),
            AUDIT_WRITE_TIMEOUT_S if timeout_s is None else timeout_s)

    def result(self, decision_id):
        """NO_RECORD (no intervention began), RESULT_UNKNOWN (a pre record without its outcome: the action may or may not
        have run), else the recorded outcome (SUCCEEDED, FAILED, INTERRUPTED, REFUSED or NO_ACTION)."""
        d = self._dir(decision_id)
        if not os.path.exists(os.path.join(d, PRE_INTERVENTION)):
            return NO_RECORD
        try:
            return common.read_json(os.path.join(d, INTERVENTION_OUTCOME))['outcome']
        except (OSError, ValueError, KeyError, TypeError):
            return RESULT_UNKNOWN

    @staticmethod
    def _write(d, name, obj):
        raw = (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode()
        p = os.path.join(d, name)
        fd = os.open(p, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        try:
            os.write(fd, raw)
            os.fsync(fd)
        finally:
            os.close(fd)
        os.chmod(p, 0o444)
        dfd = os.open(d, os.O_RDONLY)
        try:
            os.fsync(dfd)
        finally:
            os.close(dfd)
        return hashlib.sha256(raw).hexdigest()


class Executor:
    name = 'abstract'

    def __init__(self, escalation_dir, clock=time.time):
        self.escalation_dir, self.clock = escalation_dir, clock

    def execute(self, op, decision_id, timeout_s, target=None, namespace_view=None, audit=None, authority=None, stop=None,
                action_lock=None, writer_check=None):
        """Run one op. A cluster op needs `namespace_view` (ns -> {exists, labels, deleting}, read now), `audit`
        (InterventionAudit) and `action_lock` (a zero-argument callable giving the store's STOP/action lock,
        store.action_lock); without any of them it is refused before anything runs. The lock is held from the live
        ownership read through the kubectl call: setting STOP (store.set_stop) and releasing a world namespace take the same
        lock, so neither can happen between the last check and the action. `stop()` (the operator's STOP latch, true when it
        cannot tell) is asked once more after the pre-intervention record: set, nothing runs (NO_ACTION). `writer_check()`
        (None, or why the Factory writer lock is not free or this episode's own run) is asked under the same lock right
        before the kubectl call: a writer that changed after the Engine's assessment refuses (REFUSED, nothing runs)."""
        check_op(op)
        t0 = time.time()
        if op['op'] == 'escalate':
            rec = self._escalate(op, decision_id)
        else:
            if namespace_view is None or audit is None or action_lock is None:
                raise ExecutorRefused('a cluster op needs the live namespace ownership check, the intervention audit and the '
                                      'STOP/action lock')
            try:
                lock = action_lock()
                lock.__enter__()
            except Exception as e:  # noqa: BLE001 - a lock that cannot be taken refuses (fail closed)
                raise ExecutorRefused('the STOP/action lock could not be taken (%s): nothing runs' % type(e).__name__,
                                      'ACTION_LOCK_BUSY')
            try:
                rec = self._execute_locked(op, decision_id, timeout_s, target, namespace_view, audit, authority, stop, t0,
                                           writer_check)
            finally:
                lock.__exit__(None, None, None)
        rec.update(executor=self.name, op=op['op'], started_at=schemas.iso(t0), finished_at=schemas.iso(time.time()))
        return rec

    def _execute_locked(self, op, decision_id, timeout_s, target, namespace_view, audit, authority, stop, t0, writer_check=None):
        """The last ownership check, the pre record, the last STOP check and the one kubectl call, all under the action lock."""
        try:
            view = namespace_view(op['namespace'])
        except Exception as e:  # noqa: BLE001 - an unreadable namespace refuses (fail closed)
            raise ExecutorRefused('namespace %s could not be read (%s)' % (op['namespace'], type(e).__name__))
        why = pol.ownership_problems(op['namespace'], view)
        if why:
            raise ExecutorRefused('; '.join(why))
        pre = audit.before(decision_id, {'op': op, 'target': target, 'authority': authority, 'recorded_at': schemas.iso(t0)})
        if stop is not None and stop():
            self._after(audit, decision_id, pre, op, t0, 'NO_ACTION', {}, True)
            raise ExecutorRefused('OPERATOR_STOP after the pre-intervention record: no action ran (NO_ACTION)')
        why = writer_check() if writer_check is not None else None
        if why:
            self._after(audit, decision_id, pre, op, t0, 'REFUSED', {'refused': 'FACTORY_WRITER_CHANGED', 'detail': str(why)[:300]},
                        False)
            raise ExecutorRefused('the Factory writer lock changed after assessment: %s' % why, 'FACTORY_WRITER_CHANGED')
        rec, interrupted, refused = None, True, False
        try:
            rec = self._run(op, timeout_s, target)
            interrupted = False
        except ExecutorRefused as e:   # refused by a guard before kubectl ran: REFUSED with its code, not INTERRUPTED
            refused = True
            self._after(audit, decision_id, pre, op, t0, 'REFUSED', {'refused': e.code, 'detail': str(e)[:300]}, False)
            raise
        finally:
            if not refused:
                outcome = 'SUCCEEDED' if rec and rec.get('ok') else 'INTERRUPTED' if interrupted else 'FAILED'
                body = dict(rec or {})
                rec = dict(body, intervention_audit=self._after(audit, decision_id, pre, op, t0, outcome, body, interrupted))
        return rec

    @staticmethod
    def _after(audit, decision_id, pre, op, t0, outcome, body, interrupted):
        """Write the outcome record; a failure is recorded in the receipt and never fails the answer."""
        ref = {'pre_intervention_sha256': pre, 'outcome_sha256': None}
        try:
            ref['outcome_sha256'] = audit.after(decision_id, pre, {
                'op': op['op'], 'started_at': schemas.iso(t0), 'finished_at': schemas.iso(time.time()), 'outcome': outcome,
                'record': body, 'interrupted': interrupted})
        except Exception as e:  # noqa: BLE001 - the action's result stands; the missing outcome reads RESULT_UNKNOWN
            ref['outcome_error'] = '%s: %s' % (type(e).__name__, str(e)[:160])
        return ref

    def _escalate(self, op, decision_id):
        os.makedirs(self.escalation_dir, mode=0o700, exist_ok=True)
        body = {'schema': common.schema('escalation'), 'decision_id': decision_id, 'severity': op['severity'],
                'summary': op['summary'], 'target': op['target'], 'at': common.utcnow()}
        path = os.path.join(self.escalation_dir, 'ESC-%s.json' % decision_id.replace(':', '_'))
        try:
            sha = common.write_once(path, body)
        except FileExistsError:
            return {'ok': True, 'rc': 0, 'timed_out': False, 'note': 'already escalated', 'record_sha256': common.sha256_file(path)}
        with open(os.path.join(self.escalation_dir, 'NOTIFY.jsonl'), 'a') as f:
            f.write(json.dumps({'decision_id': decision_id, 'severity': op['severity'], 'record': os.path.basename(path),
                                'sha256': sha}, sort_keys=True) + '\n')
        return {'ok': True, 'rc': 0, 'timed_out': False, 'record_sha256': sha}

    def _run(self, op, timeout_s, target=None):
        raise NotImplementedError


class FakeExecutor(Executor):
    """Records ops; never touches a cluster. fail/timeout switch the simulated result."""
    name = 'fake'

    def __init__(self, escalation_dir, fail=False, timeout=False, clock=time.time):
        super().__init__(escalation_dir, clock)
        self.ops, self.fail, self.timeout = [], fail, timeout

    def _run(self, op, timeout_s, target=None):
        self.ops.append(dict(op))
        if self.timeout:
            return {'ok': False, 'rc': None, 'timed_out': True}
        return {'ok': not self.fail, 'rc': 1 if self.fail else 0, 'timed_out': False}


def target_problem(op, target):
    """Why `op` is not an action on the request's own target (namespace and workload; for pg_terminate the namespace and the
    PostgreSQL dependency), or None."""
    if not isinstance(target, dict) or op.get('namespace') != target.get('namespace'):
        return 'the op is not in the request target namespace'
    if op.get('op') == 'pg_terminate':
        return None if target.get('dependency') and op.get('dependency') == target['dependency'] else \
            'the op is not on the request target dependency'
    w = target.get('workload')
    if not isinstance(w, dict):
        return 'the request names no target workload'
    if (op.get('kind', 'deployment'), op.get('name')) != (w.get('kind'), w.get('name')):
        return 'the op is not on the request target %s/%s/%s' % (target.get('namespace'), w.get('kind'), w.get('name'))
    return None


def read_pinned(path, sha256, what, exec_bit=False):
    """The bytes of `path` if it is an absolute regular non-symlink file owned by root or this user, without group/world
    write, whose sha256 is the pin; else ExecutorRefused. One read from the checked descriptor: the verified bytes are the
    bytes used."""
    if not (isinstance(path, str) and os.path.isabs(path)):
        raise ExecutorRefused('the %s is not an absolute path' % what)
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as e:
        raise ExecutorRefused('the %s cannot be opened as a regular non-symlink file (%s)' % (what, type(e).__name__))
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode) or st.st_uid not in (0, os.getuid()) or st.st_mode & 0o022:
            raise ExecutorRefused('the %s is not a regular file owned by root or this user without group/world write' % what)
        chunks = []
        while True:
            b = os.read(fd, 1 << 20)
            if not b:
                break
            chunks.append(b)
    finally:
        os.close(fd)
    raw = b''.join(chunks)
    if hashlib.sha256(raw).hexdigest() != sha256:
        raise ExecutorRefused('the %s is not the pinned bytes' % what)
    return raw


KUBECONFIG_EXTERNAL_KEYS = ('client-certificate', 'client-key', 'certificate-authority', 'tokenFile', 'token-file', 'exec',
                            'auth-provider')
KUBECONFIG_MAX_BYTES = 1 << 20
_KUBECONFIG_EXTERNAL_RE = re.compile(r'(?<![\w-])["\']?(%s)["\']?\s*:' % '|'.join(map(re.escape, KUBECONFIG_EXTERNAL_KEYS)),
                                     re.IGNORECASE)  # an older kubectl decodes JSON field names regardless of case
# YAML constructs a lexical check cannot see through (each can spell, or stand for, a key without its plain text): escapes,
# anchors and aliases, explicit keys and tags. A kubeconfig that uses one is not checked but refused (fail closed).
_KUBECONFIG_UNVERIFIABLE = ((re.compile(r'\\'), 'a backslash escape'),
                            (re.compile(r'(?:^|[\s\[{,])[&*][^\s,\]}]'), 'a YAML anchor or alias'),
                            (re.compile(r'(?m)(?:^[\s-]*|[\[{,]\s*)\?(?:\s|$)'), 'a YAML explicit key'),
                            (re.compile(r'(?:^|[\s\[{,:-])!'), 'a YAML tag'))


def kubeconfig_external_refs(raw):
    """Why kubeconfig bytes `raw` cannot be run on their pin alone: the keys that reference credential material outside those
    bytes (a certificate, key or CA file, a token file, an exec or auth-provider plugin; any letter case), and the constructs
    that make the bytes unverifiable by this lexical check (not UTF-8, over KUBECONFIG_MAX_BYTES, escapes, YAML anchors,
    aliases, explicit keys or tags). The sha256 pin covers the bytes only, so each fails closed; inline *-data and token
    fields are inside the pinned bytes. [] when the bytes reference nothing outside themselves."""
    if len(raw) > KUBECONFIG_MAX_BYTES:
        return ['<larger than %d bytes: unverifiable>' % KUBECONFIG_MAX_BYTES]
    try:
        text = raw.decode('utf-8')
    except UnicodeDecodeError:
        return ['<not UTF-8: unverifiable>']
    found = sorted(set(m.lower() if m.lower() != 'tokenfile' else 'tokenFile' for m in _KUBECONFIG_EXTERNAL_RE.findall(text)))
    return found + ['<%s: unverifiable>' % why for rx, why in _KUBECONFIG_UNVERIFIABLE if rx.search(text)]


# The executor's identity is its service account's token, nothing else: a client certificate (kind's admin kubeconfig is one) or a
# basic-auth password is a person's or the cluster admin's identity, never the executor's.
IDENTITY_FORBIDDEN_KEYS = ('client-certificate-data', 'client-key-data', 'username', 'password')
_IDENTITY_FORBIDDEN_RE = re.compile(r'(?<![\w-])["\']?(%s)["\']?\s*:' % '|'.join(map(re.escape, IDENTITY_FORBIDDEN_KEYS)),
                                    re.IGNORECASE)
TOKEN_MAX_LIFETIME_S = 24 * 3600   # a token that lives longer is not bounded (local_env mints 8 h at most)
# What the executor identity must be DENIED, asked before every op with the pinned bytes (`kubectl auth can-i`): cluster-admin
# (every verb on every resource everywhere) and reading secrets anywhere.
MUST_DENY = (('auth', 'can-i', '*', '*', '--all-namespaces'), ('auth', 'can-i', 'list', 'secrets', '--all-namespaces'))
# ... and in the world namespace of the op: reading its secrets, or every verb on every resource there.
MUST_DENY_IN_NAMESPACE = (('auth', 'can-i', 'get', 'secrets'), ('auth', 'can-i', '*', '*'))
# The one identity the executor runs as: its ServiceAccount (local_env issues its bounded token).
EXECUTOR_SUBJECT = local_env.EXECUTOR_SUBJECT


def _no_duplicate_keys(pairs):
    keys = [k for k, _ in pairs]
    if len(keys) != len(set(keys)):
        raise ValueError('duplicate key')
    return dict(pairs)


def token_claims(token):
    """The claims of a JWT bearer token (its payload, unverified: the API server verifies the signature), None when it is not one."""
    parts = token.split('.') if isinstance(token, str) else []
    if len(parts) != 3:
        return None
    try:
        claims = json.loads(base64.urlsafe_b64decode(parts[1] + '=' * (-len(parts[1]) % 4)))
    except (ValueError, binascii.Error):
        return None
    return claims if isinstance(claims, dict) else None


def kubeconfig_identity_problems(raw, now=None):
    """Why kubeconfig bytes `raw` are not the executor's own bounded identity: no client certificate, key, username or password
    (any letter case, anywhere in the bytes); a JSON kubeconfig (local_env writes it; `kubectl config view --raw --minify
    --flatten -o json` makes one) with exactly one user whose only field is a bearer token, a JWT with integer iat and exp whose
    lifetime is at most TOKEN_MAX_LIFETIME_S; with `now`, also not expired. [] when it is."""
    try:
        text = raw.decode('utf-8')
    except UnicodeDecodeError:
        return ['<not UTF-8: unverifiable>']
    p = ['%s (not the service-account token identity)' % k for k in sorted({m.lower() for m in _IDENTITY_FORBIDDEN_RE.findall(text)})]
    try:
        doc = json.loads(text, object_pairs_hook=_no_duplicate_keys)
    except ValueError:
        return p + ['not a JSON kubeconfig with unique keys (the executor identity cannot be read)']
    users = doc.get('users') if isinstance(doc, dict) else None
    user = users[0].get('user') if isinstance(users, list) and len(users) == 1 and isinstance(users[0], dict) else None
    if not (isinstance(user, dict) and set(user) == {'token'} and isinstance(user['token'], str)):
        return p + ['not exactly one user whose only credential is a bearer token']
    c = token_claims(user['token']) or {}
    exp, iat = c.get('exp'), c.get('iat')
    if not all(isinstance(x, int) and not isinstance(x, bool) for x in (exp, iat)):
        return p + ['the token is not a bounded-lifetime service-account token (no integer iat and exp)']
    if exp - iat > TOKEN_MAX_LIFETIME_S or exp <= iat:
        p.append('the token lifetime %ds is not within (0, %ds]' % (exp - iat, TOKEN_MAX_LIFETIME_S))
    if now is not None and exp <= now:
        p.append('the token expired at %s (`odys local up` issues a new one)' % schemas.iso(exp))
    return p


class KubectlRemediationExecutor(Executor):
    """Runs only bound: kubectl_sha256 and kubeconfig_sha256 (engine.executor_from_config requires both) pin the bytes of the
    absolute kubectl and kubeconfig. Each execution re-reads and verifies both, copies the verified bytes into a private
    0700 directory and runs that copy with that kubeconfig copy, so a PATH entry, a replaced binary or an edited kubeconfig
    never runs. Without the pins nothing runs (argv() still renders the command)."""
    name = 'kubectl'

    def __init__(self, escalation_dir, context, kubectl='kubectl', kubeconfig=None, clock=time.time, kubectl_sha256=None,
                 kubeconfig_sha256=None):
        super().__init__(escalation_dir, clock)
        if not context:
            raise ExecutorRefused('an explicit kube context is required')
        self.context, self.kubectl, self.kubeconfig = context, kubectl, kubeconfig
        self.kubectl_sha256, self.kubeconfig_sha256 = kubectl_sha256, kubeconfig_sha256

    def argv(self, op, timeout_s):
        check_op(op)
        o, ns = op['op'], op['namespace']
        ref = '%s/%s' % (op.get('kind', 'deployment'), op.get('name'))
        args = list(KUBECTL_VERBS[o])
        if o == 'rollout_restart':
            args += [ref]
        elif o == 'scale':
            args += [ref, '--current-replicas=%d' % op['current_replicas'], '--replicas=%d' % op['replicas']]
        elif o == 'rollout_undo':
            args += ['deployment/%s' % op['name']] + (['--to-revision=%d' % op['to_revision']] if op.get('to_revision') else [])
        elif o == 'annotate':
            args += [ref, '--overwrite', ('%s=%s' % (op['key'], op['value'])) if op['value'] is not None else op['key'] + '-']
        elif o == 'pg_terminate':
            args += [op['pod'], '-c', op['container'], '--', 'psql', '-U', op['user'], '-d', op['database'], '-At', '-c',
                     pg_terminate_sql(op['database'])]
        cmd = [self.kubectl, '--context', self.context] + (['--kubeconfig', self.kubeconfig] if self.kubeconfig else [])
        return cmd + ['--request-timeout=%ds' % timeout_s, '-n', ns] + args

    def _run(self, op, timeout_s, target=None):
        if not (self.kubectl_sha256 and self.kubeconfig_sha256 and self.kubeconfig):
            raise ExecutorRefused('the kubectl executor is not bound to pinned kubectl and kubeconfig bytes', 'EXECUTOR_NOT_BOUND')
        why = target_problem(op, target)
        if why:
            raise ExecutorRefused(why, 'NOT_THE_REQUEST_TARGET')
        cmd = self.argv(op, timeout_s)
        try:
            exe = read_pinned(self.kubectl, self.kubectl_sha256, 'kubectl executable')
            kc = read_pinned(self.kubeconfig, self.kubeconfig_sha256, 'kubeconfig')
        except ExecutorRefused as e:
            raise ExecutorRefused(str(e), 'NOT_THE_PINNED_BYTES')
        refs = kubeconfig_external_refs(kc)
        if refs:
            raise ExecutorRefused('the kubeconfig references external credential material outside its pinned bytes (%s)'
                                  % ', '.join(refs), 'KUBECONFIG_EXTERNAL_CREDENTIALS')
        who = kubeconfig_identity_problems(kc, self.clock())
        if who:
            raise ExecutorRefused('the kubeconfig is not the executor\'s own bounded identity (%s)' % '; '.join(who),
                                  'EXECUTOR_IDENTITY')
        bound = {'kubectl_sha256': self.kubectl_sha256, 'kubeconfig_sha256': self.kubeconfig_sha256, 'context': self.context,
                 'target': target}
        shown = ['<kubeconfig>' if a == self.kubeconfig else a for a in cmd[1:]]
        priv = tempfile.mkdtemp(prefix='odys-exec-')  # 0700: the verified copies only this user can touch
        try:
            xp, kp = os.path.join(priv, 'kubectl'), os.path.join(priv, 'kubeconfig')
            for path, data, mode in ((xp, exe, 0o500), (kp, kc, 0o400)):
                fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
                with os.fdopen(fd, 'wb') as f:
                    f.write(data)
                os.chmod(path, mode)
            cmd = [xp] + [kp if a == self.kubeconfig else a for a in cmd[1:]]
            self._identity_check(xp, kp, op['namespace'])
            try:
                p = subprocess.run(cmd, capture_output=True, timeout=timeout_s + 5)
            except subprocess.TimeoutExpired:
                return {'ok': False, 'rc': None, 'timed_out': True, 'argv': shown, 'bound': bound}
            except OSError as e:
                return {'ok': False, 'rc': None, 'timed_out': False, 'argv': shown, 'error': type(e).__name__, 'bound': bound}
        finally:
            shutil.rmtree(priv, ignore_errors=True)
        return {'ok': p.returncode == 0, 'rc': p.returncode, 'timed_out': False, 'argv': shown, 'bound': bound,
                'stdout_sha256': common.sha256_obj(p.stdout.decode(errors='replace')),
                'stderr_tail': p.stderr.decode(errors='replace')[-300:]}


    def _ask(self, xp, kp, q):
        try:
            return subprocess.run([xp, '--context', self.context, '--kubeconfig', kp, '--request-timeout=10s'] + list(q),
                                  capture_output=True, timeout=15)
        except (OSError, subprocess.TimeoutExpired) as e:
            raise ExecutorRefused('the executor identity could not be checked (%s): nothing runs' % type(e).__name__,
                                  'EXECUTOR_IDENTITY')

    def _identity_check(self, xp, kp, namespace):
        """With the verified copies: the API server authenticates the token as the executor ServiceAccount (`auth whoami`),
        and each MUST_DENY question, and each MUST_DENY_IN_NAMESPACE question in `namespace`, is answered a plain `no`; anything
        else refuses the op."""
        p = self._ask(xp, kp, ('auth', 'whoami', '-o', 'json'))
        try:
            who = ((json.loads(p.stdout.decode(errors='replace')).get('status') or {}).get('userInfo') or {}).get('username') \
                if p.returncode == 0 else None
        except (ValueError, AttributeError):
            who = None
        if who != EXECUTOR_SUBJECT:
            raise ExecutorRefused('the API server authenticates the executor token as %r, not the executor ServiceAccount %s: '
                                  'nothing runs' % (who, EXECUTOR_SUBJECT), 'EXECUTOR_IDENTITY')
        for q in MUST_DENY + tuple(x + ('-n', namespace) for x in MUST_DENY_IN_NAMESPACE):
            p = self._ask(xp, kp, q)
            answer = p.stdout.decode(errors='replace').strip()
            if answer == 'yes':
                raise ExecutorRefused('the executor identity may `%s`: it has cluster-admin, secret-reading or namespace-wide '
                                      'rights, nothing runs' % ' '.join(q[2:]), 'EXECUTOR_IDENTITY')
            if (p.returncode, answer) != (1, 'no'):
                raise ExecutorRefused('the executor identity could not be checked (`%s` answered rc %s): nothing runs'
                                      % (' '.join(q[2:]), p.returncode), 'EXECUTOR_IDENTITY')


class ClusterView:
    """Read-only state the policy needs: namespace(ns) -> {exists, labels, deleting}; workload(ns, kind, name) ->
    {replicas, ready_replicas, rollout_in_progress, pod_requests {cpu, memory}}. Raises on read failure."""

    def namespace(self, ns):
        raise NotImplementedError

    def workload(self, ns, kind, name):
        raise NotImplementedError


class FakeClusterView(ClusterView):
    def __init__(self, namespaces=None, workloads=None):
        self.namespaces, self.workloads = namespaces or {}, workloads or {}

    def namespace(self, ns):
        return self.namespaces.get(ns, {'exists': False, 'labels': {}, 'deleting': False})

    def workload(self, ns, kind, name):
        w = self.workloads.get('%s/%s/%s' % (ns, kind, name))
        if w is None:
            raise LookupError('no such workload')
        return w


class KubectlClusterView(ClusterView):
    """Over common.Kubectl (read verbs only, explicit context)."""

    def __init__(self, kubectl):
        self.k = kubectl

    def namespace(self, ns):
        try:
            o = self.k.json('get', 'namespace', ns, '-o', 'json')
        except common.KubectlError as e:
            if 'NotFound' in str(e):
                return {'exists': False, 'labels': {}, 'deleting': False}
            raise
        md = o.get('metadata') or {}
        return {'exists': True, 'labels': md.get('labels') or {}, 'deleting': bool(md.get('deletionTimestamp'))}

    def workload(self, ns, kind, name):
        o = self.k.json('get', kind, name, '-n', ns, '-o', 'json')
        sp, st, md = o.get('spec') or {}, o.get('status') or {}, o.get('metadata') or {}
        rep = sp.get('replicas', 1)
        moving = (st.get('observedGeneration') or 0) < (md.get('generation') or 0) or (st.get('updatedReplicas') or 0) < rep \
            or (st.get('readyReplicas') or 0) < rep or bool(st.get('unavailableReplicas')) \
            or (kind == 'statefulset' and st.get('currentRevision') != st.get('updateRevision'))
        req = {'cpu': 0.0, 'memory': 0.0}
        for c in ((sp.get('template') or {}).get('spec') or {}).get('containers') or []:
            r = (c.get('resources') or {}).get('requests') or {}
            req['cpu'] += common.parse_quantity(r.get('cpu')) or 0
            req['memory'] += common.parse_quantity(r.get('memory')) or 0
        return {'replicas': rep, 'ready_replicas': st.get('readyReplicas') or 0, 'rollout_in_progress': moving,
                'pod_requests': req, 'annotations': md.get('annotations') or {}}
