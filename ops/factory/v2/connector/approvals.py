"""Approvals of HIGH remediation actions, bound to the decision hash and expiring with the action's TTL (stdlib only).

The decision hash names one proposed action: sha256 of the canonical {episode, incident, action (type and params), target}
of its brain-request (decision_hash). Approving one hash never authorizes another.

Layout under the approvals root (default <local home>/connector/approvals, ODYS_APPROVALS_DIR overrides), one directory per
decision hash, written once per round (O_EXCL, 0444; never rewritten):
  <hash>/REQUEST-0001.json   odys.remediation-approval-request.v1: what waits for approval, requested_at, expires_at
                             (= requested_at + the action's ttl_s from the policy);
  <hash>/DECISION-0001.json  odys.remediation-approval.v1: APPROVED or DENIED, by whom (approver_kind local_user = the OS user
                             who ran `governance.py approve|deny`, mission_control_session = the Mission Control session that
                             clicked, campaign_configuration = approve_high auto, with its `source`: --approve-high flag,
                             ODYS_APPROVE_HIGH env or policy file), the request it answers (request_sha256)
                             and expires_at = min(decided_at + ttl_s, the request's expires_at): an approval never outlives
                             the request it answers. decided_at lies inside the request window [requested_at, expires_at).
A round whose request expired undecided, or whose approval expired, may be followed by a new round (REQUEST-0002, ...).
An approval authorizes at most one execution: the connector journals the approval's sha256 when it executes, and check()
refuses an approval whose sha256 is in `used`. Mission Control's brain server writes the same DECISION records
(apps/odys-mission-control/internal/brainplane/approvals.go) with the same binding and TTL.
"""
import datetime
import hashlib
import json
import os
import pwd
import re

from .. import common, local_env
from . import policy as pol

REQUEST_SCHEMA = 'odys.remediation-approval-request.v1'
DECISION_SCHEMA = 'odys.remediation-approval.v1'
ROOT_ENV = 'ODYS_APPROVALS_DIR'
HASH_RE = re.compile(r'[0-9a-f]{64}')
VERDICTS = ('APPROVED', 'DENIED')
KINDS = ('local_user', 'mission_control_session', 'campaign_configuration')
CAMPAIGN = 'campaign configuration'
CAMPAIGN_NOTE = 'auto-approved by campaign configuration'
AUTO_SOURCES = (pol.SOURCE_FLAG, pol.SOURCE_ENV, pol.SOURCE_POLICY)   # where an approve_high auto came from
REASON_MAX = 500
_ROUND_RE = re.compile(r'(REQUEST|DECISION)-(\d{4})\.json')


class ApprovalRefused(RuntimeError):
    pass


def default_root(env=None):
    env = os.environ if env is None else env
    if env.get(ROOT_ENV):
        return os.path.abspath(env[ROOT_ENV])
    return os.path.join(local_env.home_paths(local_env.default_home(env))['connector'], 'approvals')


def decision_hash(req):
    """The identity of one proposed action (a brain-request.v1): episode, incident, action and target. issued_at, TTL, mode and
    principal are not part of it, so a re-assessment of the same proposal keeps its hash."""
    c = req.get('correlation') or {}
    return common.sha256_obj({'episode': c.get('experiment_id'), 'incident': c.get('incident_id'),
                              'action': {'type': req['action']['type'], 'params': req['action'].get('params', {})},
                              'target': req['target']})


def local_user():
    """The OS user running this process (the approver of a CLI approval)."""
    try:
        return pwd.getpwuid(os.getuid()).pw_name
    except KeyError:
        return 'uid-%d' % os.getuid()


def _iso(t):
    return datetime.datetime.fromtimestamp(int(t), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def _ts(s):
    return datetime.datetime.strptime(s, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=datetime.timezone.utc).timestamp()


class Approvals:
    def __init__(self, root):
        if not os.path.isabs(str(root)):
            raise ApprovalRefused('the approvals root must be an absolute path')
        self.root = root

    def _dir(self, h):
        if not HASH_RE.fullmatch(str(h)):
            raise ApprovalRefused('%r is not a decision hash (64 hex characters)' % (h,))
        return os.path.join(self.root, h)

    def _rounds(self, h):
        """{n: {'request': rec, 'request_sha256': sha, 'decision': rec|None, 'decision_sha256': sha|None}} of one hash."""
        d, out = self._dir(h), {}
        try:
            names = os.listdir(d)
        except FileNotFoundError:
            return out
        for name in sorted(names):
            m = _ROUND_RE.fullmatch(name)
            if not m:
                continue
            p = os.path.join(d, name)
            if os.path.islink(p) or not os.path.isfile(p):
                continue
            with open(p, 'rb') as f:
                raw = f.read(1 << 16)
            try:
                rec = json.loads(raw.decode('utf-8'))
            except ValueError:
                continue
            slot = out.setdefault(int(m.group(2)), {'request': None, 'decision': None})
            key = m.group(1).lower()
            slot[key], slot[key + '_sha256'] = rec, hashlib.sha256(raw).hexdigest()
        return {n: s for n, s in out.items() if s['request'] is not None}

    def _current(self, h):
        r = self._rounds(h)
        return (max(r), r[max(r)]) if r else (0, None)

    def _write(self, h, name, rec):
        d = self._dir(h)
        os.makedirs(d, mode=0o700, exist_ok=True)
        try:
            return common.write_once(os.path.join(d, name), rec)
        except FileExistsError:
            raise ApprovalRefused('%s/%s already exists: approvals are written once' % (h[:16], name))

    def request(self, h, proposal, ttl_s, now):
        """The approval request of `h`. A new round opens only when the last request expired undecided or its approval expired;
        a pending, approved or denied round is returned as it is (a denial stands for this proposal).
        proposal: {decision_id, episode, incident, action, target, tier, evidence_ref, summary}."""
        n, cur = self._current(h)
        if cur is not None:
            dec = cur['decision']
            if dec is None and now < _ts(cur['request']['expires_at']):
                return dict(cur['request'], round=n, new=False)
            if dec is not None and dec['verdict'] == 'DENIED':
                return dict(cur['request'], round=n, new=False, denied=True)
            if dec is not None and now < _ts(dec['expires_at']):
                return dict(cur['request'], round=n, new=False, approved=True)
        rec = {'schema': REQUEST_SCHEMA, 'decision_hash': h, 'round': n + 1, 'requested_at': _iso(now),
               'expires_at': _iso(now + ttl_s), 'ttl_s': ttl_s,
               **{k: proposal.get(k) for k in ('decision_id', 'episode', 'incident', 'action', 'target', 'tier', 'evidence_ref',
                                                'summary')}}
        self._write(h, 'REQUEST-%04d.json' % (n + 1), rec)
        return dict(rec, new=True)

    def decide(self, h, verdict, approver, approver_kind, now, reason=None, source=None):
        """Approve or deny the open request of `h` at `now`. Refused when nothing is pending for this hash, the round is already
        decided, or `now` is outside the request window [requested_at, expires_at) (before the request or after it expired).
        The decision expires at min(now + ttl_s, the request's expires_at)."""
        if verdict not in VERDICTS:
            raise ApprovalRefused('verdict must be APPROVED or DENIED')
        if approver_kind not in KINDS:
            raise ApprovalRefused('approver_kind must be one of %s' % list(KINDS))
        if not (isinstance(approver, str) and 0 < len(approver) <= 128 and all(31 < ord(c) < 127 for c in approver)):
            raise ApprovalRefused('the approver must be a printable name')
        if approver_kind == 'campaign_configuration' and approver != CAMPAIGN:
            raise ApprovalRefused('a campaign_configuration approval is recorded as %r' % CAMPAIGN)
        if (approver_kind == 'campaign_configuration') != (source is not None) or (source is not None and source not in AUTO_SOURCES):
            raise ApprovalRefused('a campaign_configuration approval records its source (one of %s), no other does'
                                  % list(AUTO_SOURCES))
        if reason is not None and (not isinstance(reason, str) or len(reason) > REASON_MAX or any(ord(c) < 32 for c in reason)):
            raise ApprovalRefused('the reason must be printable text of at most %d characters' % REASON_MAX)
        n, cur = self._current(h)
        if cur is None:
            raise ApprovalRefused('nothing is pending for decision hash %s' % h)
        if cur['decision'] is not None:
            raise ApprovalRefused('decision hash %s was already %s' % (h, cur['decision']['verdict']))
        req = cur['request']
        if now >= _ts(req['expires_at']):
            raise ApprovalRefused('the approval request for %s expired at %s' % (h, req['expires_at']))
        if int(now) < _ts(req['requested_at']):
            raise ApprovalRefused('a decision at %s precedes the request for %s (requested at %s)' % (_iso(now), h, req['requested_at']))
        rec = {'schema': DECISION_SCHEMA, 'decision_hash': h, 'round': n, 'verdict': verdict, 'approver': approver,
               'approver_kind': approver_kind, 'decided_at': _iso(now),
               'expires_at': _iso(min(now + req['ttl_s'], _ts(req['expires_at']))),
               'request_sha256': cur['request_sha256'], 'reason': reason if reason is not None else
               ('%s (source: %s)' % (CAMPAIGN_NOTE, source) if source else None)}
        if source:
            rec['source'] = source
        self._write(h, 'DECISION-%04d.json' % n, rec)
        return rec

    def approve(self, h, now, approver=None, approver_kind='local_user', reason=None):
        return self.decide(h, 'APPROVED', approver or local_user(), approver_kind, now, reason)

    def deny(self, h, now, approver=None, approver_kind='local_user', reason=None):
        return self.decide(h, 'DENIED', approver or local_user(), approver_kind, now, reason)

    def auto_approve(self, h, now, source):
        """approve_high auto: recorded as 'auto-approved by campaign configuration' with the decision hash and where the setting
        came from (`source`, one of AUTO_SOURCES). Governance never calls it in observe mode (the request alone is written)."""
        return self.decide(h, 'APPROVED', CAMPAIGN, 'campaign_configuration', now, source=source)

    def check(self, h, now, used=()):
        """(problems, evidence). [] when the current round of `h` holds an unexpired, unused APPROVED decision that answers that
        round's request. evidence = {kind, decision_hash, sha256, approver, approver_kind, expires_at}."""
        try:
            n, cur = self._current(h)
        except ApprovalRefused as e:
            return [str(e)], None
        if cur is None:
            return ['no approval was requested for decision hash %s' % h], None
        dec = cur['decision']
        if dec is None:
            return ['the approval for decision hash %s is pending' % h], None
        p = []
        if dec.get('schema') != DECISION_SCHEMA or dec.get('decision_hash') != h or dec.get('round') != n \
                or dec.get('request_sha256') != cur['request_sha256']:
            p.append('the approval record does not bind this decision hash and its request')
        if dec.get('verdict') != 'APPROVED':
            p.append('decision hash %s was DENIED by %s' % (h, dec.get('approver')))
        if dec.get('approver_kind') == 'campaign_configuration' and dec.get('source') not in AUTO_SOURCES:
            p.append('the auto-approval of %s does not record its source' % h)
        req = cur['request']
        try:
            decided, exp = _ts(dec['decided_at']), _ts(dec['expires_at'])
            opened, closes = _ts(req['requested_at']), _ts(req['expires_at'])
            if decided > now:
                p.append('the approval of %s is decided in the future (%s)' % (h, dec['decided_at']))
            if not opened <= decided < closes:
                p.append('the approval of %s was decided at %s, outside its request window [%s, %s)'
                         % (h, dec['decided_at'], req['requested_at'], req['expires_at']))
            if exp > min(decided + req['ttl_s'], closes):
                p.append('the approval of %s expires at %s, after its cap min(decided_at + ttl_s, the request expiry)'
                         % (h, dec['expires_at']))
            if now >= exp:
                p.append('the approval of %s expired at %s' % (h, dec['expires_at']))
        except (KeyError, TypeError, ValueError):
            p.append('the approval has no valid decided_at, expires_at or request window')
        if cur['decision_sha256'] in set(used):
            p.append('the approval of %s was already used by an execution (one approval, one execution)' % h)
        ev = {'kind': 'approval', 'decision_hash': h, 'sha256': cur['decision_sha256'], 'approver': dec.get('approver'),
              'approver_kind': dec.get('approver_kind'), 'expires_at': dec.get('expires_at'), 'source': dec.get('source')}
        return p, ev

    def pending(self, now):
        """Every open request (unexpired, undecided), oldest first."""
        out = []
        try:
            names = sorted(os.listdir(self.root))
        except FileNotFoundError:
            return out
        for h in names:
            if not HASH_RE.fullmatch(h):
                continue
            n, cur = self._current(h)
            if cur and cur['decision'] is None and now < _ts(cur['request']['expires_at']):
                out.append(dict(cur['request'], request_sha256=cur['request_sha256']))
        return sorted(out, key=lambda r: (r['requested_at'], r['decision_hash']))

    def history(self, h):
        return [dict(s, round=n) for n, s in sorted(self._rounds(h).items())]
