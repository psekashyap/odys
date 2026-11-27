"""f04_lock_evidence.py: the acceptance rule for REAL PostgreSQL lock-wait evidence of an F04 episode (lane f04; UNSIGNED PROPOSAL).

  f04_lock_evidence.py <evidence.json>      -> JSON verdict; exit 0 ESTABLISHED, 4 NOT_ESTABLISHED / REFUSED, 1 error

A new, STRICTER acceptance condition (label EVIDENCE): it can only withhold an F04 effect that Q01 v2 would otherwise accept; it
never establishes one and never changes a Q01 threshold. It is not wired into any live path (F04 stays BLOCKED, REPORT.md).

Evidence document (schema f04-lock-evidence.v1), recorded during the stage by the read-only samplers below (the actuator's own
pool, as GateALockScope does; no lock is taken, nothing is written):
  {"schema": "f04-lock-evidence.v1",
   "effect_window": [start_unix, end_unix],          # Q01's effect window (applied + 15 s .. cleared)
   "samples": [{"at": unix, "holders": [pid, ...],   # HOLDER_SQL
                "waiters": [{"pid": int, "wait_event_type": str, "wait_event": str, "query": str, "blocked_by": [pid, ...]}]}],  # WAITER_SQL
   "target_updates": {"exercised": int, "waited": int},   # the target slot's update/d<N> passive counters over the effect window
                                                           # (intervention Registry.Observe: exercised, and waited >= 250 ms)
   "drain_bound_s": float | null}                    # Q01-RECOVERY-WINDOW http_drain_bound_s; null = beyond the last finite bucket

Rules (all required; ids in the verdict):
  E1 HOLDER        every in-window sample shows exactly one actuator marker session (advisory class 4242 granted; the holder).
  E2 LOCK_WAIT     at least MIN_LOCK_SAMPLES in-window samples, and at least MIN_LOCK_FRACTION of them, show >= 1 backend with
                   wait_event_type 'Lock' (wait_event in LOCK_EVENTS) running the contention-row UPDATE and blocked by the holder
                   (pg_blocking_pids contains a holder pid). No such waiter: the effect is NOT_ESTABLISHED (no real lock wait).
  E3 NOT_SYNTHETIC the target's updates waited (>= 250 ms) only while real lock waiters existed: target_updates.waited > 0 with E2
                   failing is REFUSED as a synthetic timeout (a client deadline, injected latency or a slow database is not lock
                   contention); waits counted with no in-window sample at all are refused the same way.
  E4 TARGET_OWN    target_updates.exercised > 0 and waited > 0: the target slot itself waited on the lock. Not exercised: a target
                   whose traffic vanished upstream shows an op-rate collapse without a lock wait of its own (cascade-only), REFUSED;
                   exercised but never waited: NOT_ESTABLISHED.
  E5 DRAIN         drain_bound_s finite and <= DRAIN_MAX_S (5 s, the robust bound at the 20 s offset); null (unbounded) or 10 s
                   is REFUSED.

FACTORY-V2 F04 CANDIDATE (schema f04-lock-evidence.v2; NOT ADOPTED, refuse-only like v1): the same document for a world whose
contention-row UPDATE runs under the world-side lock_timeout (arena config datastores[*].lock_timeout_ms = Tl; datastore
backend UpdateContentionRow, SQLSTATE 55P03 -> a counted datastore error). v2 adds, and E1-E5 stay exactly as above:
  "lock_timeout_ms": int                              # the target world's declared Tl (from its sealed arena-node config)
  waiters[*]."waiting_s": float                       # WAITER_SQL_V2: seconds the waiting statement has run when sampled
  target_updates."timed_out": int                     # the target slot's update ops with outcome "timeout" over the window
                                                      # (datastore_ops_total{op="update",outcome="timeout"} increase)
  E0 DECLARED      Tl in (LOCK_WAIT_THRESHOLD_MS, CALLER_TIMEOUT_MS): above the actuator's 250 ms waited threshold (otherwise
                   E4 can never see a wait) and below the 1 s caller timeout (otherwise callers time out first, orphaning the
                   callee's pooled connection). Outside: REFUSED (the run did not use an admissible bound).
  E6 BOUNDED-WAIT  every qualifying waiter (E2's predicate) has waiting_s <= Tl + WAIT_SLACK_S. A longer wait means the bound
                   was not in force (an unbounded world, or a different build): REFUSED.
  E7 TIMEOUT       target_updates.timed_out > 0 and <= waited: each lock timeout is an update that really waited >= 250 ms.
                   timed_out > waited is REFUSED (a timeout without a lock wait is a client deadline, not lock contention);
                   timed_out == 0 is NOT_ESTABLISHED (the bound never fired on the target).
Note (not a rule): with the lock held for the whole window, the expected fraction of samples showing a qualifying waiter is
1 - exp(-A x Tl), A = the locked datastore's total contention-UPDATE attempt rate, so E2's 0.5 fraction needs A >= ln 2 / Tl
(1.39/s at Tl = 0.5 s); a sparser world is NOT_ESTABLISHED by E2, never ESTABLISHED by default.
"""
import json, re, sys

SCHEMA = 'f04-lock-evidence.v1'
SCHEMA_V2 = 'f04-lock-evidence.v2'          # FACTORY-V2 F04 candidate (timeout-ON world); not adopted
LOCK_WAIT_THRESHOLD_MS = 250                # intervention.LockWaitThreshold
CALLER_TIMEOUT_MS = 1000                    # worldgen edge TimeoutMs
WAIT_SLACK_S = 0.25                         # sampling / round-trip slack over Tl
MIN_LOCK_SAMPLES = 3
MIN_LOCK_FRACTION = 0.5
LOCK_EVENTS = ('transactionid', 'tuple')   # a row-lock waiter waits on the holder's xid, later waiters on the tuple lock
DRAIN_MAX_S = 5.0
UPDATE_RE = re.compile(r'^\s*UPDATE\s+arena_events\s+SET\s+payload\s*=\s*payload\s+WHERE\s+id\s*=\s*\$1\s*$', re.I)

# Pre-registered read-only samplers (PostgreSQL >= 9.6; the same marker predicate as datastore.GateALockScope / ReleaseRowLockHold).
HOLDER_SQL = ("SELECT DISTINCT pid FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 2 AND classid::bigint = 4242 "
              "AND database = (SELECT oid FROM pg_database WHERE datname = current_database())")
WAITER_SQL = ("SELECT pid, wait_event_type, wait_event, query, pg_blocking_pids(pid) AS blocked_by FROM pg_stat_activity "
              "WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()")
WAITER_SQL_V2 = ("SELECT pid, wait_event_type, wait_event, query, pg_blocking_pids(pid) AS blocked_by, "
                 "EXTRACT(EPOCH FROM clock_timestamp() - query_start)::float8 AS waiting_s FROM pg_stat_activity "
                 "WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()")


def qualifying(w, holders):
    """E2's predicate: a contention-row UPDATE waiting on a row Lock held by the marker holder."""
    return (w.get('wait_event_type') == 'Lock' and w.get('wait_event') in LOCK_EVENTS and bool(UPDATE_RE.match(w.get('query') or ''))
            and bool(holders & set(w.get('blocked_by') or [])))


def evaluate(doc):
    v2 = doc.get('schema') == SCHEMA_V2
    if doc.get('schema') != SCHEMA and not v2:
        raise ValueError('not an %s or %s document' % (SCHEMA, SCHEMA_V2))
    a, b = doc['effect_window']
    if not b > a:
        raise ValueError('empty effect window')
    rows = []

    def add(rid, ok, detail, status_fail='REFUSED'):
        rows.append({'id': rid, 'status': 'PASS' if ok else status_fail, 'detail': detail})
    ins = [s for s in doc.get('samples') or [] if a <= s['at'] <= b]
    holders_ok = bool(ins) and all(len(set(s.get('holders') or [])) == 1 for s in ins)
    add('E1-HOLDER', holders_ok, '%d in-window samples; %d with exactly one marker holder' % (
        len(ins), sum(1 for s in ins if len(set(s.get('holders') or [])) == 1)))
    lock = 0
    for s in ins:
        hp = set(s.get('holders') or [])
        if any(qualifying(w, hp) for w in s.get('waiters') or []):
            lock += 1
    frac = lock / len(ins) if ins else 0.0
    lock_ok = holders_ok and lock >= MIN_LOCK_SAMPLES and frac >= MIN_LOCK_FRACTION
    add('E2-LOCK-WAIT', lock_ok, '%d of %d in-window samples show a contention-row UPDATE waiting on a Lock held by the holder '
        '(need >= %d and >= %.0f %%)' % (lock, len(ins), MIN_LOCK_SAMPLES, 100 * MIN_LOCK_FRACTION), status_fail='NOT_ESTABLISHED')
    tu = doc.get('target_updates') or {}
    ex, waited = int(tu.get('exercised') or 0), int(tu.get('waited') or 0)
    synthetic = waited > 0 and not lock_ok
    add('E3-NOT-SYNTHETIC', not synthetic, ('the target slot counted %d waited updates without real lock waiters behind the holder: '
        'a synthetic timeout or a slow database, not lock contention' % waited) if synthetic else 'waits coincide with real lock waiters')
    add('E4-TARGET-OWN', ex > 0 and waited > 0, 'target slot updates exercised %d, waited %d in the effect window%s' % (
        ex, waited, ' (not exercised: cascade-only)' if ex == 0 else ''), status_fail='REFUSED' if ex == 0 else 'NOT_ESTABLISHED')
    d = doc.get('drain_bound_s')
    add('E5-DRAIN', isinstance(d, (int, float)) and d <= DRAIN_MAX_S, 'drain bound %s s against <= %g s (null: beyond the last finite '
        'bucket)' % (d, DRAIN_MAX_S))
    if v2:
        tl = doc.get('lock_timeout_ms')
        tl_ok = isinstance(tl, int) and not isinstance(tl, bool) and LOCK_WAIT_THRESHOLD_MS < tl < CALLER_TIMEOUT_MS
        rows.insert(0, {'id': 'E0-DECLARED', 'status': 'PASS' if tl_ok else 'REFUSED', 'detail': 'lock_timeout_ms %r against (%d, %d)' % (
            tl, LOCK_WAIT_THRESHOLD_MS, CALLER_TIMEOUT_MS)})
        waits = [w.get('waiting_s') for s in ins for w in s.get('waiters') or [] if qualifying(w, set(s.get('holders') or []))]
        bad = [x for x in waits if not isinstance(x, (int, float)) or isinstance(x, bool) or (tl_ok and x > tl / 1000.0 + WAIT_SLACK_S)]
        add('E6-BOUNDED-WAIT', tl_ok and bool(waits) and not bad, '%d qualifying waiters, %d without a wait age within Tl + %g s%s' % (
            len(waits), len(bad), WAIT_SLACK_S, '' if waits else ' (none sampled)'),
            status_fail='REFUSED' if bad or not tl_ok else 'NOT_ESTABLISHED')
        to = tu.get('timed_out')
        to = to if isinstance(to, int) and not isinstance(to, bool) and to >= 0 else None
        if to is None or to > waited:
            add('E7-TIMEOUT', False, 'target timed_out %r against waited %d: a timeout without a lock wait is not lock contention' % (
                tu.get('timed_out'), waited))
        else:
            add('E7-TIMEOUT', to > 0, 'target timed_out %d of waited %d' % (to, waited), status_fail='NOT_ESTABLISHED')
    if all(r['status'] == 'PASS' for r in rows):
        verdict = 'ESTABLISHED'
    elif any(r['status'] == 'REFUSED' for r in rows):
        verdict = 'REFUSED'
    else:
        verdict = 'NOT_ESTABLISHED'
    return {'schema': (SCHEMA_V2 if v2 else SCHEMA) + '-verdict', 'verdict': verdict, 'rules': rows}


def main(argv):
    if len(argv) != 1:
        print(__doc__)
        return 2
    try:
        v = evaluate(json.load(open(argv[0])))
    except (ValueError, KeyError, TypeError, OSError) as e:
        print(json.dumps({'verdict': 'ERROR', 'error': str(e)}))
        return 1
    print(json.dumps(v, indent=1, sort_keys=True))
    return 0 if v['verdict'] == 'ESTABLISHED' else 4


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
