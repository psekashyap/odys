"""ODYS cost and capacity lane: an ESTIMATED resource cost of the local environment (odys up, odys run), never a bill.

Four things are kept apart:
  configured_caps  what the local session record bounds the cluster to (odys up: CPUs, memory, pods, session hours)
  observed_usage   what was observed: only the run time of a running, ODYS-owned cluster (issued_at to now, never past the
                   session end). CPU and memory use are NOT observed here.
  estimated_cost   only when the operator gives unit rates (odys.cost-rates.v1) and the caps exist: caps x hours x rates,
                   an upper bound at the configured caps, not usage and not a bill
  missing_inputs   what an estimate would need and is not there (no rate is taken as zero)
A warning is raised only when the estimate for the whole session at its caps reaches the operator's warn_at. Nothing here
reads a cluster, a cloud account or a billing system, and nothing is changed or stopped.
"""
import calendar
import json
import os
import re
import stat
import time

RATES_SCHEMA = 'odys.cost-rates.v1'
SCHEMA = 'odys.cost-estimate.v1'
RATE_KEYS = ('per_cpu_hour', 'per_gib_hour')
MAX_BYTES = 64 << 10
BASIS = ('configured caps x hours x the operator unit rates: an upper bound at the caps, not observed usage and not a bill')


class CostRefused(ValueError):
    pass


def iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


def _epoch(s):
    try:
        return calendar.timegm(time.strptime(str(s), '%Y-%m-%dT%H:%M:%SZ'))
    except ValueError:
        return None


def _num(v, lo_exclusive=False):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and (v > 0 if lo_exclusive else v >= 0) and v < 1e9


def rates(obj):
    """The operator unit rates exactly as odys.cost-rates.v1 states them (a rate may be null: not given), or CostRefused."""
    if not isinstance(obj, dict) or set(obj) != {'schema', 'currency', 'per_cpu_hour', 'per_gib_hour', 'warn_at'} \
            or obj['schema'] != RATES_SCHEMA:
        raise CostRefused('unit rates are exactly {schema: %s, currency, per_cpu_hour, per_gib_hour, warn_at}' % RATES_SCHEMA)
    if not re.fullmatch(r'[A-Z]{3}', str(obj['currency'])):
        raise CostRefused('currency is a three-letter code')
    for k in RATE_KEYS:
        if obj[k] is not None and not _num(obj[k]):
            raise CostRefused('%s is a number of at least 0, or null when not given' % k)
    if obj['warn_at'] is not None and not _num(obj['warn_at'], lo_exclusive=True):
        raise CostRefused('warn_at is a positive number, or null')
    return dict(obj)


def load_rates(path):
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0))
    except OSError as e:
        raise CostRefused('unit rates %s: %s' % (path, e.strerror or e))
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise CostRefused('unit rates %s: not a regular file' % path)
        data = os.read(fd, MAX_BYTES + 1)
    finally:
        os.close(fd)
    if len(data) > MAX_BYTES:
        raise CostRefused('unit rates %s: too large' % path)
    try:
        return rates(json.loads(data))
    except ValueError as e:
        raise CostRefused('unit rates %s: %s' % (path, e))


def assess(local_status, unit_rates, now):
    """The four parts from `odys status --clusters` (local_env.status) and the operator unit rates (None: not given)."""
    lim, ses = local_status.get('limits'), local_status.get('session') or {}
    state = (local_status.get('cluster') or {}).get('state')
    t0, t1 = _epoch(ses.get('issued_at')), _epoch(ses.get('expires_at'))
    caps = None
    if isinstance(lim, dict) and t0 is not None and t1 is not None and t1 > t0:
        caps = {'cpus': lim.get('cpus'), 'memory_gib': lim.get('memory_gib'), 'max_pods': lim.get('max_pods'),
                'session_hours': round((t1 - t0) / 3600.0, 4)}
    run = round((min(now, t1) - t0) / 3600.0, 4) if state == 'MANAGED' and caps and now >= t0 else None
    out = {'schema': SCHEMA, 'configured_caps': caps,
           'observed_usage': {'cluster_state': state, 'run_hours': run, 'cpu': 'NOT_OBSERVED', 'memory': 'NOT_OBSERVED'},
           'estimated_cost': None, 'missing_inputs': [], 'warnings': []}
    if caps is None or not _num(caps['cpus']) or not _num(caps['memory_gib']):
        out['missing_inputs'].append('the configured caps of a local session (odys up)')
    if unit_rates is None:
        out['missing_inputs'].append('operator unit rates (--cost-rates FILE, %s)' % RATES_SCHEMA)
    else:
        out['missing_inputs'] += [k for k in RATE_KEYS if unit_rates[k] is None]
    if out['missing_inputs']:
        return out
    per_hour = caps['cpus'] * unit_rates['per_cpu_hour'] + caps['memory_gib'] * unit_rates['per_gib_hour']
    whole = round(per_hour * caps['session_hours'], 4)
    out['estimated_cost'] = {'currency': unit_rates['currency'], 'basis': BASIS, 'per_hour_at_caps': round(per_hour, 4),
                             'so_far': None if run is None else round(per_hour * run, 4), 'session_at_caps': whole}
    if unit_rates['warn_at'] is not None and whole >= unit_rates['warn_at']:
        out['warnings'].append('the session at its caps is estimated at %.2f %s, at or above warn_at %.2f %s (an estimate, not a bill)'
                               % (whole, unit_rates['currency'], unit_rates['warn_at'], unit_rates['currency']))
    return out
