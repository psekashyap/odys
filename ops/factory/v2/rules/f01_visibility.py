"""F01 V2 visibility wrapper: PV-F01V-1 draft 3, frozen, evaluated for V2 only (F01-V2-RESOLUTION.PROPOSED.md, section 3).

The rule runs directly: no adoption record gates it (Rule 4). The rule is never re-implemented: the frozen candidate tool bytes (records/lr_f01_visibility.py, sha256 9f1df158, rule
3be76e93, record draft 189186c6) are loaded only after they re-hash, and decide unchanged (theta 0.95, -0.5 s shift, MIN aggregate,
async deliver, the 1.30 s validity void, refuse-only). This wrapper only ADDS:
  - the V2 validity check: the tool's own validity_problems over the V2 stage roots as well (the first 32-vCPU F01 E2 outage must be
    >= 1.30 s, else every later F01 plan refuses until a reviewed PV-F01V-2);
  - the scratch P9 yield check over world-search candidates (one lr-plan document, or config + pre-seed gate, per candidate), with
    the batch disclosure 1 - theta^n. Zero PASS reports NOT_QUALIFIABLE_IN_V2; nothing is relaxed.

CLI (offline; never writes under a V1 root):
  python3 -I -B ops/factory/v2/rules/f01_visibility.py screen --plan <lr-plan.json> [--v2-root DIR]...
  python3 -I -B ops/factory/v2/rules/f01_visibility.py yield --candidates <manifest.json> [--ledger <scratch.jsonl>]
          [--v2-root DIR]...
      manifest: {"candidates": [{"id": ..., "plan": <lr-plan.json>} | {"id": ..., "config": <config.json>, "gate": <gate.py>}]}
      rc 0 at least one PASS, 4 none (NOT_QUALIFIABLE_IN_V2) or refused, 2 usage.
"""
import importlib.util
import json
import os
import sys
import tempfile

if __package__ in (None, ''):   # run as a script
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common
from . import PROTECTED, V2_ROOT, under

RULE_ID = 'PV-F01V-1'
FAMILY = 'F01'
HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
TOOL = os.path.join(FACTORY, 'records', 'lr_f01_visibility.py')
DRAFT = os.path.join(FACTORY, 'records', 'PV-F01V-1.DRAFT.json')
FROZEN = {'record_sha256': 'd898d75f2b2f9cadb65447417f7da5e7fd437223f21534e184ee83a6786c8807',
          'rule_sha256': '3be76e93b69863602875bd5e55641eeb6244a5f1180aa75c7f863743369afa61',
          'tool_sha256': '9f1df158b2e321b7f98a1e2eefb034d5657d17d745abc370c7258e4ad9213990'}
V2_VALIDITY_ROOTS = (os.path.join(V2_ROOT, 'smoke'),)
DOSSIER = os.path.join(V2_ROOT, 'proposals', 'F01-V2-RESOLUTION.PROPOSED.md')


class RuleError(ValueError):
    pass


def load_tool():
    if not os.path.isfile(TOOL) or common.sha256_file(TOOL) != FROZEN['tool_sha256']:
        raise RuleError('the tool %s is not the frozen bytes %s' % (TOOL, FROZEN['tool_sha256'][:12]))
    s = importlib.util.spec_from_file_location('v2_f01v_tool_%s' % FROZEN['tool_sha256'][:12], TOOL)
    m = importlib.util.module_from_spec(s)
    s.loader.exec_module(m)
    if m.RULE_SHA256 != FROZEN['rule_sha256']:
        raise RuleError('the tool rule %s is not the frozen rule %s' % (m.RULE_SHA256[:12], FROZEN['rule_sha256'][:12]))
    return m


def v2_validity(tool, v2_roots=None):
    """The tool's own validity_problems over every V2 stage root (a missing root fails closed)."""
    why = []
    for r in (V2_VALIDITY_ROOTS if v2_roots is None else v2_roots):
        why += ['V2 %s' % x for x in tool.validity_problems(r)]
    return why


def _refused(cls, reasons, **kw):
    return dict({'rule_id': RULE_ID, 'family': FAMILY, 'verdict': 'REFUSE', 'class': cls, 'reasons': reasons,
                 'pass_for_f01': False}, **kw)


def _screen(tool, cand, v2_roots):
    if cand.get('plan') is not None and isinstance(cand['plan'], dict):
        with tempfile.TemporaryDirectory(prefix='v2-f01v-') as d:
            os.chmod(d, 0o700)
            pp = os.path.join(d, 'plan.json')
            with open(pp, 'w') as f:
                json.dump(cand['plan'], f)
            r = tool.screen(plan_path=pp, rule_sha256=FROZEN['rule_sha256'])
    elif cand.get('plan') is not None:
        r = tool.screen(plan_path=cand['plan'], rule_sha256=FROZEN['rule_sha256'])
    else:
        r = tool.screen(config_path=cand.get('config'), gate_path=cand.get('gate'), rule_sha256=FROZEN['rule_sha256'])
    out = {'rule_id': RULE_ID, 'family': FAMILY, 'candidate': cand.get('id'), 'tool_result': r, 'reasons': list(r.get('reasons') or [])}
    vw = v2_validity(tool, v2_roots) if r.get('verdict') == 'PASS' else []
    out['v2_validity'] = {'roots': list(V2_VALIDITY_ROOTS if v2_roots is None else v2_roots), 'problems': vw}
    if vw:
        out['reasons'].append('%s is void for V2 (RULE validity on the V2 roots): %s; no F01 case is planned or signed until a reviewed '
                              'PV-F01V-2 with 32-vCPU-only D* is adopted' % (RULE_ID, '; '.join(vw)[:1200]))
    out['verdict'] = 'PASS' if r.get('verdict') == 'PASS' and r.get('pass_for_f01') and not vw else 'REFUSE'
    out['class'] = None if out['verdict'] == 'PASS' else 'SCIENTIFICALLY_UNSUPPORTED'
    out['p_obs'] = r.get('p_obs')
    out['pass_for_f01'] = out['verdict'] == 'PASS'
    return out


def evaluate_plan(plan, v2_roots=None):
    """PV-F01V-1 on one candidate plan (an lr-plan.v1 path or document: the world facts). Never raises."""
    try:
        return _screen(load_tool(), {'id': 'plan', 'plan': plan}, v2_roots)
    except Exception as e:   # noqa: BLE001 - fail closed
        return _refused('SCIENTIFICALLY_UNSUPPORTED', ['%s: %s (fail closed)' % (type(e).__name__, str(e)[:600])])


def yield_check(candidates, v2_roots=None, ledger=None):
    """Scratch P9 dry plan over world-search candidates."""
    if ledger and any(under(ledger, p) for p in PROTECTED):
        return _refused('INADMISSIBLE', ['refusing to write the scratch ledger %s under a protected root' % ledger], screened=0)
    try:
        tool = load_tool()
    except RuleError as e:
        return _refused('SCIENTIFICALLY_UNSUPPORTED', [str(e)], screened=0)
    rows = []
    for c in candidates:
        try:
            r = _screen(tool, c, v2_roots)
        except Exception as e:   # noqa: BLE001
            r = _refused('SCIENTIFICALLY_UNSUPPORTED', ['%s: %s (fail closed)' % (type(e).__name__, e)], candidate=c.get('id'))
        row = {'candidate': c.get('id'), 'verdict': r['verdict'], 'p_obs': r.get('p_obs'), 'reasons': r['reasons'][:3],
               'schedule_sha256': ((r.get('tool_result') or {}).get('inputs') or {}).get('schedule_sha256')}
        rows.append(row)
        if ledger:
            with open(ledger, 'a') as f:
                f.write(json.dumps(dict(row, rule_sha256=FROZEN['rule_sha256'], tool_sha256=FROZEN['tool_sha256'], at=common.utcnow()),
                                   sort_keys=True) + '\n')
    npass = sum(1 for r in rows if r['verdict'] == 'PASS')
    theta = tool.RULE['theta']
    return {'rule_id': RULE_ID, 'family': FAMILY, 'screened': len(rows), 'pass': npass, 'refuse': len(rows) - npass,
            'yield_fraction': npass / len(rows) if rows else 0.0,
            'first_pass': next((r['candidate'] for r in rows if r['verdict'] == 'PASS'), None),
            'verdict': 'QUALIFIABLE_CANDIDATES_EXIST' if npass else 'NOT_QUALIFIABLE_IN_V2',
            'note': 'nothing is relaxed: zero PASS reports F01 as not qualifiable in V2',
            'batch_disclosure': {str(n): 1 - theta ** n for n in (1, 2, 3, 5)}, 'rows': rows, 'ledger': ledger}


def admission_causes(step, inputs, store=None):
    sid = step.get('step_id', '?')
    plan = (inputs or {}).get('plan')
    if plan is None:
        return [('SCIENTIFICALLY_UNSUPPORTED', sid + '.PV-F01V-1.plan', 'PV-F01V-1 needs the candidate lr-plan (world facts) to screen '
                 '(fail closed)')]
    r = evaluate_plan(plan, (inputs or {}).get('v2_roots'))
    if r['verdict'] == 'PASS':
        return []
    return [(r.get('class') or 'SCIENTIFICALLY_UNSUPPORTED', sid + '.PV-F01V-1.P9', 'P9 REFUSE: ' + x) for x in r['reasons'] or ['REFUSE']]


def main(argv):
    if not argv:
        print(__doc__)
        return 2
    cmd, a = argv[0], argv[1:]
    opts, roots, i = {}, [], 0
    while i < len(a):
        if a[i] == '--v2-root' and i + 1 < len(a):
            roots.append(a[i + 1])
        elif a[i] in ('--plan', '--candidates', '--ledger') and i + 1 < len(a):
            opts[a[i]] = a[i + 1]
        else:
            print(__doc__)
            return 2
        i += 2
    v2r = roots or None
    if cmd == 'screen' and '--plan' in opts:
        doc = evaluate_plan(opts['--plan'], v2r)
        rc = 0 if doc['verdict'] == 'PASS' else 4
    elif cmd == 'yield' and '--candidates' in opts:
        man = common.read_json(opts['--candidates'])
        base = os.path.dirname(os.path.abspath(opts['--candidates']))
        cands = []
        for c in man.get('candidates') or []:
            c = dict(c)
            for k in ('plan', 'config', 'gate'):
                if isinstance(c.get(k), str) and not os.path.isabs(c[k]):
                    c[k] = os.path.join(base, c[k])
            cands.append(c)
        doc = yield_check(cands, v2r, opts.get('--ledger'))
        rc = 0 if doc.get('pass') else 4
    else:
        print(__doc__)
        return 2
    print(json.dumps(doc, indent=1, sort_keys=True, default=str))
    return rc


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
