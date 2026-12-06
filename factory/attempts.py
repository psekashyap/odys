"""Per-subject compile-attempt ledger (odys.factory.v2.attempt-ledger.v1), stdlib only (review M-8; D-STAT-3; assigned to Workstream A).

Every compile attempt for a subject, REFUSED ones included, is appended to an append-only, hash-chained JSONL file under an
exclusive flock, and MIRRORED to a separate append-only anchor log. The derived-acceptance compiler reads the subject's ledger,
records the prior attempts, the ledger head sha and the attempt count in acceptance.attempts (inside the scientific view), and
appends its own result. governance_problems / build_v2 / attach_executor and the driver (R6-8) verify a contract's attempts
against the ledger (verify_acceptance / verify_contract_attempts).

  subject   <world_profile content_sha256>.<family> (D-STAT-3): a new world_id with the same profile is the same subject.
  root      FIXED in code, relative to the default operator Factory store (the store every Factory CLI defaults to,
            ~/factory-store): <store>/qualify/attempts/ (NOT the SEED-LEDGER). There is no production root parameter; a test-only
            root (AttemptLedger(test_root=...)) is allowed and the tests use only that; it may not lie under the production
            qualify directory. Until 2026-11-13 the root was the retired ~/day9-ops/factory-v2/run/attempts (rule M). The legacy
            root is NEVER read or written; if it exists and holds anything, every production read and append refuses (LedgerError)
            so a ledger history is never silently forked: the operator must migrate or retire it explicitly. A production append
            also refuses when the store has no STORE.json marker (no ledger is created outside an initialized store).
  file      <root>/<subject>.jsonl, one canonical-JSON entry per line:
            {schema, subject, seq (1..), prev_sha256 (the previous entry's entry_sha256, or 64 zeros), at, digest (the acceptance
             digest), status, evidence_ids, derivation_id, entry_sha256 = sha256 of the entry without entry_sha256}.
  anchor    one append-only log for every subject (production: <store>/qualify/attempts-anchor.jsonl; a test root R uses
            R + '.anchor.jsonl'), one line per append: {schema, n (1..), prev_sha256, subject, seq, entry_sha256, anchor_sha256}.
            Written after the ledger line, under the same lock.
Every read verifies the subject's chain AND that its entries are exactly the anchor's entries for the subject (same count, same
entry shas, in order). A broken chain, a gap in seq, a rewritten line, a truncated or deleted ledger (the anchor holds more), or an
entry the anchor does not hold refuses the read (LedgerError): the ledger is evidence.

Residual (stated in r6): a same-user actor can delete or rewrite BOTH the ledger and the anchor, including removing trailing (or a
middle) attempt from both files with the chains recomputed; there is no root-level or off-host immutability on this host. The
anchor detects truncation or deletion of one file, not a consistent edit of both. FROZEN requires the production ledger
(contract_builder.governance_problems and the driver, R6-8).
"""
import fcntl
import json
import os
import re

from . import common

SCHEMA = common.schema('attempt-ledger')
ANCHOR_SCHEMA = common.schema('attempt-anchor')
SUBJECT_RE = re.compile(r'^[0-9a-f]{64}\.F[0-9]{2}$')
ZERO = '0' * 64
DEFAULT_STORE = os.path.join(os.path.expanduser('~'), 'factory-store')   # the Factory CLIs' default --store
_RUN = os.path.join(DEFAULT_STORE, 'qualify')
DEFAULT_ROOT = os.path.join(_RUN, 'attempts')
DEFAULT_ANCHOR = os.path.join(_RUN, 'attempts-anchor.jsonl')
LEGACY_ROOT = os.path.join(os.path.expanduser('~'), 'day9-ops', 'factory-v2', 'run', 'attempts')   # retired (rule M); never used


def _legacy_problem():
    if os.path.isdir(LEGACY_ROOT) and os.listdir(LEGACY_ROOT):
        return ('the retired legacy attempt ledger %s holds entries: the production ledger refuses until the operator migrates or '
                'retires it (a D-STAT-3 history is never silently forked)' % LEGACY_ROOT)
    return None


class LedgerError(ValueError):
    pass


def subject_id(world_profile_sha256, family):
    s = '%s.%s' % (world_profile_sha256, family)
    if not SUBJECT_RE.match(s or ''):
        raise LedgerError('subject %r is not <world_profile content_sha256>.<family>' % s)
    return s


class AttemptLedger:
    """root, anchor and production are read-only (re-review #4): production is DERIVED from the root on every access (the fixed
    production root and anchor, never a flag a caller sets)."""
    __slots__ = ('_AttemptLedger__root', '_AttemptLedger__anchor')

    def __init__(self, test_root=None):
        if test_root is None:
            self.__root, self.__anchor = DEFAULT_ROOT, DEFAULT_ANCHOR
        else:
            rp = os.path.realpath(test_root)
            if rp == os.path.realpath(_RUN) or rp.startswith(os.path.realpath(_RUN) + os.sep):
                raise LedgerError('a test root may not lie under the production run directory %s' % _RUN)
            self.__root, self.__anchor = test_root, test_root.rstrip(os.sep) + '.anchor.jsonl'

    root = property(lambda self: self.__root)
    anchor = property(lambda self: self.__anchor)
    lock = property(lambda self: self.__anchor + '.lock')

    @property
    def production(self):
        return (os.path.realpath(self.__root) == os.path.realpath(DEFAULT_ROOT) and
                os.path.realpath(self.__anchor) == os.path.realpath(DEFAULT_ANCHOR))

    def _path(self, subject):
        if not SUBJECT_RE.match(subject or ''):
            raise LedgerError('subject %r is not a valid id' % subject)
        return os.path.join(self.root, subject + '.jsonl')

    def _anchors(self):
        out = []
        if not os.path.exists(self.anchor):
            return out
        with open(self.anchor, 'rb') as f:
            for i, line in enumerate(f.read().splitlines(), 1):
                a = json.loads(line)
                if a.get('schema') != ANCHOR_SCHEMA or a.get('n') != i:
                    raise LedgerError('%s line %d: anchor schema / n mismatch' % (self.anchor, i))
                if a.get('prev_sha256') != (out[-1]['anchor_sha256'] if out else ZERO):
                    raise LedgerError('%s line %d: anchor chain broken' % (self.anchor, i))
                if not common.verify_stamp(a, key='anchor_sha256'):
                    raise LedgerError('%s line %d: anchor_sha256 does not match the line' % (self.anchor, i))
                out.append(a)
        return out

    def _read(self, path, subject, anchors):
        out = []
        if os.path.exists(path):
            with open(path, 'rb') as f:
                for i, line in enumerate(f.read().splitlines(), 1):
                    e = json.loads(line)
                    if e.get('schema') != SCHEMA or e.get('subject') != subject or e.get('seq') != i:
                        raise LedgerError('%s line %d: schema / subject / seq mismatch' % (path, i))
                    if e.get('prev_sha256') != (out[-1]['entry_sha256'] if out else ZERO):
                        raise LedgerError('%s line %d: hash chain broken' % (path, i))
                    if not common.verify_stamp(e, key='entry_sha256'):
                        raise LedgerError('%s line %d: entry_sha256 does not match the entry' % (path, i))
                    out.append(e)
        mine = [(a['seq'], a['entry_sha256']) for a in anchors if a['subject'] == subject]
        have = [(e['seq'], e['entry_sha256']) for e in out]
        if have != mine:
            raise LedgerError('%s: the ledger (%d entries) is not the anchor log\'s record of %s (%d entries): truncated, deleted, '
                              'rewritten or written without the anchor' % (path, len(have), subject, len(mine)))
        return out

    def _production_problem(self, writing=False):
        if not self.production:
            return None
        why = _legacy_problem()
        if why is None and writing and not os.path.isfile(os.path.join(DEFAULT_STORE, 'STORE.json')):
            why = 'the production ledger is created only inside an initialized Factory store (%s/STORE.json missing)' % DEFAULT_STORE
        return why

    def entries(self, subject):
        """Every recorded attempt of the subject, verified (chain, seq, stamps, and against the anchor log)."""
        why = self._production_problem()
        if why:
            raise LedgerError(why)
        return self._read(self._path(subject), subject, self._anchors())

    def append(self, subject, digest, status, evidence_ids, at, derivation_id=None):
        """Append one attempt and its anchor line under one exclusive flock (re-reading and verifying inside the lock)."""
        why = self._production_problem(writing=True)
        if why:
            raise LedgerError(why)
        os.makedirs(self.root, exist_ok=True)
        path = self._path(subject)
        with open(self.lock, 'a') as lk:
            fcntl.flock(lk, fcntl.LOCK_EX)
            try:
                anchors = self._anchors()
                prev = self._read(path, subject, anchors)
                e = {'schema': SCHEMA, 'subject': subject, 'seq': len(prev) + 1,
                     'prev_sha256': prev[-1]['entry_sha256'] if prev else ZERO, 'at': at, 'digest': digest, 'status': status,
                     'evidence_ids': sorted(evidence_ids or []), 'derivation_id': derivation_id}
                e = common.stamp(e, key='entry_sha256')
                with open(path, 'ab') as f:
                    f.write(common.canonical(e) + b'\n')
                    f.flush()
                    os.fsync(f.fileno())
                a = common.stamp({'schema': ANCHOR_SCHEMA, 'n': len(anchors) + 1,
                                  'prev_sha256': anchors[-1]['anchor_sha256'] if anchors else ZERO, 'subject': subject,
                                  'seq': e['seq'], 'entry_sha256': e['entry_sha256']}, key='anchor_sha256')
                with open(self.anchor, 'ab') as f:
                    f.write(common.canonical(a) + b'\n')
                    f.flush()
                    os.fsync(f.fileno())
                return e
            finally:
                fcntl.flock(lk, fcntl.LOCK_UN)


def prior_view(entries):
    """The acceptance.attempts.prior form of ledger entries."""
    return [{'digest': e['digest'], 'status': e['status'], 'evidence_ids': e['evidence_ids'], 'seq': e['seq'],
             'entry_sha256': e['entry_sha256']} for e in entries]


def head(entries):
    return entries[-1]['entry_sha256'] if entries else ZERO


def attempts_view(subject, entries, production):
    """acceptance.attempts for the next attempt after `entries` (inside the scientific view)."""
    return {'subject': subject, 'prior': prior_view(entries), 'prior_count': len(entries), 'this': len(entries) + 1,
            'ledger_head_sha256': head(entries), 'ledger': 'production' if production else 'test', 'governing': True,
            'rule': 'every attempt for a subject (REFUSED ones included) is recorded, anchored and counted; Gate-A segments are pooled, '
                    'never replaced; a qualification claim reports this count (r6 R6-7)'}


def contract_view(att):
    """The provenance.attempts summary a contract carries (scientific view)."""
    return {k: att.get(k) for k in ('subject', 'this', 'prior_count', 'ledger_head_sha256', 'ledger', 'governing')}


def _check(att, digest, ledger, subject, full_prior=True):
    why = []
    att = att or {}
    n = att.get('this')
    if not isinstance(n, int) or n < 1 or att.get('governing') is not True:
        return ['the acceptance attempts record is missing or not governing (compiled without the subject ledger)']
    try:
        ents = ledger.entries(subject)
    except LedgerError as e:
        return ['ledger: %s' % e]
    if att.get('subject') != subject:
        why.append('attempts.subject %r is not %r' % (att.get('subject'), subject))
    if att.get('prior_count') != n - 1 or att.get('ledger_head_sha256') != head(ents[:n - 1]):
        why.append('attempts.prior_count / ledger_head_sha256 differ from the ledger entries 1..%d' % (n - 1))
    if full_prior and prior_view(ents[:n - 1]) != att.get('prior'):
        why.append('attempts.prior differs from the ledger entries 1..%d' % (n - 1))
    if len(ents) < n or ents[n - 1]['digest'] != digest:
        why.append('the ledger does not record this acceptance as attempt %d' % n)
    if ledger.production != (att.get('ledger') == 'production'):
        why.append('attempts.ledger %r is not this ledger (%s)' % (att.get('ledger'), 'production' if ledger.production else 'test'))
    return why


def verify_acceptance(acc_rec, ledger, subject=None):
    """R6-8 / D-STAT-3: the acceptance's recorded attempts are exactly the ledger's entries before it (prior, count, head), and the
    ledger holds this attempt next. Returns problems ([] = consistent)."""
    att = (acc_rec or {}).get('attempts') or {}
    return _check(att, (acc_rec or {}).get('digest'), ledger, subject or att.get('subject'))


def verify_contract_attempts(contract, ledger):
    """The same check from a contract alone: provenance.attempts against the ledger, with the acceptance digest the contract pins
    (lifecycle.derivation.inputs.acceptance_digest)."""
    att = ((contract or {}).get('provenance') or {}).get('attempts') or {}
    dig = ((((contract or {}).get('lifecycle') or {}).get('derivation') or {}).get('inputs') or {}).get('acceptance_digest')
    return _check(att, dig, ledger, att.get('subject'), full_prior=False)
