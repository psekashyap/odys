#!/bin/bash
# HUMAN-ONLY. Run this yourself (the operator) to adopt the DC-1 v2 compound-recovery evaluator extension; an agent must never
# run it against the real store.
#
# Adopts odys.factory.v2.compound-recovery.dc1v2.v1 revision r2 for exactly V2-DC-1:F02>F01/v2 (E4/v11 behind the pre-injection
# gate of release 72427b7, f38adc38 or 3f5b8d5f; r2 = the rebind + the 3f5b8d5f port (branch factory-port-3f5b8d5f); the r1
# record stays
# pre-injection gate; FACTORY diagnostic recovery credit; not QUALIFY qualification, not training eligibility). It:
#   - recomputes the contract, extension-module, base r2-module, seal-module and gate-verifier-module hashes from the checkout
#     and refuses unless they equal the reviewed values pinned below (docs/factory-v2/COMPOUND-RECOVERY-EVAL-DC1V2.md);
#   - requires your name and an explicit decision: exactly ADOPT, or your own full decision text that contains the contract
#     sha256 below (anything else is refused);
#   - refuses a symlinked (or non-directory) approved/, then writes approved/EVAL-COMPOUND-RECOVERY-DC1V2-R2.ADOPTED.json
#     write-once 0444 (O_EXCL | O_NOFOLLOW; refuses if it exists);
#   - then runs the extension's own adoption_status(); it exits non-zero unless that says adopted True.
# It never touches approved/EVAL-COMPOUND-RECOVERY-V1.ADOPTED.json (the r2 adoption crediting IC-2v2, DC-2v2, QW-1v2).
# Any later edit to the extension, to compound_recovery.py (r2), seal.py or executor_config.py invalidates the adoption
# automatically (fail closed).
# ODYS_FACTORY_STORE / ODYS_REPO override the store and checkout (default ~/factory-store, ~/odys) for a scratch-store test only.
set -euo pipefail
S=${ODYS_FACTORY_STORE:-$HOME/factory-store}
REPO=${ODYS_REPO:-$HOME/odys}
A=$S/approved/EVAL-COMPOUND-RECOVERY-DC1V2-R2.ADOPTED.json
CONTRACT=60feb42105ccc4e8d5217403aa5ed6dee9f93f7088740e2fbf59b91501358142
MODULE=06fc4491551cc97cd2a8c97a803552d8f23cf4cebdc789dbb308e51cfd799625
BASE=658969710867ee06448d0d2af626bd54a2b7ac4a51c64fbd30d9db6d4e4798a1
SEAL=a4cccd93423045a90ddc7b9c80c7a1df5898a0c00c481a3e9f525953ce6cb089
GATE=427d2592da5134712d85aa46a0032130c63453dff7d3af25a414625a60f3846a
echo "Adopting odys.factory.v2.compound-recovery.dc1v2.v1 r2 for V2-DC-1:F02>F01/v2"
echo "  contract  $CONTRACT"; echo "  module    $MODULE"; echo "  base (r2) $BASE"
echo "  seal.py   $SEAL"; echo "  gate      $GATE"
echo "  store     $S"
echo "  checkout  $(git -C "$REPO" rev-parse HEAD)"
read -r -p "Your name (operator): " WHO
read -r -p "Decision: type ADOPT, or your own full decision text containing the contract sha256: " TXT
cd "$REPO/ops/factory"
python3 -I -B - "$S" "$A" "$WHO" "$TXT" "$CONTRACT" "$MODULE" "$BASE" "$SEAL" "$GATE" <<'PY'
import datetime as d, json, os, stat, sys
sys.path.insert(0, '.')
from v2.evaluator import compound_recovery_dc1 as c
store, a, who, txt, want_c, want_m, want_b, want_s, want_g = sys.argv[1:10]


def no(why):
    sys.exit('refused: ' + why)


if not who.strip():
    no('an operator name is required')
txt = txt.strip()
if not txt:
    no('an explicit decision is required (ADOPT, or your own full text)')
if txt != 'ADOPT' and want_c not in txt:
    no('the decision must be exactly ADOPT, or a full decision text that contains the contract sha256 %s' % want_c)
got = (c.CONTRACT_SHA256, c.module_sha256(), c.base_module_sha256(), c.seal_module_sha256(), c.gate_module_sha256())
want = (want_c, want_m, want_b, want_s, want_g)
if got != want:
    no('the checkout is not the reviewed evaluator: contract/module/base/seal/gate %s, reviewed %s' % (got, want))
if c.CONTRACT['contract_revision'] != 'r2':
    no('the checkout is revision %r, not r2' % c.CONTRACT['contract_revision'])
try:
    ap = os.lstat(os.path.join(store, 'approved'))
except OSError:
    no('%s has no approved/ directory' % store)
if not stat.S_ISDIR(ap.st_mode):
    no('%s/approved is not a real directory (a symlinked approved/ is refused)' % store)
now = d.datetime.now(d.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
rec = {'schema': c.CONTRACT['adoption']['schema'], 'decision': c.CONTRACT['adoption']['decision'],
       'contract_id': c.CONTRACT['contract_id'], 'contract_revision': c.CONTRACT['contract_revision'],
       'contract_sha256': want_c, 'module_sha256': want_m, 'base_module_sha256': want_b, 'seal_module_sha256': want_s,
       'gate_module_sha256': want_g,
       'scenarios': sorted(c.CONTRACT['scenarios']), 'approver': who.strip(), 'approver_is_human': True, 'adopted_at': now,
       'decision_text': ('I adopt %s revision r2 (contract %s) as the pre-registered FACTORY recovery evaluator for DC-1v2 '
                         '(V2-DC-1:F02>F01/v2, E4/v11 behind the pre-injection gate of release 72427b7, f38adc38 or 3f5b8d5f). Recovery is credited '
                         'only on its PASS. This is not QUALIFY qualification or training eligibility.'
                         % (c.CONTRACT['contract_id'], want_c)) if txt == 'ADOPT' else txt,
       'recorded_by': '%s (operator; adopted interactively with ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh)' % who.strip()}
try:
    fd = os.open(a, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
except FileExistsError:
    no('%s already exists: an adoption is written once and never overwritten' % a)
os.write(fd, (json.dumps(rec, indent=1, sort_keys=True) + '\n').encode())
os.close(fd)
print('wrote', a, 'at', now)
st = c.adoption_status(store)
print('adoption_status: adopted', st['adopted'], st['problems'] or '')
if st['adopted'] is not True:
    sys.exit('NOT ADOPTED: the record %s was written but adoption_status refuses it: %s' % (a, st['problems']))
PY
