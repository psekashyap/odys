"""ODYS security lane: judge the servers' refusal counts against configured thresholds (warnings only).

The Brain and evaluator servers count every refusal of their existing authentication, authorization, origin and rate-limit
paths by fixed reason code in minute windows (--refusal-counts FILE, odys.refusal-counts.v1, internal/envelope/refusals.go).
Only the code, the window and the count exist there: never a token, a secret, an address or request content.

This module reads those files, raises a warning when a code reaches its configured threshold within one window, and, only when
asked (--escalation-dir), escalates each warning through the connector's existing notification-only escalate action
(connector/executor.py, ESC-<id>.json written once + NOTIFY.jsonl). The escalation id carries the server, the code and the
deduplication window, so one warning is escalated at most once per server, code and dedup_s, however many refusals or runs.

It never blocks an address, deletes anything, changes a credential, or runs any action other than escalate.
  python3 -I -B ops/factory/v2/refusal_watch.py check --counts FILE [--counts FILE ...] [--config FILE]
      [--escalation-dir DIR] [--json]
"""
import argparse
import datetime
import json
import os
import re
import stat
import sys

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2.connector import executor as ex  # noqa: E402
else:
    from .connector import executor as ex

COUNTS_SCHEMA = 'odys.refusal-counts.v1'
CONFIG_SCHEMA = 'odys.refusal-thresholds.v1'
WATCH_SCHEMA = 'odys.refusal-watch.v1'
CODES = ('unauthorized', 'forbidden', 'forbidden_origin', 'rate_limited')
# Refusals in one minute window from one server; overridden by --config.
DEFAULT_THRESHOLDS = {'unauthorized': 20, 'forbidden': 20, 'forbidden_origin': 10, 'rate_limited': 100}
DEFAULT_DEDUP_S = 3600
MAX_WINDOWS = 1440
MAX_BYTES = 1 << 20
SERVER_RE = re.compile(r'[a-z][a-z0-9-]{0,31}')
START_RE = re.compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ')


class RefusalWatchRefused(ValueError):
    pass


def _count(v):
    return isinstance(v, int) and not isinstance(v, bool)


def _read_json(path, what):
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0))
    except OSError as e:
        raise RefusalWatchRefused('%s %s: %s' % (what, path, e.strerror or e))
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise RefusalWatchRefused('%s %s: not a regular file' % (what, path))
        with os.fdopen(fd, 'rb', closefd=False) as f:
            data = f.read(MAX_BYTES + 1)
    finally:
        os.close(fd)
    if len(data) > MAX_BYTES:
        raise RefusalWatchRefused('%s %s: too large' % (what, path))
    try:
        return json.loads(data)
    except ValueError:
        raise RefusalWatchRefused('%s %s: not JSON' % (what, path))


def _epoch(start):
    if not isinstance(start, str) or not START_RE.fullmatch(start):
        raise RefusalWatchRefused('window start %r is not an RFC 3339 UTC second' % (start,))
    try:
        return int(datetime.datetime.strptime(start, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=datetime.timezone.utc).timestamp())
    except ValueError:
        raise RefusalWatchRefused('window start %r is not a date' % (start,))


def validate(snap):
    """The snapshot exactly as odys.refusal-counts.v1 states it, or RefusalWatchRefused."""
    if not isinstance(snap, dict) or set(snap) != {'schema', 'server', 'window_s', 'keep', 'codes', 'windows'}:
        raise RefusalWatchRefused('a refusal-count file has exactly schema, server, window_s, keep, codes and windows')
    if snap['schema'] != COUNTS_SCHEMA:
        raise RefusalWatchRefused('schema %r is not %s' % (snap['schema'], COUNTS_SCHEMA))
    if not isinstance(snap['server'], str) or not SERVER_RE.fullmatch(snap['server']):
        raise RefusalWatchRefused('server %r refused' % (snap['server'],))
    if not _count(snap['window_s']) or not 1 <= snap['window_s'] <= 86400:
        raise RefusalWatchRefused('window_s %r refused' % (snap['window_s'],))
    if not _count(snap['keep']) or not 1 <= snap['keep'] <= MAX_WINDOWS:
        raise RefusalWatchRefused('keep %r refused (1..%d)' % (snap['keep'], MAX_WINDOWS))
    if snap['codes'] != list(CODES):
        raise RefusalWatchRefused('codes are not exactly %s' % (', '.join(CODES),))
    wins = snap['windows']
    if not isinstance(wins, list) or len(wins) > snap['keep']:
        raise RefusalWatchRefused('windows: more than keep=%r windows' % (snap['keep'],))
    last = None
    for w in wins:
        if not isinstance(w, dict) or set(w) != {'start', 'counts'} or not isinstance(w['counts'], dict):
            raise RefusalWatchRefused('a window has exactly start and counts')
        t = _epoch(w['start'])
        if t % snap['window_s'] or (last is not None and t <= last):
            raise RefusalWatchRefused('window %s is not aligned or not after the one before' % w['start'])
        last = t
        for code, n in w['counts'].items():
            if code not in CODES or not _count(n) or n < 0:
                raise RefusalWatchRefused('count %r: %r refused' % (code, n))
    return snap


def load(path):
    snap = _read_json(path, 'refusal counts')
    try:
        return validate(snap)
    except RefusalWatchRefused as e:
        raise RefusalWatchRefused('refusal counts %s: %s' % (path, e))


def config(obj):
    """The thresholds config (None: the defaults), exactly odys.refusal-thresholds.v1, or RefusalWatchRefused."""
    if obj is None:
        return {'schema': CONFIG_SCHEMA, 'dedup_s': DEFAULT_DEDUP_S, 'thresholds': dict(DEFAULT_THRESHOLDS)}
    if not isinstance(obj, dict) or set(obj) != {'schema', 'dedup_s', 'thresholds'} or obj['schema'] != CONFIG_SCHEMA:
        raise RefusalWatchRefused('a thresholds config has exactly schema %s, dedup_s and thresholds' % CONFIG_SCHEMA)
    if not _count(obj['dedup_s']) or not 1 <= obj['dedup_s'] <= 7 * 86400:
        raise RefusalWatchRefused('dedup_s %r refused' % (obj['dedup_s'],))
    th = obj['thresholds']
    if not isinstance(th, dict) or any(c not in CODES or not _count(n) or n < 1 for c, n in th.items()):
        raise RefusalWatchRefused('thresholds map a fixed reason code (%s) to a count of at least 1' % ', '.join(CODES))
    return {'schema': CONFIG_SCHEMA, 'dedup_s': obj['dedup_s'], 'thresholds': dict(th)}


def assess(snapshots, cfg):
    """One warning per (server, window, code) whose count reached the code's threshold, oldest first."""
    warnings = []
    for snap in snapshots:
        if cfg['dedup_s'] < snap['window_s']:
            raise RefusalWatchRefused('dedup_s %d is shorter than the %d s count window' % (cfg['dedup_s'], snap['window_s']))
        for w in snap['windows']:
            for code in CODES:
                n, limit = w['counts'].get(code, 0), cfg['thresholds'].get(code)
                if limit is not None and n >= limit:
                    warnings.append({'server': snap['server'], 'code': code, 'window_start': w['start'],
                                     'window_s': snap['window_s'], 'count': n, 'threshold': limit})
    return warnings


class _NotifyOnly(ex.Executor):
    """The connector's escalate action and nothing else."""
    name = 'refusal-watch'

    def _run(self, op, timeout_s, grant=None, lifecycle_state=None, target=None):
        raise ex.ExecutorRefused('refusal-watch only escalates')


def escalate(warnings, escalation_dir, cfg):
    """Escalate each warning through the notification-only escalate action, once per server, code and dedup window."""
    executor, out = _NotifyOnly(escalation_dir), []
    for w in warnings:
        bucket = _epoch(w['window_start']) // cfg['dedup_s'] * cfg['dedup_s']
        decision_id = 'sec-refusals-%s-%s-%d-%d' % (w['server'], w['code'], cfg['dedup_s'], bucket)
        summary = '%s server: %d %s refusals in the %d s window from %s (threshold %d)' % (
            w['server'], w['count'], w['code'], w['window_s'], w['window_start'], w['threshold'])
        rec = executor.execute({'op': 'escalate', 'severity': 'ticket', 'summary': summary, 'target': dict(w)}, decision_id, 0)
        out.append({'escalation_id': decision_id, 'escalated': rec.get('note') != 'already escalated', **w})
    return out


def main(argv=None):
    ap = argparse.ArgumentParser(description='ODYS security lane: refusal counts against thresholds (warnings; escalate only)',
                                 allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    c = sub.add_parser('check', allow_abbrev=False)
    c.add_argument('--counts', action='append', required=True, help='a server refusal-count file (repeatable)')
    c.add_argument('--config', help='odys.refusal-thresholds.v1 (default: the built-in thresholds)')
    c.add_argument('--escalation-dir', help='escalate each warning here through the notification-only escalate action')
    c.add_argument('--json', action='store_true')
    a = ap.parse_args(argv)
    try:
        cfg = config(_read_json(a.config, 'thresholds config') if a.config else None)
        warnings = assess([load(p) for p in a.counts], cfg)
        escalations = escalate(warnings, a.escalation_dir, cfg) if a.escalation_dir else []
    except (RefusalWatchRefused, ex.ExecutorRefused) as e:
        print('refusal-watch: refused: %s' % e, file=sys.stderr)
        return 2
    doc = {'schema': WATCH_SCHEMA, 'dedup_s': cfg['dedup_s'], 'thresholds': cfg['thresholds'], 'warnings': warnings,
           'escalations': escalations}
    if a.json:
        print(json.dumps(doc, indent=1, sort_keys=True))
    else:
        for w in warnings:
            print('WARNING %(server)s %(code)s: %(count)d refusals in %(window_s)d s from %(window_start)s '
                  '(threshold %(threshold)d)' % w)
        for e in escalations:
            print('%s %s' % ('ESCALATED' if e['escalated'] else 'already escalated', e['escalation_id']))
        if not warnings:
            print('no refusal count reached its threshold')
    return 0


if __name__ == '__main__':
    sys.exit(main())
