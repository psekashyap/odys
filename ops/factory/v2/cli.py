"""odys-factory CLI (nothing here injects a fault; only `setup apply|teardown` changes infrastructure, under an approved scope).

  python3 -I -B ops/factory/v2/cli.py setup host|scope-draft|plan|apply|verify|teardown|image-build ...   (lab_env.py)
  python3 -I -B ops/factory/v2/cli.py release candidate|verify|lab-draft|lab-authorize ...   (release_proof.py)
  python3 -I -B ops/factory/v2/cli.py campaign prepare|dry-run|run|status|stop ...           (campaign.py)
  python3 -I -B ops/factory/v2/cli.py factory-episode prepare|run ...                        (factory_episode.py)

  python3 -I -B ops/factory/v2/cli.py doctor --context CTX [--kubectl PATH] [--prometheus URL] [--json]
                                          [--experiment-namespace-regex RE] [--image REF]... [--workdir DIR]
  python3 -I -B ops/factory/v2/cli.py discover --context CTX [--prometheus URL] [--out FILE]
  python3 -I -B ops/factory/v2/cli.py store init|check|propose-policy|adopt-policy ...   (operator store, store.py)
  python3 -I -B ops/factory/v2/cli.py topology --profiles | --world-identity ...        (topology.py)
  python3 -I -B ops/factory/v2/cli.py profiles
  python3 -I -B ops/factory/v2/cli.py admit --environment ENV.json --profile PROFILE(.json|id) --spec SPEC.json
                                         [--authorization AUTH.json] [--contract CONTRACT.json] [--host-probe]
                                         [--mode FACTORY|QUALIFY]   (no --mode = legacy record and exit code)
                                         [--safety-policy POLICY.json --safety-store DIR]   (FACTORY execution safety)
  python3 -I -B ops/factory/v2/cli.py compile --spec SPEC.json --allocation A --grant G --authority P --release R
  python3 -I -B ops/factory/v2/cli.py measure ROOT SLOT STORE
  python3 -I -B ops/factory/v2/cli.py families
  python3 -I -B ops/factory/v2/cli.py derive-from-v1-evidence --out-dir DIR [--roots DIR] [--max-stages N] [--families F..]
  python3 -I -B ops/factory/v2/cli.py derive --inputs IN.json --out OUT.json        (acceptance derivation, derive.py)
Exit 0 = ADMISSIBLE / OK, 3 = a refusal verdict (doctor: a mandatory check is not PASS), 2 = usage, 1 = error.
"""
import argparse
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from v2 import admission, arena_backend, common, derive, discovery, doctor, families, profile, resources, v1_import  # noqa: E402


DELEGATED = (('setup', 'lab host check, scoped kind cluster lifecycle, offline runtime image (lab_env.py)'),
             ('release', 'release candidate, verification, FACTORY_LAB authorization (release_proof.py)'),
             ('store', 'operator store and safety policy (store.py)'),
             ('topology', 'topology profiles and world identity (topology.py)'),
             ('campaign', 'campaign prepare / dry-run / run / status / stop (campaign.py)'),
             ('factory', 'one-command Factory: run --family F01 / campaign --suite safe / check (factory_cli.py)'),
             ('factory-episode', 'prepare / run one guarded FACTORY episode (factory_episode.py)'),
             ('derive', 'acceptance derivation (derive.py)'),
             ('derive-from-v1-evidence', 'V1 evidence derivation (derive.py)'))


def _profile(arg):
    b = profile.builtin_profiles()
    return b[arg] if arg in b else profile.load(arg)


def main(argv=None):
    argv = sys.argv[1:] if argv is None else list(argv)
    if argv and argv[0] in ('derive', 'derive-from-v1-evidence'):
        return derive.main(argv)
    if argv and argv[0] == 'store':
        from v2 import store
        return store.main(argv[1:])
    if argv and argv[0] == 'topology':
        from v2 import topology
        return topology.main(argv[1:])
    if argv and argv[0] == 'campaign':
        from v2 import campaign
        return campaign.main(argv[1:])
    if argv and argv[0] == 'factory':
        from v2 import factory_cli
        return factory_cli.main(argv[1:])
    if argv and argv[0] == 'factory-episode':
        from v2 import factory_episode
        return factory_episode.main(argv[1:])
    if argv and argv[0] == 'setup':
        from v2 import lab_env
        return lab_env.main(argv[1:])
    if argv and argv[0] == 'release':
        from v2 import release_proof
        return release_proof.main(argv[1:])
    ap = argparse.ArgumentParser(prog='odys-factory')
    sub = ap.add_subparsers(dest='cmd', required=True)
    # D4: the verbs dispatched above are listed in --help too (their own parsers handle their arguments)
    for name, text in DELEGATED:
        sub.add_parser(name, help=text, add_help=False)
    dr = sub.add_parser('doctor', help='read-only environment diagnostic')
    dr.add_argument('--context', required=True)
    dr.add_argument('--kubectl', default='kubectl')
    dr.add_argument('--prometheus')
    dr.add_argument('--json', action='store_true')
    dr.add_argument('--experiment-namespace-regex')
    dr.add_argument('--image', action='append', default=[])
    dr.add_argument('--workdir')
    dr.add_argument('--release-candidate')
    dr.add_argument('--executor-config', help='operator connector config: check the executor permissions')
    d = sub.add_parser('discover')
    d.add_argument('--context', required=True)
    d.add_argument('--kubectl', default='kubectl')
    d.add_argument('--prometheus')
    d.add_argument('--experiment-namespace-regex', default=r'^arena-(d6|ep)-')
    d.add_argument('--out')
    sub.add_parser('profiles')
    sub.add_parser('families')
    a = sub.add_parser('admit')
    for k in ('environment', 'profile', 'spec'):
        a.add_argument('--' + k, required=True)
    a.add_argument('--authorization')
    a.add_argument('--contract')
    a.add_argument('--host-probe', action='store_true')
    a.add_argument('--mode', choices=admission.MODES)
    a.add_argument('--safety-policy')
    a.add_argument('--safety-store')
    c = sub.add_parser('compile')
    for k in ('spec', 'allocation', 'grant', 'authority', 'release'):
        c.add_argument('--' + k, required=True)
    m = sub.add_parser('measure')
    for k in ('root', 'slot', 'store'):
        m.add_argument(k)
    x = ap.parse_args(argv)
    if x.cmd == 'doctor':
        r = doctor.diagnose(x.context, kubectl=x.kubectl, prometheus=x.prometheus, images=x.image, workdir=x.workdir,
                            experiment_namespace_regex=x.experiment_namespace_regex, release_candidate=x.release_candidate,
                            executor_config=x.executor_config)
        print(json.dumps(r, indent=1, sort_keys=True) if x.json else doctor.render(r))
        return r['exit_code']
    if x.cmd == 'discover':
        e = discovery.discover(common.Kubectl(x.context, kubectl=x.kubectl), prometheus=x.prometheus,
                               experiment_namespace_regex=x.experiment_namespace_regex)
        if x.out:
            print(common.write_once(x.out, e))
        else:
            print(json.dumps(e, indent=1, sort_keys=True))
        return 0
    if x.cmd == 'profiles':
        for p in profile.builtin_profiles().values():
            print(p['profile_id'], p['version'], profile.profile_sha256(p)[:12], p['topology']['class'],
                  '%d-%d services' % (p['topology']['services_min'], p['topology']['services_max']))
        return 0
    if x.cmd == 'families':
        for k, v in sorted(families.FAMILIES.items()):
            print(k, v['name'], v['actuator'], 'V1:' + v['v1']['state'], 'V2:' + v['v2_status'], 'remediation:' + v['remediation'])
        return 0
    if x.cmd == 'admit':
        env = json.load(open(x.environment))
        load = lambda p: json.load(open(p)) if p else None  # noqa: E731
        r = admission.admit(env, _profile(x.profile), json.load(open(x.spec)), load(x.authorization), load(x.contract),
                            host=resources.host_probe() if x.host_probe else None, mode=x.mode,
                            safety_policy_record=load(x.safety_policy), safety_store=x.safety_store)
        print(json.dumps(r, indent=1, sort_keys=True))
        decided = r['mode_decision']['execution_admission'] if x.mode else r['verdict']
        return 0 if decided == 'ADMISSIBLE' else 3
    if x.cmd == 'compile':
        r = arena_backend.compile_spec(json.load(open(x.spec)), x.allocation, x.grant, x.authority, x.release)
        print(json.dumps(r, indent=1, sort_keys=True, default=str))
        return 3 if r['refusals'] else 0
    if x.cmd == 'measure':
        xid, priv = v1_import.import_case(x.root, x.slot, x.store)
        print(xid)
        return 0
    return 2


if __name__ == '__main__':
    sys.exit(main())
