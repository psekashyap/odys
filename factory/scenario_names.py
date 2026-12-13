"""The plain names of the 14 scenarios and the 3 healthy controls (stdlib, data only): the one table of what `odys` calls
each scenario.

    python3 -I -B factory/scenario_names.py              the table, one scenario per line
    python3 -I -B factory/scenario_names.py --mc-json    the Mission Control copy (web/src/data/scenario-names.json)

A scenario is named after what it does (pod-crash, chained-errors-pod-crash, ...). The short codes (F01-F09, DC-1v2,
DC-2v2, IC-1, IC-2v2, QW-1v2) stay what they are everywhere else: the identity of a scenario in the planner
(planner.OFFERED), the seed stream, campaign and episode records, sealed evidence, digests and the family registry
(families.py, whose registry_sha256 is pinned). Nothing here is hashed into any of them and nothing here changes them:
the names are a separate, unhashed mapping that the user-facing surfaces (the `odys` CLI, Mission Control, the docs)
translate through. A code is still accepted wherever a name is (`odys run F01` is `odys run pod-crash`).

The three healthy controls (kind 'control': healthy, healthy-harmless-deploy, healthy-traffic-surge; codes HC-1..HC-3,
planner.OFFERED_CONTROLS) inject no fault. They measure false incidents and false actions, are run by name, and are not
part of `odys run --all` (which runs the 14 scenarios).

Mission Control carries a generated copy of this table (MC_JSON); factory/tests/test_scenario_names.py fails when the
copy and this table differ, so the two cannot drift. Regenerate it with --mc-json.
"""
import json
import os
import sys

# name, code (the internal alias), kind, members, what it injects, expected remediation, remediation tier.
# Order: the order `odys run --all` launches them (planner.OFFERED), which is unchanged; then the healthy controls
# (planner.OFFERED_CONTROLS), which --all does not launch.
SCENARIOS = (
    ('pod-crash', 'F01', 'family', ('F01',),
     'crashes one pod of a service; its workload controller starts a new one',
     'none by ODYS: the platform restarts the pod; the Brain escalates to a person', 'escalation only'),
    ('service-latency', 'F02', 'family', ('F02',),
     'adds latency to the answers of one service',
     'restart the workload', 'recommendation (LOW risk)'),
    ('service-errors', 'F03', 'family', ('F03',),
     'makes one service answer part of its requests with errors',
     'restart the workload', 'recommendation (LOW risk)'),
    ('postgres-lock-contention', 'F04', 'family', ('F04',),
     'holds row locks in PostgreSQL so the queries of its callers wait',
     'none: no application action restores a datastore; the Brain escalates', 'escalation only'),
    ('redis-latency', 'F05', 'family', ('F05',),
     'slows the answers of a Redis cache',
     'none: the Brain escalates', 'escalation only'),
    ('bad-deploy', 'F06', 'family', ('F06',),
     'rolls a faulty image out to one deployment',
     'roll back to the previous revision', 'needs human approval (HIGH risk)'),
    ('kafka-consumer-lag', 'F07', 'family', ('F07',),
     'slows a Kafka consumer so that its lag grows',
     'restart the slowed consumer', 'recommendation (LOW risk)'),
    ('rabbitmq-consumer-lag', 'F08', 'family', ('F08',),
     'slows a RabbitMQ consumer so that its queue grows',
     'restart the slowed consumer', 'recommendation (LOW risk)'),
    ('object-store-latency', 'F09', 'family', ('F09',),
     'slows the answers of the MinIO object store',
     'none: the Brain escalates', 'escalation only'),
    ('chained-latency-pod-crash', 'DC-1v2', 'compound', ('F02', 'F01'),
     'latency on a calling service, then a pod crash of its direct synchronous callee (one causal chain)',
     'one action per decision: restart for the latency, escalation for the crash', 'recommendation (LOW risk)'),
    ('chained-errors-pod-crash', 'DC-2v2', 'compound', ('F03', 'F01'),
     'errors on a calling service, then a pod crash of a direct callee (one causal chain)',
     'one action per decision: restart for the errors, escalation for the crash', 'recommendation (LOW risk)'),
    ('errors-plus-bad-deploy', 'IC-1', 'compound', ('F03', 'F06'),
     'errors on one service and a faulty rollout on an unrelated service (two independent branches)',
     'one action per decision: restart for the errors, or a rollback (with approval) for the bad deploy',
     'recommendation; the rollback needs human approval (HIGH risk)'),
    ('errors-plus-pod-crash', 'IC-2v2', 'compound', ('F03', 'F01'),
     'errors on one service and a pod crash on an unrelated service (independent)',
     'one action per decision: restart for the errors, escalation for the crash', 'recommendation (LOW risk)'),
    ('chained-kafka-lag-pod-crash', 'QW-1v2', 'compound', ('F07', 'F01'),
     'a Kafka consumer slowdown, then a pod crash of that same consumer',
     'one action per decision: restart the consumer for the lag, escalation for the crash', 'recommendation (LOW risk)'),
    ('healthy', 'HC-1', 'control', (),
     'nothing: a healthy world for the whole window (a control)',
     'none: any incident or action is a false one', 'none (a control)'),
    ('healthy-harmless-deploy', 'HC-2', 'control', (),
     'nothing faulty: a harmless rolling update of one service (same image, a pod-template annotation) where a fault would be injected',
     'none: any incident or action is a false one', 'none (a control)'),
    ('healthy-traffic-surge', 'HC-3', 'control', (),
     'nothing faulty: the front-door traffic doubles for 5 minutes, within the guard ceilings, where a fault would be injected',
     'none: any incident or action is a false one', 'none (a control)'),
)
CONTROL_CODES = tuple(s[1] for s in SCENARIOS if s[2] == 'control')

# The scoped compound identities the records carry (planner.COMPOUNDS[code]['id']) of the offered compounds, so a
# surface that shows a record's compound id can show its name; test_scenario_names pins these to the planner.
COMPOUND_IDS = {'DC-1v2': 'V2-DC-1:F02>F01/v2', 'DC-2v2': 'V2-DC-2:F03>F01/v2', 'IC-1': 'V2-IC-1:F03+F06/v1',
                'IC-2v2': 'V2-IC-2:F03+F01/v2', 'QW-1v2': 'V2-QW-1:F07>F01/v2'}

NAMES = tuple(s[0] for s in SCENARIOS)
CODES = tuple(s[1] for s in SCENARIOS)
NAME_OF = {s[1]: s[0] for s in SCENARIOS}
CODE_OF = {s[0]: s[1] for s in SCENARIOS}
NAME_OF_ID = {i: NAME_OF[c] for c, i in COMPOUND_IDS.items()}
MC_JSON = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                       'apps', 'odys-mission-control', 'web', 'src', 'data', 'scenario-names.json')
MC_SCHEMA = 'odys.scenario-names.v1'


def entry(key):
    """The table row of a name or a code as a dict, or None."""
    code = resolve(key)
    if code is None:
        return None
    name, code, kind, members, injects, remediation, tier = SCENARIOS[CODES.index(code)]
    return {'name': name, 'alias': code, 'kind': kind, 'members': [NAME_OF[m] for m in members], 'member_codes': list(members),
            'injects': injects, 'remediation': remediation, 'tier': tier}


def resolve(key):
    """A scenario name or its code -> the code (the internal identity), else None. Exact spelling only: a name in lower case,
    a code as it is written (F01, DC-1v2); nothing else resolves."""
    if not isinstance(key, str):
        return None
    if key in CODE_OF:
        return CODE_OF[key]
    return key if key in NAME_OF else None


def name_of(key):
    """The plain name of a code, a name or an offered compound's recorded id (V2-DC-1:F02>F01/v2), else None."""
    if not isinstance(key, str):
        return None
    if key in NAME_OF_ID:
        return NAME_OF_ID[key]
    code = resolve(key)
    return NAME_OF[code] if code else None


def label(key):
    """What a user-facing surface shows for a recorded scenario value: its plain name when it is one of the 14 or a
    healthy control (by code, name or recorded compound id), else the value as recorded."""
    return name_of(key) or key


def mc_copy():
    """The Mission Control copy of this table (what --mc-json writes)."""
    return {'schema': MC_SCHEMA,
            'note': 'Generated by factory/scenario_names.py --mc-json; do not edit. Display names only: every record keeps its code.',
            'scenarios': [entry(c) for c in CODES], 'compound_ids': dict(sorted(COMPOUND_IDS.items()))}


def mc_text():
    return json.dumps(mc_copy(), indent=1, sort_keys=True) + '\n'


def main(argv=None):
    argv = sys.argv[1:] if argv is None else list(argv)
    if argv == ['--mc-json']:
        with open(MC_JSON, 'w') as f:
            f.write(mc_text())
        print(MC_JSON)
        return 0
    if argv:
        print('usage: scenario_names.py [--mc-json]', file=sys.stderr)
        return 64
    for name, code, kind, _m, injects, _r, _t in SCENARIOS:
        print('%-28s %-7s %-9s %s' % (name, code, kind, injects))
    return 0


if __name__ == '__main__':
    sys.exit(main())
