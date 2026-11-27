"""Offline tests of the FACTORY-V2 F04 candidate tools on synthetic fixtures only:
  preseed/f04/f04_lock_evidence.py  schema f04-lock-evidence.v2 (E0-E7; v1 behaviour unchanged)
  preseed/f04/f04_timeout_envelope.py  the timeout-ON target model, budget arithmetic and the frozen Gate-A refusal.

  python3 -B -I test_f04_v2.py      exit 0 iff every check passes
"""
import copy, importlib.util, json, os, subprocess, sys, tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
F04 = os.path.join(HERE, '..', 'preseed', 'f04')


def load(name, path):
    s = importlib.util.spec_from_file_location(name, path)
    m = importlib.util.module_from_spec(s)
    s.loader.exec_module(m)
    return m


UPD = 'UPDATE arena_events SET payload = payload WHERE id = $1'


def ev(schema='f04-lock-evidence.v2', n=6, age=0.31, waiter=True, tl=500, exercised=60, waited=60, timed_out=60, drain=2.5,
       holders=(100,)):
    samples = []
    for i in range(n):
        ws = [{'pid': 200 + i, 'wait_event_type': 'Lock', 'wait_event': 'transactionid', 'query': UPD, 'blocked_by': [100],
               'waiting_s': age}] if waiter else []
        samples.append({'at': 1020 + 10 * i, 'holders': list(holders), 'waiters': ws})
    d = {'schema': schema, 'effect_window': [1015, 1240], 'samples': samples,
         'target_updates': {'exercised': exercised, 'waited': waited}, 'drain_bound_s': drain}
    if schema.endswith('v2'):
        d['lock_timeout_ms'] = tl
        if timed_out is not None:
            d['target_updates']['timed_out'] = timed_out
    return d


def main():
    le = load('f04le_v2', os.path.join(F04, 'f04_lock_evidence.py'))
    te = load('f04te_v2', os.path.join(F04, 'f04_timeout_envelope.py'))
    fails = []

    def check(name, ok, detail=''):
        print('%s %s %s' % ('PASS' if ok else 'FAIL', name, '' if ok else json.dumps(detail, default=str)[:400]))
        if not ok:
            fails.append(name)

    def verdict(d):
        return le.evaluate(d)['verdict']

    def rule(d, rid):
        return next(r['status'] for r in le.evaluate(d)['rules'] if r['id'] == rid)

    # ---- lock-evidence v2 (candidate)
    v = le.evaluate(ev())
    check('v2: bounded real lock waits, target timed out after waiting, D 2.5 s -> ESTABLISHED', v['verdict'] == 'ESTABLISHED', v)
    check('v2: verdict carries the v2 schema and E0..E7', v['schema'] == 'f04-lock-evidence.v2-verdict' and
          [r['id'] for r in v['rules']] == ['E0-DECLARED', 'E1-HOLDER', 'E2-LOCK-WAIT', 'E3-NOT-SYNTHETIC', 'E4-TARGET-OWN', 'E5-DRAIN',
                                            'E6-BOUNDED-WAIT', 'E7-TIMEOUT'], v)
    d = ev(age=30.0)
    check('v2 NEGATIVE: a waiter older than Tl + slack (bound not in force) -> REFUSED by E6',
          verdict(d) == 'REFUSED' and rule(d, 'E6-BOUNDED-WAIT') == 'REFUSED', le.evaluate(d))
    d = ev(age=0.5 + le.WAIT_SLACK_S)
    check('v2: a waiter exactly at Tl + slack is within the bound', verdict(d) == 'ESTABLISHED', le.evaluate(d))
    for tl in (250, 200, 1000, 1500, None, True, 500.0):
        d = ev(tl=tl)
        check('v2 NEGATIVE: lock_timeout_ms %r outside (250, 1000) or not an int -> REFUSED by E0' % (tl,),
              verdict(d) == 'REFUSED' and rule(d, 'E0-DECLARED') == 'REFUSED', le.evaluate(d))
    d = ev(timed_out=61)
    check('v2 NEGATIVE: more timeouts than waited updates (a client deadline) -> REFUSED by E7',
          verdict(d) == 'REFUSED' and rule(d, 'E7-TIMEOUT') == 'REFUSED', le.evaluate(d))
    d = ev(timed_out=None)
    check('v2 NEGATIVE: timed_out missing -> REFUSED by E7', verdict(d) == 'REFUSED' and rule(d, 'E7-TIMEOUT') == 'REFUSED', le.evaluate(d))
    d = ev(timed_out=0)
    check('v2: the bound never fired on the target -> NOT_ESTABLISHED by E7',
          verdict(d) == 'NOT_ESTABLISHED' and rule(d, 'E7-TIMEOUT') == 'NOT_ESTABLISHED', le.evaluate(d))
    d = ev(waiter=False, waited=0, timed_out=0)
    check('v2 NEGATIVE: no real lock waiter and no target wait -> NOT_ESTABLISHED (E2, E6 not established; never ESTABLISHED)',
          verdict(d) == 'NOT_ESTABLISHED' and rule(d, 'E6-BOUNDED-WAIT') == 'NOT_ESTABLISHED', le.evaluate(d))
    d = ev(waiter=False)
    check('v2 NEGATIVE: target waits/timeouts without any real lock waiter (synthetic) -> REFUSED by E3',
          verdict(d) == 'REFUSED' and rule(d, 'E3-NOT-SYNTHETIC') == 'REFUSED', le.evaluate(d))
    d = ev(exercised=0, waited=0, timed_out=0)
    check('v2 NEGATIVE: target not exercised (cascade-only) -> REFUSED by E4', verdict(d) == 'REFUSED' and rule(d, 'E4-TARGET-OWN') == 'REFUSED',
          le.evaluate(d))
    for dr in (None, 10.0, 5.01):
        d = ev(drain=dr)
        check('v2 NEGATIVE: drain bound %r -> REFUSED by E5' % (dr,), verdict(d) == 'REFUSED' and rule(d, 'E5-DRAIN') == 'REFUSED', le.evaluate(d))
    d = ev(holders=(100, 101))
    check('v2 NEGATIVE: two marker holders -> REFUSED by E1', verdict(d) == 'REFUSED' and rule(d, 'E1-HOLDER') == 'REFUSED', le.evaluate(d))
    d = ev(n=2)
    check('v2: fewer than MIN_LOCK_SAMPLES waiter samples -> not ESTABLISHED', verdict(d) != 'ESTABLISHED', le.evaluate(d))
    d = ev()
    for s in d['samples'][:3]:
        s['waiters'] = []
    check('v2: waiter fraction 3/6 = 0.5 meets E2 exactly', rule(d, 'E2-LOCK-WAIT') == 'PASS', le.evaluate(d))
    d['samples'][3]['waiters'] = []
    check('v2: waiter fraction 2/6 < 0.5 -> E2 not established', rule(d, 'E2-LOCK-WAIT') != 'PASS', le.evaluate(d))
    d = ev()
    d['samples'][0]['waiters'][0]['query'] = 'SELECT pg_sleep(1)'
    for s in d['samples'][1:]:
        s['waiters'][0]['query'] = 'SELECT pg_sleep(1)'
    check('v2 NEGATIVE: Lock waiters that are not the contention UPDATE do not count', verdict(d) != 'ESTABLISHED', le.evaluate(d))

    # ---- v1 unchanged
    d1 = ev(schema='f04-lock-evidence.v1', age=30.0)
    v1 = le.evaluate(d1)
    check('v1 unchanged: a v1 document ignores v2 fields and keeps E1-E5 only',
          v1['verdict'] == 'ESTABLISHED' and [r['id'] for r in v1['rules']] == ['E1-HOLDER', 'E2-LOCK-WAIT', 'E3-NOT-SYNTHETIC', 'E4-TARGET-OWN',
                                                                               'E5-DRAIN'] and v1['schema'] == 'f04-lock-evidence.v1-verdict', v1)
    try:
        le.evaluate(dict(ev(), schema='f04-lock-evidence.v3'))
        check('unknown schema refused', False)
    except ValueError:
        check('unknown schema refused', True)
    for q in (le.HOLDER_SQL, le.WAITER_SQL, le.WAITER_SQL_V2):
        check('sampler is one read-only SELECT', q.lstrip().upper().startswith('SELECT ') and ';' not in q and
              not any(k in q.upper() for k in ('INSERT', 'UPDATE ', 'DELETE', 'LOCK TABLE', 'FOR UPDATE', 'SET ')), q)
    with tempfile.TemporaryDirectory() as td:
        for name, doc, code in (('ok', ev(), 0), ('refused', ev(age=30.0), 4), ('ne', ev(timed_out=0), 4)):
            p = os.path.join(td, name + '.json')
            json.dump(doc, open(p, 'w'))
            r = subprocess.run([sys.executable, '-I', '-B', os.path.join(F04, 'f04_lock_evidence.py'), p], capture_output=True, text=True)
            check('evidence CLI v2 %s -> exit %d' % (name, code), r.returncode == code, r.stdout[-300:])

    # ---- timeout envelope model
    s_off = te.sim(2.0, 24, 8, te.HOLD_S)
    s_on = te.sim(2.0, 24, 8, 0.5)
    check('envelope: OFF (wait for the 240 s release) collapses the target op rate (ratio << 0.765)',
          s_off['ops_per_s'] / 4.0 < 0.2 and s_off['max_duration_s'] > 200, s_off)
    check('envelope: ON at 0.5 s below pool capacity (2/s < 8/0.5) keeps every op counted (ratio ~ 1, no effect)',
          0.9 < s_on['ops_per_s'] / 4.0 < 1.1 and s_on['shed_per_s'] == 0 and s_on['max_duration_s'] < 0.6, s_on)
    s_sat = te.sim(40.0, 24, 8, 0.5)
    check('envelope: ON at 0.5 s above pool capacity caps ops at ~2 x P/Tl and sheds; duration ~ M x Tl / P',
          28 < s_sat['ops_per_s'] < 34 and s_sat['shed_per_s'] > 20 and 1.0 < s_sat['max_duration_s'] < 2.0, s_sat)
    rec = {'target': 'svc-002', 'datastore': 'ds-001', 'locked_services': ['svc-002'], 'front_door_rps': 1.0, 'target_rps': 2.0,
           'target_attempt_rps_under_hold': 4.0, 'max_concurrent': 24, 'pool': 8, 'namespace_rps_healthy': 20.0,
           'namespace_rps_under_hold': 30.0, 'retry_rps_under_hold': 5.0, 'ns_non2xx_under_hold': 0.4,
           'rules': {'F04-T': {'ok': True}}, 'best_point': {'target_max_s': 0.4, 'namespace_max_s': 2.0}}
    r = te.target_row('syn', rec, (0.5, 5.0))
    check('envelope: analytic budget = U x model (internal 36, retry 6, ingress max(1.2, 1.15)) within 270 / 27 / 2.7',
          r['predicted_e2_and_gate_a'] == {'ingress': 1.2, 'internal': 36.0, 'retry': 6.0} and r['analytic_budget_ok'], r['predicted_e2_and_gate_a'])
    check('envelope: the frozen GATE_A rule refuses (F04: 20 + 557.064 > 270, 99.96 > 27; F03: retry 27.72 > 27)',
          not r['frozen_gate_a']['F04']['ok'] and r['frozen_gate_a']['F04']['gate_a_internal'] == 577.064 and not r['frozen_gate_a']['F03']['ok'],
          r['frozen_gate_a'])
    g05, g5 = r['grid']
    check('envelope: retries double the target attempts, so the fast-fail ratio is ~2 (> 0.765: no effect) at 0.5 s',
          not g05['effect_ok'] and g05['ratio_q01'] > 1.8 and g05['drain_lower_bound_ok'] and g05['below_caller_timeout'], g05)
    check('envelope: a 5 s bound with attempts under capacity still has no effect and its own 5 s wait breaks the drain bound',
          not g5['effect_ok'] and not g5['drain_lower_bound_ok'] and not g5['below_caller_timeout'], g5)
    rec2 = copy.deepcopy(rec)
    rec2['best_point'] = {'target_max_s': 0.4, 'namespace_max_s': 10.0}
    check('envelope: a recorded namespace drain >= 4.9 s at a smaller target wait is a lower bound that refuses',
          not te.target_row('syn', rec2, (0.5,))['grid'][0]['drain_lower_bound_ok'])
    rec3 = copy.deepcopy(rec)
    rec3['front_door_rps'] = 2.6
    check('envelope: front door 2.6 rps -> ingress 3.12 > 2.7 refuses the analytic budget', not te.target_row('syn', rec3, (0.5,))['analytic_budget_ok'])
    doc = {'worlds': [{'case': 'syn', 'targets': [rec]}]}
    out = te.evaluate(doc, (0.5,))
    check('envelope: evaluate() summary counts and joint list', out['summary']['eligible_non_effect'] == 1 and
          out['summary']['per_tl']['0.5']['effect_ok'] == 0 and out['summary']['effect_drain_signal_joint'] == [] and
          out['summary']['frozen_gate_a_ok_F04_factors'] == 0, out['summary'])
    with tempfile.TemporaryDirectory() as td:
        p = os.path.join(td, 'c13.json')
        json.dump(doc, open(p, 'w'))
        r = subprocess.run([sys.executable, '-I', '-B', os.path.join(F04, 'f04_timeout_envelope.py'), p, '--tl-ms', '500'], capture_output=True, text=True)
        check('envelope CLI --tl-ms 500 -> exit 0, schema', r.returncode == 0 and json.loads(r.stdout)['schema'] == 'f04-v2-timeout-envelope.v1', r.stderr[-300:])
    print('%d failures' % len(fails))
    return 1 if fails else 0


if __name__ == '__main__':
    sys.exit(main())
