"""Persistent Qualification Registry (odys.factory.v2.qualification.v1).

Subjects are a family (`F01`..`F09`) or a compound class (`compound:<sequential|simultaneous|overlapping>:F0a+F0b[+...]`; two
qualified faults never qualify their combination, so a compound is its own subject). A scope is an id (for example a world
profile id@version). Every file is written once (O_EXCL, 0444) under <store>/registry/:
  attempts/       one record per attempt: (subject, campaign, n) with its seed. At most MAX_ATTEMPTS = 3 per subject per campaign;
                  each attempt needs a fresh seed (never used by any earlier attempt; with a ledger, CLAIMED and not yet consumed
                  or retired). A subject already QUALIFIED for the scope (and not invalidated) takes no new attempt.
  results/        one result per attempt: QUALIFIED / INVALID / BLOCKED / CANNOT_MEET with evidence refs. QUALIFIED needs the
                  full evidence: episode record sha256, independent review path+sha256 (re-hashed; first line
                  `VERDICT: NO BLOCKER`), contract id+sha256, executor release + binary sha256, environment sha256, world profile
                  id+version, runtime image, the actuator identity of every family in the subject, and (when remediation_mode is
                  true) the remediation catalogue digest; with a ledger the seed must be CONSUMED.
  invalidations/  one record per invalidated QUALIFIED result, written by apply_impact.
The recorded identity of a QUALIFIED result is {executor_binary_sha256, contract_sha256, runtime_image, family_actuator{F: sha},
remediation_catalogue_digest (only when remediation was in the run)}. impact(change) returns exactly the QUALIFIED results whose
identity includes a changed component with the changed (old) value, so unrelated changes never trigger requalification.
F03 hook (rules/f03_c4v2.py, F03-C4-V2): once <store>/registry/f03-c4v2/ holds a permanent re-block (any V2 C4 FAIL, or the pooled
calibration tripwire), every attempt on a subject containing F03 is refused, and an F03 QUALIFIED result needs that ledger's C4
PASS row for its seed. With an empty ledger the hook only adds the QUALIFIED requirement.
"""
import fcntl
import json
import os
import re

from . import common

SCHEMA = common.schema('qualification')
STATUSES = ('QUALIFIED', 'INVALID', 'BLOCKED', 'CANNOT_MEET')
MAX_ATTEMPTS = 3
COMPONENTS = ('executor_binary_sha256', 'remediation_catalogue_digest', 'contract_sha256', 'family_actuator', 'runtime_image')
FAMILY_RE = re.compile(r'^F0[1-9]$')
COMPOUND_RE = re.compile(r'^compound:(sequential|simultaneous|overlapping):(F0[1-9](?:\+F0[1-9])+)$')
SCOPE_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._@-]{0,94}$')
REVIEW_FIRST_LINE = 'VERDICT: NO BLOCKER'


class RegistryRefused(RuntimeError):
    pass


def families_of(subject):
    if FAMILY_RE.match(subject or ''):
        return [subject]
    m = COMPOUND_RE.match(subject or '')
    if not m:
        raise RegistryRefused('subject %r is neither a family F0n nor compound:<kind>:F0a+F0b' % subject)
    return m.group(2).split('+')


def _slug(*parts):
    raw = '|'.join(str(p) for p in parts)
    return re.sub(r'[^A-Za-z0-9._-]', '_', '__'.join(str(p) for p in parts))[:120] + '-' + common.sha256_obj(raw)[:10]


def identity(subject, evidence):
    idt = {'executor_binary_sha256': (evidence.get('executor') or {}).get('binary_sha256'),
           'contract_sha256': (evidence.get('contract') or {}).get('sha256'),
           'runtime_image': evidence.get('runtime_image'),
           'family_actuator': {f: (evidence.get('family_actuator') or {}).get(f) for f in families_of(subject)}}
    if evidence.get('remediation_mode'):
        idt['remediation_catalogue_digest'] = evidence.get('remediation_catalogue_digest')
    return idt


def _hex64(x):
    return isinstance(x, str) and re.match(r'^(sha256:)?[0-9a-f]{64}$', x) is not None


def evidence_problems(subject, ev):
    p = []
    if not _hex64(ev.get('episode_record_sha256')):
        p.append('episode_record_sha256')
    rv = ev.get('review') or {}
    if not (rv.get('path') and os.path.isfile(rv['path'])):
        p.append('review file missing')
    elif common.sha256_file(rv['path']) != rv.get('sha256'):
        p.append('review does not re-hash')
    elif common.read_text(rv['path']).split('\n', 1)[0].rstrip('\r') != REVIEW_FIRST_LINE:
        p.append('review first line is not %r' % REVIEW_FIRST_LINE)
    if not ((ev.get('contract') or {}).get('id') and _hex64((ev.get('contract') or {}).get('sha256'))):
        p.append('contract id/sha256')
    if not ((ev.get('executor') or {}).get('release') and _hex64((ev.get('executor') or {}).get('binary_sha256'))):
        p.append('executor release/binary_sha256')
    if not _hex64(ev.get('environment_sha256')):
        p.append('environment_sha256')
    wp = ev.get('world_profile') or {}
    if not (wp.get('id') and wp.get('version') is not None):
        p.append('world_profile id/version')
    if not ev.get('runtime_image'):
        p.append('runtime_image')
    for f in families_of(subject):
        if not _hex64((ev.get('family_actuator') or {}).get(f)):
            p.append('family_actuator.%s' % f)
    if not isinstance(ev.get('remediation_mode'), bool):
        p.append('remediation_mode')
    elif ev['remediation_mode'] and not _hex64(ev.get('remediation_catalogue_digest')):
        p.append('remediation_catalogue_digest (remediation_mode true)')
    return ['QUALIFIED evidence incomplete: ' + x for x in p]


class Registry:
    def __init__(self, store):
        self.store = store
        self.root = os.path.join(store, 'registry')
        self.dirs = {k: os.path.join(self.root, k) for k in ('attempts', 'results', 'invalidations')}

    def _lock(self):
        for d in self.dirs.values():
            os.makedirs(d, exist_ok=True)
        fd = os.open(os.path.join(self.root, 'REGISTRY.lock'), os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        return fd

    def _unlock(self, fd):
        fcntl.flock(fd, fcntl.LOCK_UN)
        os.close(fd)

    def _all(self, kind):
        d = self.dirs[kind]
        out = []
        for n in sorted(os.listdir(d)) if os.path.isdir(d) else ():
            if n.endswith('.json'):
                r = common.read_json(os.path.join(d, n))
                if not common.verify_stamp(r):
                    raise RegistryRefused('%s/%s does not verify (edited)' % (kind, n))
                out.append(dict(r, _path=os.path.join(d, n)))
        return out

    def _write(self, kind, name, rec):
        path = os.path.join(self.dirs[kind], name + '.json')
        try:
            common.write_once(path, rec)
        except FileExistsError:
            raise RegistryRefused('%s exists (write once)' % path)
        return path

    # -- queries
    def attempts(self, subject=None, campaign=None):
        return [a for a in self._all('attempts') if (subject is None or a['subject'] == subject)
                and (campaign is None or a['campaign'] == campaign)]

    def results(self, subject=None, scope=None):
        return [r for r in self._all('results') if (subject is None or r['subject'] == subject)
                and (scope is None or r['scope'] == scope)]

    def invalidated(self):
        return {i['result_sha256']: i for i in self._all('invalidations')}

    def status(self, subject, scope):
        rs = sorted(self.results(subject, scope), key=lambda r: (r['recorded_at'], r['attempt_seq']))
        if not rs:
            return {'subject': subject, 'scope': scope, 'status': 'NONE'}
        inv = self.invalidated()
        q = [r for r in rs if r['status'] == 'QUALIFIED' and r['content_sha256'] not in inv]
        last = q[-1] if q else rs[-1]
        st = last['status']
        if st == 'QUALIFIED' and last['content_sha256'] in inv:
            st = 'INVALIDATED'
        return {'subject': subject, 'scope': scope, 'status': st, 'result': last['_path'], 'result_sha256': last['content_sha256']}

    # -- writes
    def _held_refusal(self, subject, status=None, seed=None):
        from .rules import f03_c4v2
        return f03_c4v2.registry_refusal(self.store, families_of(subject), status=status, seed=seed)

    def begin_attempt(self, subject, scope, campaign, seed, ledger=None):
        families_of(subject)
        why = self._held_refusal(subject)
        if why:
            raise RegistryRefused(why)
        if not SCOPE_RE.match(str(scope)) or not SCOPE_RE.match(str(campaign)):
            raise RegistryRefused('scope/campaign id invalid')
        if not isinstance(seed, int) or isinstance(seed, bool):
            raise RegistryRefused('seed %r' % (seed,))
        fd = self._lock()
        try:
            if self.status(subject, scope)['status'] == 'QUALIFIED':
                raise RegistryRefused('%s is QUALIFIED for %s; only an impact invalidation reopens it' % (subject, scope))
            prior = self.attempts(subject, campaign)
            if len(prior) >= MAX_ATTEMPTS:
                raise RegistryRefused('%s has used %d/%d attempts in campaign %s: record CANNOT_MEET' % (
                    subject, len(prior), MAX_ATTEMPTS, campaign))
            used = {a['seed']: a for a in self.attempts()}
            if seed in used:
                raise RegistryRefused('seed %d was already used by attempt %s/%s/%d (each attempt needs a fresh seed)' % (
                    seed, used[seed]['subject'], used[seed]['campaign'], used[seed]['attempt']))
            if ledger is not None:
                st = ledger.states().get(seed)
                if not st or st['state'] != 'CLAIMED':
                    raise RegistryRefused('seed %d is %s in the seed ledger (needs CLAIMED, unconsumed)' % (
                        seed, st['state'] if st else 'not claimed'))
            n = len(prior) + 1
            rec = common.stamp({'schema': SCHEMA, 'kind': 'ATTEMPT', 'subject': subject, 'scope': scope, 'campaign': campaign,
                                'attempt': n, 'seed': seed, 'started_at': common.utcnow()})
            rec['_path'] = self._write('attempts', _slug(subject, campaign, 'a%d' % n), rec)
            return rec
        finally:
            self._unlock(fd)

    def record_result(self, subject, campaign, attempt, status, evidence=None, reason=None, ledger=None):
        if status not in STATUSES:
            raise RegistryRefused('status %r not in %s' % (status, STATUSES))
        evidence = evidence or {}
        fd = self._lock()
        try:
            at = next((a for a in self.attempts(subject, campaign) if a['attempt'] == attempt), None)
            if at is None:
                raise RegistryRefused('no attempt %s/%s/%s' % (subject, campaign, attempt))
            if status == 'QUALIFIED':
                why = evidence_problems(subject, evidence)
                held = self._held_refusal(subject, status, at['seed'])
                if held:
                    why.append(held)
                if ledger is not None:
                    st = ledger.states().get(at['seed'])
                    if not st or st['state'] != 'CONSUMED':
                        why.append('seed %d is not CONSUMED in the seed ledger' % at['seed'])
                if why:
                    raise RegistryRefused('; '.join(why))
            elif not reason:
                raise RegistryRefused('%s needs a reason' % status)
            rec = {'schema': SCHEMA, 'kind': 'RESULT', 'subject': subject, 'scope': at['scope'], 'campaign': campaign,
                   'attempt': attempt, 'attempt_seq': attempt, 'attempt_sha256': at['content_sha256'], 'seed': at['seed'],
                   'status': status, 'reason': reason, 'evidence': evidence, 'recorded_at': common.utcnow(),
                   'identity': identity(subject, evidence) if status == 'QUALIFIED' else None}
            rec = common.stamp(rec)
            rec['_path'] = self._write('results', _slug(subject, at['scope'], campaign, 'a%d' % attempt), rec)
            return rec
        finally:
            self._unlock(fd)

    def impact(self, change):
        """change: {component: old value | [old values] | '*'}; family_actuator: {F0n: old | [olds] | '*'}.
        Returns [{result, result_sha256, subject, scope, reasons}] for every live QUALIFIED result the change invalidates."""
        bad = set(change) - set(COMPONENTS)
        if bad:
            raise RegistryRefused('unknown change component(s) %s (known: %s)' % (sorted(bad), COMPONENTS))

        def hit(spec, value):
            if value is None:
                return False
            vals = spec if isinstance(spec, (list, tuple, set)) else [spec]
            return '*' in vals or value in vals
        inv = self.invalidated()
        out = []
        for r in self.results():
            if r['status'] != 'QUALIFIED' or r['content_sha256'] in inv:
                continue
            idt, why = r['identity'], []
            for comp, spec in change.items():
                if comp == 'family_actuator':
                    if not isinstance(spec, dict):
                        raise RegistryRefused('family_actuator change must map family -> old sha')
                    why += ['family_actuator.%s' % f for f, s in spec.items() if hit(s, (idt.get('family_actuator') or {}).get(f))]
                elif comp in idt and hit(spec, idt[comp]):
                    why.append(comp)
            if why:
                out.append({'result': r['_path'], 'result_sha256': r['content_sha256'], 'subject': r['subject'],
                            'scope': r['scope'], 'reasons': why})
        return out

    def apply_impact(self, change, reason):
        if not reason:
            raise RegistryRefused('an invalidation needs a reason')
        fd = self._lock()
        try:
            hits = self.impact(change)
            csha = common.sha256_obj(change)
            for h in hits:
                rec = common.stamp({'schema': SCHEMA, 'kind': 'INVALIDATION', 'result_sha256': h['result_sha256'],
                                    'subject': h['subject'], 'scope': h['scope'], 'components': h['reasons'],
                                    'change': change, 'change_sha256': csha, 'reason': reason, 'at': common.utcnow()})
                h['invalidation'] = self._write('invalidations', h['result_sha256'], rec)
            return hits
        finally:
            self._unlock(fd)
