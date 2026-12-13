"""DAY8-LIVE-02 campaign episode launcher v2 (DEF-015; DIAGNOSTIC/UNQUALIFIED). Generalizes the proven L2 launcher
(l2_launch.py 1f7e61ae...): it runs as the runner's experiment process, so the guard monitors it from its first instant,
and it deploys NOTHING itself.
  1. identities: candidate arena-gate, the admission tool (admit-tool, real candidate packages) and the stage targets;
  2. the targets file names exactly the launch roots (actuator, service, slot, params);
  3. builds the receipt bundle: a FRESH 0700 directory inside this attempt's evidence root holding byte-identical copies
     of the pinned sealed Gate-A receipts (SHA-256 checked before and after the copy, 0400). Each receipt must be
     QUALIFIED for exactly this root: same actuator, provider kind, target ref, attempt id and the EXACT parameter set
     (a receipt at one parameter never authorizes another), bound to the candidate build and environment. Receipt
     sources under refused directories (stale V2/receipts, R4 canary/Gate-A stores, failed attempts) are refused;
  4. real offline admission over that bundle (receipt load against the expected binding, live.LoadConfig, the scenario
     built exactly as arena-gate run|scenario builds it, Registry.AdmitPlan, world/capacity/trace contract, catalogue
     topology requirements) - the admitted plan's faults must be exactly the launch roots, the world the planned one;
  5. os.execv's the candidate `arena-gate run|scenario ...`: same PID and process group.
Any refusal exits 4 before any Kubernetes call. Usage: launch_v2.py LAUNCH.json"""
import hashlib, json, os, shutil, stat, subprocess, sys

L = json.load(open(sys.argv[1]))


def sha(p): return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def refuse(msg):
    print('LAUNCH_V2_REFUSED: ' + msg, flush=True)
    sys.exit(4)


def params_of(receipt):
    return {p['name']: p['value'] for p in receipt.get('params', [])}


for k in ('arena_gate', 'admit_tool', 'targets'):
    if sha(L[k]) != L[k + '_sha256']:
        refuse('%s identity mismatch' % k)
roots = L['roots']
T = json.load(open(L['targets']))
faults = T['episode']['faults']
if sorted(faults) != sorted(r['actuator'] for r in roots):
    refuse('targets name %r, launch roots %r' % (sorted(faults), [r['actuator'] for r in roots]))
for r in roots:
    f = faults[r['actuator']]
    if (f['service'], f.get('slot', ''), f['params']) != (r['service'], r['slot'], r['params']):
        refuse('targets binding for %s is %r, launch root %r' % (r['actuator'], (f['service'], f.get('slot', ''), f['params']), (r['service'], r['slot'], r['params'])))
if T['episode']['world'] != L['expected_world']:
    refuse('targets world block is not the planned candidate world')

# ---- receipt bundle: fresh, private, byte-identical copies of the pinned receipts ----
bd = L['receipt_bundle_dir']
if not (os.path.isabs(bd) and os.path.normpath(bd) == bd and bd.startswith(L['evidence_root'] + os.sep)):
    refuse('receipt bundle %r is not inside this attempt\'s evidence root' % bd)
if os.path.lexists(bd):
    refuse('receipt bundle %r already exists (an attempt is never reused)' % bd)
by_actuator = {r['actuator']: r for r in roots}
if sorted(x['actuator'] for x in L['receipts']) != sorted(by_actuator):
    refuse('pinned receipts %r do not cover exactly the launch roots' % sorted(x['actuator'] for x in L['receipts']))
for x in L['receipts']:
    src = x['source_path']
    if os.path.realpath(src) != src or os.path.basename(src) != x['actuator'] + '.json':
        refuse('receipt source %r is not a canonical <actuator>.json path' % src)
    for bad in L['refused_receipt_dirs']:
        if os.path.realpath(os.path.dirname(src)) == os.path.realpath(bad):
            refuse('receipt source %r is in a refused receipt directory' % src)
    if sha(src) != x['sha256']:
        refuse('receipt SHA-256 mismatch for %s' % x['actuator'])
    rc = json.load(open(src))
    r = by_actuator[x['actuator']]
    if rc.get('result') != 'QUALIFIED' or rc.get('actuator_id') != x['actuator']:
        refuse('%s receipt is not a QUALIFIED receipt of this actuator' % x['actuator'])
    if params_of(rc) != r['params'] or x['params'] != r['params']:
        refuse('%s receipt qualifies parameters %r, the episode root needs %r' % (x['actuator'], params_of(rc), r['params']))
    if (rc.get('qualification_episode_id'), rc.get('target_ref'), rc.get('provider_kind')) != (x['attempt_id'], x['target_ref'], r['kind']):
        refuse('%s receipt attempt/target/kind %r is not the pinned Gate-A attempt %r' % (x['actuator'], (rc.get('qualification_episode_id'), rc.get('target_ref'), rc.get('provider_kind')),
                                                                                   (x['attempt_id'], x['target_ref'], r['kind'])))
    if (x['gate_service'], x['gate_slot']) != (r['service'], r['slot']):
        refuse('%s was qualified on %s/%s, the episode root is %s/%s' % (x['actuator'], x['gate_service'], x['gate_slot'], r['service'], r['slot']))
    b, e = rc['binding'], L['expected_binding']
    if (b['build']['executable_sha256'], b['build']['vcs_revision'], b['build']['vcs_modified'], b['environment']['kube_context'], b['environment']['cluster_uid']) != \
            (e['executable_sha256'], e['vcs_revision'], False, e['kube_context'], e['cluster_uid']):
        refuse('%s receipt does not bind the candidate build and environment' % x['actuator'])
os.mkdir(bd, 0o700)
st = os.lstat(bd)
if not stat.S_ISDIR(st.st_mode) or os.path.islink(bd) or (st.st_mode & 0o777) != 0o700:
    refuse('receipt bundle is not a private real directory')
for x in L['receipts']:
    dst = os.path.join(bd, x['actuator'] + '.json')
    shutil.copyfile(x['source_path'], dst)
    os.chmod(dst, 0o400)
    if sha(dst) != x['sha256']:
        refuse('bundle copy of %s is not byte-identical' % x['actuator'])
if sorted(os.listdir(bd)) != sorted(x['actuator'] + '.json' for x in L['receipts']):
    refuse('receipt bundle holds unexpected files')
print('RECEIPT_BUNDLE_READY %s' % json.dumps({'dir': bd, 'receipts': {x['actuator']: x['sha256'] for x in L['receipts']}}), flush=True)

# ---- real offline admission over the bundle ----
spec = {'receipt_dir': bd, 'targets': L['targets'], 'command': L['command'], 'binding': L['expected_binding']}
sp = os.path.join(L['evidence_root'], 'ADMISSION-SPEC.json')
if os.path.lexists(sp):
    refuse('admission spec already exists (an attempt is never reused)')
with open(sp, 'x') as f:
    json.dump(spec, f, indent=1)
p = subprocess.run([L['admit_tool'], 'admit', sp], capture_output=True, text=True, timeout=180)
print(p.stdout, flush=True)
try:
    v = json.loads(p.stdout)
except ValueError:
    refuse('admission output unreadable: ' + p.stderr[-300:])
if p.returncode != 0 or v.get('result') != 'ADMITTED' or sorted(v.get('receipts_qualified') or []) != sorted(by_actuator) or v.get('receipts_rejected'):
    refuse('real admission refused: %s' % (v.get('error') or v.get('receipts_rejected')))
planned = [(f['fault_id'], f['service'], f['slot'], f['params']) for f in v['scenario']['faults']]
wanted = [(r['actuator'], r['service'], r['slot'], r['params']) for r in roots]
if planned != wanted:
    refuse('admitted plan faults %r are not the launch roots %r' % (planned, wanted))
if v['world']['bundle'] != L['expected_world_bundle_sha256']:
    refuse('world bundle %s is not the planned candidate world' % v['world']['bundle'])
argv = [L['arena_gate']] + L['command'][:2] + [bd, L['episode_id'], str(L['episode_seed'])] + L['command'][2:]
print('LAUNCH_V2_ADMITTED %s' % json.dumps({'stage': L['stage'], 'scenario': v['scenario']['id'], 'faults': planned, 'world': v['world']['bundle'], 'argv': argv[1:]}), flush=True)
os.execv(L['arena_gate'], argv)
