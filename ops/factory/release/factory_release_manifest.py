"""The factory release provenance manifest (SEAL-V1 item 1; D3 final verification section 5 item 1, closure section 4 item 1).

  factory_release_manifest.py generate <out.json> --test-run <TEST-RUN.json> [--release-id <ID>] [--c13-release <RELEASE.json>]
        read-only over the repository, tools/, approved/, factory/ and the C12 build; writes <out.json> (UNSIGNED) and
        <out>.GO.input.DRAFT.json (a draft adoption GO naming the manifest by sha256; only the operator fills and confirms it).
  factory_release_manifest.py verify <manifest.json> [--go <GO.json>] [--installed]
        re-derives every pin from disk; exit 0 only if nothing drifted. --go: the GO is a human go-record that names exactly this
        manifest (decisions.release_manifest_sha256) with no draft placeholder. --installed: every installable factory tool's
        installed copy under tools/ equals the manifest (the post-install check).

The manifest pins, in one record (schema day9.factory.release-manifest.v1):
  factory_tools      every file under ops/factory/ by sha256, with its install target (a .py of records/ supervisor/ dataset/
                     preseed/ preflight/ readiness/ traffic/ inventory/ tests/ installs FLAT as tools/<name>.py, which is the layout
                     the tools assume: each loads its siblings from its own directory) and the installed copy's sha256;
  preseed_gate       the gate tool, its two Go binaries under tools/lr-preseed-build/bin by sha256 (= the gate's own pins = the
                     repository's preseed/BINARIES.sha256) and the adoption GO that adopted them;
  c12_release        approved/C12/RELEASE.json by sha256 and every binary, tool and the runtime image it names, re-hashed;
  test_run           the recorded staged test run (tests/run_staged.py TEST-RUN.json) by sha256, bound to these exact tool bytes;
  operator_records   every approved/GO-*.json (approver, time, decision) and the adopted records by sha256;
  disclosures        factory/disclosures/*.json and the staged ops/factory/disclosures/*.json by sha256;
  tool_provenance    the historical supervisor versions (provenance/verify_tool_provenance.py);
  c13_release        (C13 integration; with --c13-release, or approved/C13/RELEASE.json when it exists) the C13 release record by
                     sha256 and every binary, Go helper (as built and at its install target), the runtime image and the factory tools
                     it pins, re-hashed; the C13 gate lr_preseed_feasibility_c13.py staged and installed;
  install_layout     the layout caveat: test_factory_plan_adopt P1 compares against factory/tool-snapshots/pre-preseed-gate-v1/
                     factory_plan.py when it exists (the installed planner is the PRESEED planner after adoption).
PRODUCTION-V1.1 (appended): a manifest with --release-id FACTORY-RELEASE-PROD-V1.1 is adopted only by a GO under the Production V1.1
delegation (51c56318, U-rows of proposals/PRODUCTION-V1.1/DECISIONS.md) with >= 1 NO BLOCKER review; pv1_install.py installs it with its
own record factory/SUPERSESSION-PV11-INSTALL.json, checked by verify_protected_state_pv11.py against the V1.1 start baseline.
PRODUCTION-V1.1-G3 (appended): a manifest with --release-id FACTORY-RELEASE-PROD-V1.1-G3 (the pin-only release of grant PV1-G3) is adopted
only by a GO under the PV1-G3 Command Center delegation (go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-PV1-G3-GRANT.verbatim.md f5eec477,
U-rows of proposals/PRODUCTION-V1.1/DECISIONS.md) with >= 1 NO BLOCKER review; pv1_install.py installs it with its own record
factory/SUPERSESSION-PV11G3-INSTALL.json, checked by verify_protected_state_pv11g3.py against the G3 start baseline.
AUTONOMY-V1 (appended, R-3a): a manifest with --release-id FACTORY-RELEASE-AUTONOMY-V1 is adopted only by a GO under the R-3 Command Center
installation delegation (go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3-INSTALL.verbatim.md e3c503a1) carrying its R-3a amendment
(go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3A.verbatim.md abfc8363), U-rows of proposals/PRODUCTION-V1.1/DECISIONS.md and >= 1
NO BLOCKER review (each named review file begins "VERDICT: NO BLOCKER" and at least one names the release commit), whose
decisions.release_commit is the manifest's full-sha head (generated clean under ops/factory), descending from a7ec759 with every change since
it (renames as delete + add) under ops/factory/release/ or a tests/ test_*.py / run_staged.py; pv1_install.py installs it with its own record factory/SUPERSESSION-AUTONOMY-V1-INSTALL.json,
checked by verify_protected_state_autonomy_v1.py against the AUTONOMY-V1 start baseline.
AUTONOMY-V1 R-5 (appended): a manifest with --release-id FACTORY-RELEASE-AUTONOMY-V1-R5 is adopted only by a DELEGATED GO of a verbatim
Command Center installation message go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-*R5*INSTALL*.verbatim.md (with its receipt) that names the
release id, the release commit, the manifest sha256 and the freshness policy the commit makes active, with the R-5 authorization (68757293)
and parallel directive (9a3b9c68) as its exact scope, U-rows and >= 2 NO BLOCKER reviews each naming the release commit in full; the commit
is the manifest's clean head, descending from d079b78 with every change since it in the R-5 file set (R5_SOURCE_FILES, ops/factory/release/,
tests/ test_*.py / r5_replay_harness.py / run_staged.py); pv1_install.py installs it with its own record
factory/SUPERSESSION-AUTONOMY-V1-R5-INSTALL.json, checked by verify_protected_state_autonomy_v1_r5.py against the R-5 start baseline.
X32 (appended): a manifest with --release-id FACTORY-RELEASE-X32 is adopted only by a DELEGATED GO of a verbatim Command Center
installation message go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-*X32*INSTALL*.verbatim.md (with its receipt) carrying exactly one line
"INSTALL: FACTORY-RELEASE-X32 <release commit> <manifest sha256> FRESHNESS-POLICY-V1", with the X32 autonomous-closure message (430caec9) as
its exact scope, U-rows and >= 1 NO BLOCKER review naming the release commit in full; the commit is the manifest's clean head, descending
from the installed R-5 release ece630c with every change since it in the X32 file set (X32_SOURCE_FILES, ops/factory/release/, tests/
test_*.py / r5_replay_harness.py / run_staged.py); pv1_install.py installs it with its own record factory/SUPERSESSION-X32-INSTALL.json,
checked by verify_protected_state_x32.py against the X32 start baseline.
PRODUCTION-V1 (appended): a manifest with --release-id FACTORY-RELEASE-PROD-V1 is adopted only by a GO under the Production V1 delegation
(go-inputs/OPERATOR-MESSAGE-DAY9-PRODUCTION-V1.verbatim.md 629fb8d7, V-number decisions) with >= 1 NO BLOCKER review; the C13 and C14
delegations are refused for it, and every other release id keeps its rule unchanged.
A manifest is a statement of exact bytes; it is not an authorization. It becomes the factory release record only when a human GO
(go-record.v1, approver_is_human true, decisions.decision ADOPT_RELEASE) names its sha256, and verify --go checks that binding.
"""
import datetime, glob, hashlib, json, os, re, subprocess, sys

H = os.path.expanduser('~')
N = H + '/day9-ops/nine-family-v1'
LR = N + '/LOCAL-RESEARCH-V1'
TOOLS = LR + '/tools'
APPROVED = LR + '/approved'
FACTORY = LR + '/factory'
REPORTS_BASE = LR   # R-5: bound reviews live under LR/REPORTS-*/
C12_BUILD = N + '/build/970428482ea6'
HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.environ.get('DAY9_FACTORY_REPO') or os.path.abspath(os.path.join(HERE, '..', '..', '..'))
SCHEMA = 'day9.factory.release-manifest.v1'
FLAT_DIRS = ('records', 'supervisor', 'dataset', 'preseed', 'preflight', 'readiness', 'traffic', 'inventory', 'tests', 'admission')
PRE_GATE_PLANNER = FACTORY + '/tool-snapshots/pre-preseed-gate-v1/factory_plan.py'
INSTALL_CAVEAT = ('Staged files live under ops/factory/<area>/; installed tools live flat in LOCAL-RESEARCH-V1/tools/ and load their siblings '
                  'from their own directory (factory_plan.HERE, lr_preseed_feasibility.HERE, arena_factory.DS_TOOLS). tests/run_staged.py '
                  'reproduces that layout in a scratch stage. test_factory_plan_adopt P1 compares the planner rule text against the pre-gate '
                  'snapshot factory/tool-snapshots/pre-preseed-gate-v1/factory_plan.py when present (comparing against the installed planner '
                  'failed by install layout only once the PRESEED planner was installed).')


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def sha(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def ref(p):
    return {'path': p, 'sha256': sha(p) if os.path.isfile(p) else None}


def git(repo, *a):
    r = subprocess.run(['git', '-C', repo] + list(a), capture_output=True, text=True)
    return r.stdout.strip() if r.returncode == 0 else None


def import_map(repo):
    """repo-relative path -> installed source path, from the byte-identical import record (IMPORT-MANIFEST.sha256)."""
    out = {}
    p = repo + '/ops/factory/IMPORT-MANIFEST.sha256'
    if os.path.isfile(p):
        for l in open(p):
            m = re.match(r'^[0-9a-f]{64}  (\S+)  <=  (\S+)$', l.strip())
            if m:
                out[m.group(1)] = os.path.normpath(m.group(2).replace('~', H, 1))
    return out


REPO_ONLY = ('ops/factory/tests/run_staged.py',)   # runs from the repository (it builds the stage); never installed


def install_target(rel, imp):
    if rel in imp:
        return imp[rel]
    if rel in REPO_ONLY:
        return None
    parts = rel.split('/')
    if len(parts) == 4 and parts[:2] == ['ops', 'factory'] and parts[2] in FLAT_DIRS and parts[3].endswith('.py'):
        return TOOLS + '/' + parts[3]
    if len(parts) == 4 and parts[:3] == ['ops', 'factory', 'records'] and parts[3].endswith('.json'):   # C13: planner data (p3_d10_rho.json)
        return TOOLS + '/' + parts[3]
    if rel == 'ops/factory/supervisor/pv1':   # PRODUCTION-V1: the operator wrapper installs flat as tools/pv1 (run as `bash tools/pv1 ...`)
        return TOOLS + '/pv1'
    if rel.startswith('ops/factory/disclosures/') and rel.endswith('.json'):
        return FACTORY + '/disclosures/' + os.path.basename(rel)
    if rel.startswith('ops/factory/provenance/tool-snapshots/'):
        return FACTORY + '/tool-snapshots/' + os.path.basename(rel)
    return None


def factory_tools(repo):
    imp = import_map(repo)
    out = {}
    for p in sorted(glob.glob(repo + '/ops/factory/**/*', recursive=True)):
        if not os.path.isfile(p) or '/__pycache__/' in p:
            continue
        rel = os.path.relpath(p, repo)
        tgt = install_target(rel, imp)
        isha = sha(tgt) if tgt and os.path.isfile(tgt) else None
        out[rel] = {'sha256': sha(p), 'install_target': tgt, 'installed_sha256': isha,
                    'installed_equal': (isha == sha(p)) if tgt else None}
    for p in sorted(glob.glob(repo + '/docs/day9/factory/**/*', recursive=True)):
        if not os.path.isfile(p):
            continue
        rel = os.path.relpath(p, repo)
        out[rel] = {'sha256': sha(p), 'install_target': imp.get(rel), 'installed_sha256': sha(imp[rel]) if imp.get(rel) and os.path.isfile(imp[rel]) else None,
                    'installed_equal': (sha(imp[rel]) == sha(p)) if imp.get(rel) and os.path.isfile(imp[rel]) else None}
    return out


def preseed_gate(repo):
    gate = TOOLS + '/lr_preseed_feasibility.py'
    staged = repo + '/ops/factory/preseed/lr_preseed_feasibility.py'
    src = open(staged).read()
    pins = {n: re.search(r"^%s = '([0-9a-f]{64})'" % k, src, re.M).group(1) for n, k in (('lr-kafka-feasible', 'KAFKA_SHA'), ('lr-preseed-go', 'GO_SHA'))}
    sums = {}
    bs = repo + '/ops/factory/preseed/BINARIES.sha256'
    for l in open(bs):
        if l.strip():
            s_, p_ = l.split()
            sums[p_] = s_
    bins = {}
    for n in ('lr-kafka-feasible', 'lr-preseed-go'):
        p = TOOLS + '/lr-preseed-build/bin/' + n
        bins[n] = {'path': p, 'sha256': sha(p) if os.path.isfile(p) else None, 'gate_pin': pins[n], 'binaries_sha256_file': sums.get('bin/' + n)}
    go = APPROVED + '/GO-PRESEED-GATE-V1-ADOPT.json'
    g = json.load(open(go))
    return {'tool': {'staged': os.path.relpath(staged, repo), 'staged_sha256': sha(staged), 'installed': gate, 'installed_sha256': sha(gate)},
            'binaries': bins, 'binaries_sha256_file': {'path': os.path.relpath(bs, repo), 'sha256': sha(bs)},
            'arena_factory_production': {'path': C12_BUILD + '/out-a/bin/arena-factory-production',
                                         'sha256': sha(C12_BUILD + '/out-a/bin/arena-factory-production')},
            'adoption_go': dict(ref(go), files=g['decisions'].get('files'), binaries=g['decisions'].get('binaries'),
                                installed_equal_adopted={f: (sha(TOOLS + '/' + f) == s_) for f, s_ in (g['decisions'].get('files') or {}).items()})}


def image_id(refname):
    r = subprocess.run(['docker', 'image', 'inspect', refname, '--format', '{{.Id}}'], capture_output=True, text=True)
    return r.stdout.strip() if r.returncode == 0 else None


def c12_release():
    rp = APPROVED + '/C12/RELEASE.json'
    rel = json.load(open(rp))
    bins = {n: {'path': C12_BUILD + '/out-a/bin/' + n, 'pinned': s_, 'sha256': sha(C12_BUILD + '/out-a/bin/' + n) if os.path.isfile(C12_BUILD + '/out-a/bin/' + n) else None}
            for n, s_ in sorted(rel['binaries'].items())}
    tools = {n: {'path': TOOLS + '/lr-c12-build/bin/' + n, 'pinned': s_, 'sha256': sha(TOOLS + '/lr-c12-build/bin/' + n) if os.path.isfile(TOOLS + '/lr-c12-build/bin/' + n) else None}
             for n, s_ in sorted(rel['tools'].items())}
    return {'record': ref(rp), 'revision': rel['revision'], 'binaries': bins, 'tools': tools,
            'preflight': dict(rel['preflight'], current_sha256=sha(rel['preflight']['path'])),
            'runtime_image': {'ref': rel['runtime_image_ref'], 'pinned': rel['runtime_image_digest'], 'local_image_id': image_id(rel['runtime_image_ref'])},
            'q01_v2': ref(APPROVED + '/C12/Q01-V2-TOLERANCES.json'), 'source_manifest': ref(APPROVED + '/C12/SOURCE-MANIFEST-970428482ea6.sha256'),
            'preflight_adoption': ref(APPROVED + '/C12/PREFLIGHT-ADOPTION.json')}


C13_DELEGATION = {'path': 'go-inputs/OPERATOR-MESSAGE-C13-DELEGATED-AUTHORIZATION.verbatim.md',
                  'sha256': '1ffdb3fe180dadc69b2657a48496f49c97e877c945b5d3b57ff3ad20f5249915'}


# C14 integration (release review B-1): the C14 factory-tools adoption GO is a record of the bounded C14 delegation (75814c72, decision X11),
# never of the exhausted C13 one; it is verified with factory_release_c14.c14_delegation_problems plus its NO BLOCKER review(s).
C14_RELEASE_IDS = ('FACTORY-RELEASE-C14',)


def is_c14(m):
    return (m or {}).get('release_id') in C14_RELEASE_IDS


# PRODUCTION-V1 integration: the DAY9-PRODUCTION-V1 factory-tools adoption GO is a record of the Production V1 delegation (629fb8d7,
# decisions V<n> of proposals/PRODUCTION-V1/DECISIONS.md), never of the exhausted C13 one or the bounded C14 one, plus >= 1 NO BLOCKER review.
PV1_RELEASE_IDS = ('FACTORY-RELEASE-PROD-V1',)
PV1_DELEGATION = {'path': 'go-inputs/OPERATOR-MESSAGE-DAY9-PRODUCTION-V1.verbatim.md',
                  'sha256': '629fb8d7c5dbbf82012676904ae48d3b09c88492784e14990008e4addb29dd8e'}
PV1_DECISIONS = LR + '/proposals/PRODUCTION-V1/DECISIONS.md'
PV1_APPROVER_DISCLOSURE = ('DELEGATED: approved_by names the operator who authorized DAY9-PRODUCTION-V1 in '
                           'go-inputs/OPERATOR-MESSAGE-DAY9-PRODUCTION-V1.verbatim.md (sha256 629fb8d7); that operator did not confirm this record; '
                           'approver_is_human refers to that authorizing human only (proposals/PRODUCTION-V1/DECISIONS.md)')


def is_pv1(m):
    return (m or {}).get('release_id') in PV1_RELEASE_IDS


# PRODUCTION-V1.1: the factory-tools adoption GO of FACTORY-RELEASE-PROD-V1.1 is a record of the Production V1.1 delegation only
# (go-inputs/OPERATOR-MESSAGE-PRODUCTION-V1.1.verbatim.md 51c56318, decisions U<n> of proposals/PRODUCTION-V1.1/DECISIONS.md), never of the
# Production V1, C13 or C14 ones, plus >= 1 NO BLOCKER review.
PV11_RELEASE_IDS = ('FACTORY-RELEASE-PROD-V1.1',)
PV11_DELEGATION = {'path': 'go-inputs/OPERATOR-MESSAGE-PRODUCTION-V1.1.verbatim.md',
                   'sha256': '51c56318d35e4bacc0c27f41619ae20e26cd85cf9d1bda9640c48d0475c024d2'}
PV11_DECISIONS = LR + '/proposals/PRODUCTION-V1.1/DECISIONS.md'
PV11_APPROVER_DISCLOSURE = ('DELEGATED: approved_by names the operator who authorized PRODUCTION-V1.1 in '
                            'go-inputs/OPERATOR-MESSAGE-PRODUCTION-V1.1.verbatim.md (sha256 51c56318); that operator did not confirm this record; '
                            'approver_is_human refers to that authorizing human only (proposals/PRODUCTION-V1.1/DECISIONS.md)')


def is_pv11(m):
    return (m or {}).get('release_id') in PV11_RELEASE_IDS


# PRODUCTION-V1.1-G3: the factory-tools adoption GO of FACTORY-RELEASE-PROD-V1.1-G3 (the pin-only release of grant PV1-G3, decision U21) is a
# record of the PV1-G3 Command Center delegation only (f5eec477, decisions U<n> of the same log), never of 51c56318 or any earlier one.
PV11G3_RELEASE_IDS = ('FACTORY-RELEASE-PROD-V1.1-G3',)
PV11G3_DELEGATION = {'path': 'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-PV1-G3-GRANT.verbatim.md',
                     'sha256': 'f5eec477c1ed0a2e26b971b1d0be038d2ad45dc5395e7a857c42d9644873c936'}
PV11G3_APPROVER_DISCLOSURE = ('DELEGATED: approved_by names the operator who authorized the PV1-G3 release and preparation in '
                              'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-PV1-G3-GRANT.verbatim.md (sha256 f5eec477); that operator did not '
                              'confirm this record; approver_is_human refers to that authorizing human only (proposals/PRODUCTION-V1.1/DECISIONS.md)')


def is_pv11g3(m):
    return (m or {}).get('release_id') in PV11G3_RELEASE_IDS


# AUTONOMY-V1 (R-3 / R-3a): the factory-tools adoption GO of FACTORY-RELEASE-AUTONOMY-V1 is a record of the R-3 Command Center installation
# message (e3c503a1) only, carrying its R-3a release-integration amendment (abfc8363, which authorizes the new reviewed source SHA on top of
# the R-2 candidate a7ec759), decisions U<n> of proposals/PRODUCTION-V1.1/DECISIONS.md, >= 1 NO BLOCKER review (the files themselves begin
# "VERDICT: NO BLOCKER"; one names the release commit), and a source binding: the GO names the manifest's own clean head, which descends from
# a7ec759 and changes nothing since it outside ops/factory/release/ and the tests/ test_*.py / run_staged.py.
AUTONOMY_V1_RELEASE_IDS = ('FACTORY-RELEASE-AUTONOMY-V1',)
AUTONOMY_V1_DELEGATION = {'path': 'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3-INSTALL.verbatim.md',
                          'sha256': 'e3c503a104b35778ab21bfe1417f15ec3d711791d5584f716e939f07b1a78915'}
AUTONOMY_V1_AMENDMENT = {'path': 'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3A.verbatim.md',
                         'sha256': 'abfc83635988625e389242e243453a1080004d65f454542011646162e6f7064e'}
AUTONOMY_V1_BASE = 'a7ec7591c48c5c615b134ff1730fee6ceb067687'   # the R-2 final candidate named by the R-3 message
AUTONOMY_V1_SOURCE_SCOPE = ('ops/factory/release/', 'ops/factory/tests/')   # R-3a: the only paths that may differ from AUTONOMY_V1_BASE
AUTONOMY_V1_APPROVER_DISCLOSURE = ('DELEGATED: approved_by names the operator who authorized the FACTORY-RELEASE-AUTONOMY-V1 installation in '
                                   'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3-INSTALL.verbatim.md (sha256 e3c503a1) and its '
                                   'release integration in go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3A.verbatim.md (sha256 abfc8363); '
                                   'that operator did not confirm this record; approver_is_human refers to that authorizing human only '
                                   '(proposals/PRODUCTION-V1.1/DECISIONS.md)')


def is_autonomy_v1(m):
    return (m or {}).get('release_id') in AUTONOMY_V1_RELEASE_IDS


def autonomy_v1_delegation_problems(go, lr=LR, decisions_log=None):
    """pv1_delegation_problems with the R-3 delegation, U-number rows and the AUTONOMY-V1 disclosure, plus the R-3a amendment exactly
    AUTONOMY_V1_AMENDMENT (re-hashed); [] = valid."""
    why = pv1_delegation_problems(go, lr, decisions_log or PV11_DECISIONS, delegation=AUTONOMY_V1_DELEGATION,
                                  disclosure=AUTONOMY_V1_APPROVER_DISCLOSURE, id_re=r'U\d+', label='AUTONOMY-V1 R-3')
    if not isinstance(go, dict):
        return why
    a = go.get('delegation_amendment') or {}
    if a != AUTONOMY_V1_AMENDMENT:
        why.append('delegation_amendment %r is not exactly the R-3a amendment %s' % (a, AUTONOMY_V1_AMENDMENT))
    else:
        p = os.path.join(lr, a['path'])
        if not os.path.isfile(p) or sha(p) != a['sha256']:
            why.append('the amendment message %s is missing or not its sha256' % p)
    return why


AUTONOMY_V1_TESTS_RE = r'ops/factory/tests/(test_[A-Za-z0-9_]+\.py|run_staged\.py)'   # R-3a review MAJOR-1: tests/ installs flat into tools/


def autonomy_v1_source_problems(m, d):
    """Every reason the AUTONOMY-V1 GO decisions d do not bind the manifest m's source; [] = valid: decisions.release_commit is the manifest
    repository head (a full 40-hex sha), generated clean, descending from AUTONOMY_V1_BASE, and every path changed since it (renames listed
    as delete + add) lies under ops/factory/release/ or is a test_*.py / run_staged.py directly under ops/factory/tests/."""
    why, rep = [], (m or {}).get('repository') or {}
    repo, head = rep.get('path') or '', rep.get('head') or ''
    if not re.fullmatch(r'[0-9a-f]{40}', head) or (d or {}).get('release_commit') != head:   # review MINOR-3: no ref name or short sha
        why.append('decisions.release_commit %r is not the manifest repository head %r (a full 40-hex sha)' % ((d or {}).get('release_commit'), head))
    if rep.get('clean') is not True:
        why.append('the manifest was not generated from a clean repository')
    if not re.fullmatch(r'[0-9a-f]{40}', head) or git(repo, 'merge-base', '--is-ancestor', AUTONOMY_V1_BASE, head) is None:
        why.append('the release head %r does not descend from the reviewed candidate %s' % (head, AUTONOMY_V1_BASE))
    else:
        changed = git(repo, 'diff', '--no-renames', '--name-only', AUTONOMY_V1_BASE, head)   # review MAJOR-1: a rename counts at both paths
        if changed is None:
            why.append('the paths changed since %s cannot be listed' % AUTONOMY_V1_BASE)
        else:
            out = [p for p in changed.splitlines() if p and not (p.startswith(AUTONOMY_V1_SOURCE_SCOPE[0]) or re.fullmatch(AUTONOMY_V1_TESTS_RE, p))]
            if out:
                why.append('paths outside %s and the tests/ test_*.py / run_staged.py changed since %s: %s'
                           % (AUTONOMY_V1_SOURCE_SCOPE[0], AUTONOMY_V1_BASE[:12], ', '.join(out[:8])))
    return why


def autonomy_v1_review_problems(d):
    """R-3a review MAJOR-2: every review the AUTONOMY-V1 GO names must itself begin with the line `VERDICT: NO BLOCKER` (the file, not the GO's
    claim), and at least one of them must name decisions.release_commit in full: the independent delta review of the release commit; [] = valid."""
    why, rv, commit = [], (d or {}).get('reviews'), (d or {}).get('release_commit')
    files = [r['path'] for r in rv if isinstance(r, dict) and isinstance(r.get('path'), str) and os.path.isfile(r['path'])] if isinstance(rv, list) else []
    for p in files:
        with open(p, errors='replace') as f:
            first = f.readline().rstrip('\n')
        if not re.fullmatch(r'VERDICT: NO BLOCKER\b.*', first):
            why.append('review %s does not begin with "VERDICT: NO BLOCKER" (first line %r)' % (p, first[:80]))
    if not (isinstance(commit, str) and re.fullmatch(r'[0-9a-f]{40}', commit)
            and any(commit in open(p, errors='replace').read() for p in files)):
        why.append('no named review names the release commit %r (the independent delta review of the new source SHA)' % commit)
    return why


# AUTONOMY-V1 R-5 (the consolidated corrective release): the factory-tools adoption GO of FACTORY-RELEASE-AUTONOMY-V1-R5 is a DELEGATED record
# of a future Command Center installation message only. That message does not exist when this rule is written (R-5 stops at installation
# approval), so it is bound by content: a verbatim go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-*R5*INSTALL*.verbatim.md with its verbatim-save
# receipt, which names this release id, the release commit in full, the manifest sha256 in full and the freshness policy the release commit
# makes active (the operator's threshold decision). The R-5 authorization (68757293) and the parallel directive (9a3b9c68) are its scope,
# exactly. The GO also cites U-rows, the R-5 DELEGATED disclosure and >= 2 reviews (the independent engineering / safety and scientific /
# data-integrity reviews of the combined source): each named review file begins "VERDICT: NO BLOCKER" and names the release commit in full.
# Source binding: the release commit is the manifest's clean head, descends from the R-5 baseline d079b78 and changes nothing since it but
# the R-5 file set (R5_SOURCE_FILES, ops/factory/release/ and the tests/ test_*.py / r5_replay_harness.py / run_staged.py; renames count at
# both paths).
R5_RELEASE_IDS = ('FACTORY-RELEASE-AUTONOMY-V1-R5',)
R5_SCOPE = ({'path': 'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-R4-HALT-ACCEPTANCE-R5-AUTHORIZATION.verbatim.md',
             'sha256': '687572935fb444d2538f697fc2fe477a8a13657a610396337bab37a20a57d869'},
            {'path': 'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-R5-PARALLEL-MULTI-AGENT-DIRECTIVE.verbatim.md',
             'sha256': '9a3b9c685d471b5d17cfc57f91ad35b079b1feb2be4c7514d87d4a6c1ca14bdd'})
R5_BASE = 'd079b7870d42f3d5994a0f41449c97110d87c0e1'   # the R-5 baseline (0a14ff9 + the R-4 test-only re-anchor)
R5_INSTALL_LINE_RE = r'INSTALL: (FACTORY-RELEASE-[A-Z0-9.-]+) ([0-9a-f]{40}) ([0-9a-f]{64}) (FRESHNESS-POLICY-[A-Z0-9-]+)'
R5_INSTALL_MESSAGE_RE = r'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-[A-Z0-9-]*R5[A-Z0-9-]*INSTALL[A-Z0-9-]*\.verbatim\.md'
R5_SOURCE_FILES = ('ops/factory/supervisor/arena_factory.py', 'ops/factory/admission/lr_independent_eval.py',
                   'ops/factory/admission/lr_scrape_freshness.py', 'ops/factory/records/production_authority.py',
                   'ops/factory/records/autonomy_policy.py', 'ops/factory/records/FRESHNESS-POLICY-V1.json',
                   'ops/factory/records/FRESHNESS-POLICY-LEGACY-R4.json', 'ops/factory/dataset/lr_factory_integrity.py',
                   'ops/factory/dataset/d9_local_campaign.py')
R5_TESTS_RE = r'ops/factory/tests/(test_[A-Za-z0-9_]+\.py|run_staged\.py|r5_replay_harness\.py)'
R5_FRESHNESS_TOOL = 'ops/factory/admission/lr_scrape_freshness.py'
R5_APPROVER_DISCLOSURE = ('DELEGATED: approved_by names the operator who authorized the FACTORY-RELEASE-AUTONOMY-V1-R5 installation in the '
                          'verbatim Command Center installation message this record names (its release commit, manifest sha256 and freshness '
                          'policy), under the R-5 authorization (sha256 68757293) and the R-5 parallel directive (sha256 9a3b9c68); that '
                          'operator did not confirm this record; approver_is_human refers to that authorizing human only '
                          '(proposals/PRODUCTION-V1.1/DECISIONS.md)')


def is_autonomy_v1_r5(m):
    return (m or {}).get('release_id') in R5_RELEASE_IDS


def r5_active_policy(repo, head):
    """The freshness policy id the release commit makes active (lr_scrape_freshness.ACTIVE_POLICY at head), or None."""
    src = git(repo, 'show', '%s:%s' % (head, R5_FRESHNESS_TOOL)) if re.fullmatch(r'[0-9a-f]{40}', head or '') else None
    m = re.search(r"^ACTIVE_POLICY = '([A-Z0-9-]+)'", src or '', re.M)
    return m.group(1) if m else None


def r5_delegation_problems(go, m, lr=LR, decisions_log=None, x32=False):
    """Every reason an R-5 adoption GO is not a valid delegated record of an R-5 installation message for the manifest m; [] = valid.
    x32: the same rule for an X32 adoption GO (its message pattern, scope, disclosure, and the policy FRESHNESS-POLICY-V1)."""
    tag, short, msg_re, scope, disc, label, sdesc = (
        ('X32', 'X32', X32_INSTALL_MESSAGE_RE, X32_SCOPE, X32_APPROVER_DISCLOSURE, 'X32', 'the X32 autonomous-closure message') if x32 else
        ('R5', 'R-5', R5_INSTALL_MESSAGE_RE, R5_SCOPE, R5_APPROVER_DISCLOSURE, 'AUTONOMY-V1 R-5', 'the R-5 authorization and parallel directive'))
    if not isinstance(go, dict):
        return ['not a record']
    d = go.get('delegation') if isinstance(go.get('delegation'), dict) else {}
    shaped = (isinstance(d.get('path'), str) and re.fullmatch(msg_re, d['path']) is not None and isinstance(d.get('sha256'), str)
              and set(d) == {'path', 'sha256'})
    why = pv1_delegation_problems(go, lr, decisions_log or PV11_DECISIONS, delegation=d if shaped else {'path': None},
                                  disclosure=disc, id_re=r'U\d+', label=label)
    dec = go.get('decisions') or {}
    if not shaped:
        why.append('delegation %r is not a go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-*%s*INSTALL*.verbatim.md message by path and sha256' % (d, tag))
        return why
    if d['sha256'] in [s['sha256'] for s in scope]:
        why.append('the delegation is an %s scope message, not an installation message' % short)
    p = os.path.join(lr, d['path'])
    rp = p + '.receipt.json'
    try:
        rc = json.load(open(rp))
    except (OSError, ValueError):
        rc = None
    if not (isinstance(rc, dict) and rc.get('sha256') == d['sha256'] and rc.get('file') == os.path.basename(p)):
        why.append('the installation message has no verbatim-save receipt %s naming its sha256' % rp)
    text = open(p, errors='replace').read() if os.path.isfile(p) and sha(p) == d['sha256'] else ''
    rep = (m or {}).get('repository') or {}
    pol = r5_active_policy(rep.get('path') or '', rep.get('head') or '')
    if x32 and pol != X32_FRESHNESS_POLICY:   # X32 changes no freshness code: the release commit keeps the policy R-5 made active
        why.append('the release commit makes %r active, not %s (X32 changes no freshness code)' % (pol, X32_FRESHNESS_POLICY))
    # R-5 review M-1: the message installs exactly one release, by one structured line (a message that quotes several candidates by
    # substring never binds one): INSTALL: <release id> <release commit> <manifest sha256> <freshness policy id>
    lines = [l.strip() for l in text.splitlines() if l.strip().startswith('INSTALL:')]
    want = (m or {}).get('release_id'), dec.get('release_commit'), dec.get('release_manifest_sha256'), pol
    got = re.fullmatch(R5_INSTALL_LINE_RE, lines[0]) if len(lines) == 1 else None
    if got is None or got.groups() != want:
        why.append('the installation message does not carry exactly one line "INSTALL: %s %s %s %s" (it has %d INSTALL: line(s)%s)'
                   % (tuple(str(x) for x in want) + (len(lines), ': %r' % lines[:2] if lines else '')))
    sc = go.get('delegation_scope')
    if sc != [dict(s) for s in scope]:
        why.append('delegation_scope %r is not exactly %s %s' % (sc, sdesc, list(scope)))
    else:
        for s in scope:
            q = os.path.join(lr, s['path'])
            if not os.path.isfile(q) or sha(q) != s['sha256']:
                why.append('the %s scope message %s is missing or not its sha256' % (short, q))
    return why


R5_REVIEWS_NEEDED = 'the independent engineering / safety and scientific / data-integrity reviews'


def r5_review_problems(d, need=2, label='R-5', needed=R5_REVIEWS_NEEDED):
    """>= need (R-5: 2) distinct named reviews, each a file beginning "VERDICT: NO BLOCKER" that names the release commit in full (a NO
    BLOCKER verdict must apply to the combined source); [] = valid. The re-hash of each named review is c14_review_problems'."""
    why, rv, commit = [], (d or {}).get('reviews'), (d or {}).get('release_commit')
    files = sorted({r['path'] for r in rv if isinstance(r, dict) and isinstance(r.get('path'), str) and os.path.isfile(r['path'])}) if isinstance(rv, list) else []
    if len({sha(p) for p in files}) < need:   # R-5 review m-3: distinct bytes, not distinct paths
        why.append('the %s GO names %d distinct review file(s); it needs %s (>= %d)' % (label, len({sha(p) for p in files}), needed, need))
    for p in files:
        if os.path.islink(p) or os.stat(p).st_mode & 0o222 or not re.match(re.escape(REPORTS_BASE) + r'/REPORTS-[A-Za-z0-9._-]+/', os.path.abspath(p)):
            why.append('review %s is not a 0444 regular file under REPORTS-*/' % p)
        with open(p, errors='replace') as f:
            body = f.read()
        if not re.fullmatch(r'VERDICT: NO BLOCKER\b.*', body.split('\n', 1)[0]):
            why.append('review %s does not begin with "VERDICT: NO BLOCKER"' % p)
        if not (isinstance(commit, str) and re.fullmatch(r'[0-9a-f]{40}', commit) and commit in body):
            why.append('review %s does not name the release commit %r in full' % (p, commit))
    return why


def r5_source_problems(m, d, x32=False):
    """Every reason the R-5 GO decisions d do not bind the manifest m's source; [] = valid (see the R-5 note above). x32: the X32 base
    (the installed R-5 release) and the X32 file set (see the X32 note below)."""
    base, files, short, bname = (X32_BASE, X32_SOURCE_FILES, 'X32', 'installed R-5 release') if x32 else (R5_BASE, R5_SOURCE_FILES, 'R-5', 'R-5 baseline')
    why, rep = [], (m or {}).get('repository') or {}
    repo, head = rep.get('path') or '', rep.get('head') or ''
    if not re.fullmatch(r'[0-9a-f]{40}', head) or (d or {}).get('release_commit') != head:
        why.append('decisions.release_commit %r is not the manifest repository head %r (a full 40-hex sha)' % ((d or {}).get('release_commit'), head))
    if rep.get('clean') is not True:
        why.append('the manifest was not generated from a clean repository')
    if not re.fullmatch(r'[0-9a-f]{40}', head) or git(repo, 'merge-base', '--is-ancestor', base, head) is None:
        why.append('the release head %r does not descend from the %s %s' % (head, bname, base))
    else:
        changed = git(repo, 'diff', '--no-renames', '--name-only', base, head)
        if changed is None:
            why.append('the paths changed since %s cannot be listed' % base)
        else:
            out = [p for p in changed.splitlines() if p and not (p in files or p.startswith('ops/factory/release/') or re.fullmatch(R5_TESTS_RE, p))]
            if out:
                why.append('paths outside the %s file set changed since %s: %s' % (short, base[:12], ', '.join(out[:8])))
    return why


# X32 (the cross-world release, approval A3): the factory-tools adoption GO of FACTORY-RELEASE-X32 is a DELEGATED record of a future Command
# Center installation message only, bound by content exactly as R-5's (r5_delegation_problems x32=True): a verbatim go-inputs/OPERATOR-
# MESSAGE-COMMAND-CENTER-*X32*INSTALL*.verbatim.md with its verbatim-save receipt, carrying exactly one line "INSTALL: FACTORY-RELEASE-X32
# <release commit> <manifest sha256> FRESHNESS-POLICY-V1" (X32 changes no freshness code: the release commit must keep the policy the R-5
# install made active). The X32 autonomous-closure message (430caec9, which authorizes preparing A3, never installing) is its scope,
# exactly. The GO also cites U-rows, the X32 DELEGATED disclosure and >= 1 review: each named review file is 0444 under REPORTS-*/, begins
# "VERDICT: NO BLOCKER" and names the release commit in full. Source binding: the release commit is the manifest's clean head, descends
# from the installed R-5 release ece630c and changes nothing since it but the X32 file set (X32_SOURCE_FILES, ops/factory/release/ and the
# tests/ test_*.py / r5_replay_harness.py / run_staged.py; renames count at both paths).
X32_RELEASE_IDS = ('FACTORY-RELEASE-X32',)
X32_SCOPE = ({'path': 'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-X32-AUTONOMOUS-CLOSURE.verbatim.md',
              'sha256': '430caec9f429eb216eb9190d87be5262278a1c6b77ae8567a39c0f6c443bd242'},)
X32_BASE = 'ece630c8dba6bf6f7ea5311453f9116694ae274e'   # the installed R-5 release (factory/SUPERSESSION-AUTONOMY-V1-R5-INSTALL.json)
X32_FRESHNESS_POLICY = 'FRESHNESS-POLICY-V1'
X32_INSTALL_MESSAGE_RE = r'go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-[A-Z0-9-]*X32[A-Z0-9-]*INSTALL[A-Z0-9-]*\.verbatim\.md'
X32_SOURCE_FILES = ('ops/factory/admission/lr_independent_eval.py', 'ops/factory/dataset/d9_local_campaign.py',
                    'ops/factory/dataset/d9_local_dataset.py', 'ops/factory/dataset/d9_split_snapshot.py',
                    'ops/factory/dataset/lr_factory_integrity.py', 'ops/factory/inventory/lr_evidence_inventory.py',
                    'ops/factory/preflight/lr_image_preflight_x32.py', 'ops/factory/records/PV-F01V-1.DRAFT.json',
                    'ops/factory/records/factory_plan.py', 'ops/factory/records/fo1_records.py', 'ops/factory/records/host_cohort.py',
                    'ops/factory/records/lr_f01_visibility.py', 'ops/factory/records/p3_d10_rho.V2R2.json',
                    'ops/factory/records/production_authority.py', 'ops/factory/supervisor/arena_factory.py')
X32_REVIEWS_NEEDED = 'the independent NO BLOCKER review of the release commit'
X32_APPROVER_DISCLOSURE = ('DELEGATED: approved_by names the operator who authorized the FACTORY-RELEASE-X32 installation in the verbatim '
                           'Command Center installation message this record names (its release commit, manifest sha256 and freshness policy), '
                           'under the X32 autonomous-closure message (sha256 430caec9); that operator did not confirm this record; '
                           'approver_is_human refers to that authorizing human only (proposals/PRODUCTION-V1.1/DECISIONS.md)')


def is_x32(m):
    return (m or {}).get('release_id') in X32_RELEASE_IDS


def pv11g3_delegation_problems(go, lr=LR, decisions_log=None):
    """pv1_delegation_problems with the PV1-G3 Command Center delegation, U-number rows and disclosure; [] = valid."""
    return pv1_delegation_problems(go, lr, decisions_log or PV11_DECISIONS, delegation=PV11G3_DELEGATION, disclosure=PV11G3_APPROVER_DISCLOSURE,
                                   id_re=r'U\d+', label='PV1-G3 release')


def pv11_delegation_problems(go, lr=LR, decisions_log=None):
    """pv1_delegation_problems with the Production V1.1 delegation, U-number rows and disclosure; [] = valid."""
    return pv1_delegation_problems(go, lr, decisions_log or PV11_DECISIONS, delegation=PV11_DELEGATION, disclosure=PV11_APPROVER_DISCLOSURE,
                                   id_re=r'U\d+', label='Production V1.1')


def pv1_delegation_problems(go, lr=LR, decisions_log=None, delegation=None, disclosure=None, id_re=r'V\d+', label='Production V1'):
    """Every reason a Production V1 adoption GO is not a valid delegated record; [] = valid: nature DELEGATED_OPERATOR_AUTHORITY,
    delegation exactly PV1_DELEGATION (re-hashed), decision_ids each a V-number row of proposals/PRODUCTION-V1/DECISIONS.md, channel,
    decided_at (RFC 3339 UTC), approver_disclosure = PV1_APPROVER_DISCLOSURE."""
    why = []
    if not isinstance(go, dict):
        return ['not a record']
    if go.get('nature') != 'DELEGATED_OPERATOR_AUTHORITY':
        why.append('nature %r is not DELEGATED_OPERATOR_AUTHORITY' % go.get('nature'))
    want = delegation or PV1_DELEGATION
    d = go.get('delegation') or {}
    if d != want:
        why.append('delegation %r is not exactly the %s delegation %s' % (d, label, want))
    else:
        p = os.path.join(lr, d['path'])
        if not os.path.isfile(p) or sha(p) != d['sha256']:
            why.append('the delegation message %s is missing or not its sha256' % p)
    ids = go.get('decision_ids')
    if not (isinstance(ids, list) and ids and all(isinstance(x, str) and re.fullmatch(id_re, x) for x in ids)):
        why.append('decision_ids %r is not a non-empty list of %s-numbers' % (ids, id_re[0]))
    else:
        log = decisions_log or PV1_DECISIONS
        text = open(log).read() if os.path.isfile(log) else ''
        missing = [x for x in ids if ('| %s |' % x) not in text]
        if missing:
            why.append('decision_ids %s are not rows of %s' % (missing, log))
    if not (isinstance(go.get('channel'), str) and go['channel'].strip() and not go['channel'].lstrip().startswith('<')):
        why.append('no channel')
    if not (isinstance(go.get('decided_at'), str) and re.fullmatch(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z', go['decided_at'])):
        why.append('decided_at %r is not an RFC 3339 UTC instant' % go.get('decided_at'))
    if go.get('approver_disclosure') != (disclosure or PV1_APPROVER_DISCLOSURE):
        why.append('approver_disclosure is not the %s DELEGATED disclosure' % label)
    return why


def _fr14():
    import importlib.util
    p = os.path.join(REPO, 'ops', 'factory', 'records', 'factory_release_c14.py')
    if not os.path.isfile(p):
        p = os.path.join(HERE, 'factory_release_c14.py')
    s_ = importlib.util.spec_from_file_location('fr14_manifest', p)
    m_ = importlib.util.module_from_spec(s_)
    s_.loader.exec_module(m_)
    return m_


def c14_review_problems(d):
    """decisions.reviews of a C14 adoption GO: >= 1 independent review {path, sha256, verdict NO BLOCKER}, each re-hashed on disk."""
    rv = (d or {}).get('reviews')
    if not (isinstance(rv, list) and rv):
        return ['decisions.reviews names no independent review {path, sha256, verdict NO BLOCKER}']
    bad = [r for r in rv if not (isinstance(r, dict) and r.get('verdict') == 'NO BLOCKER' and isinstance(r.get('path'), str)
                                 and os.path.isfile(r['path']) and sha(r['path']) == r.get('sha256'))]
    return ['review %r is missing, changed or not NO BLOCKER' % (r,) for r in bad]


def _fr():
    import importlib.util
    p = os.path.join(REPO, 'ops', 'factory', 'records', 'factory_release.py')
    if not os.path.isfile(p):
        p = os.path.join(HERE, 'factory_release.py')
    s_ = importlib.util.spec_from_file_location('fr_manifest', p)
    m_ = importlib.util.module_from_spec(s_)
    s_.loader.exec_module(m_)
    return m_


def c13_release(path=None, repo=REPO):
    """C13 integration: the C13 release (record or UNSIGNED draft) re-hashed. None when neither is given nor adopted."""
    rp = path or APPROVED + '/C13/RELEASE.json'
    if not os.path.isfile(rp):
        return None
    rel = json.load(open(rp))
    b = rel['build']['dir']
    bins = {n: {'path': b + '/out-a/bin/' + n, 'pinned': s_, 'sha256': sha(b + '/out-a/bin/' + n) if os.path.isfile(b + '/out-a/bin/' + n) else None}
            for n, s_ in sorted(rel['binaries'].items())}
    helpers = {n: {'path': h['path'], 'built': h.get('built'), 'pinned': h['sha256'],
                   'sha256': sha(h['path']) if os.path.isfile(h['path']) else None,
                   'built_sha256': sha(h['built']) if h.get('built') and os.path.isfile(h['built']) else None} for n, h in sorted(rel['helpers'].items())}
    staged_gate = repo + '/ops/factory/preseed/lr_preseed_feasibility_c13.py'
    return {'record': ref(rp), 'status': rel.get('status'), 'revision': rel['revision'], 'binaries': bins, 'helpers': helpers,
            'runtime_image': {'ref': rel['runtime_image']['ref'], 'pinned': rel['runtime_image']['digest'], 'local_image_id': image_id(rel['runtime_image']['ref'])},
            'factory': {k: dict(v, current_sha256=sha(v['path']) if os.path.isfile(v['path']) else None) for k, v in sorted(rel['factory'].items())},
            'gate_c13': {'staged': os.path.relpath(staged_gate, repo), 'staged_sha256': sha(staged_gate) if os.path.isfile(staged_gate) else None,
                         'installed': TOOLS + '/lr_preseed_feasibility_c13.py',
                         'installed_sha256': sha(TOOLS + '/lr_preseed_feasibility_c13.py') if os.path.isfile(TOOLS + '/lr_preseed_feasibility_c13.py') else None},
            'contracts': rel.get('contracts')}


def operator_records():
    gos = []
    for p in sorted(glob.glob(APPROVED + '/GO-*.json')):
        g = json.load(open(p))
        d = g.get('decisions') or {}
        gos.append({'path': p, 'sha256': sha(p), 'go': g.get('go'), 'approved_by': g.get('approved_by'), 'approved_at': g.get('approved_at'),
                    'approver_is_human': g.get('approver_is_human'), 'decision': d.get('decision'), 'adopts': d.get('adopts') or d.get('adoption_id')})
    adopted = [ref(p) for p in sorted(glob.glob(APPROVED + '/factory/*.json')) + [APPROVED + '/C12/PREFLIGHT-ADOPTION.json', APPROVED + '/C12/RELEASE.json']]
    return {'go_records': gos, 'adopted_records': adopted,
            'campaigns': [ref(p) for p in sorted(glob.glob(APPROVED + '/**/CAMPAIGN.json', recursive=True))]}


TERMINAL_PHASES = ('HALTED', 'REFUSED', 'COMPLETE')


def seed_accounting():
    """Every claimed seed is consumed (SLOT_SELECTED in exactly one LR root) or retired, never both; no LR seed is reused or in the
    historical registry (the identity the runbook section 11 states)."""
    claims, consumed, roots_of, by_campaign = set(), [], {}, []
    for l in open(FACTORY + '/SEED-CLAIMS.jsonl'):
        if l.strip():
            claims |= set(json.loads(l)['seeds'])
            by_campaign.append(json.loads(l))
    for p in sorted(glob.glob(H + '/day9-live-roots/LOCAL-RESEARCH-V1/*/ledger/*.jsonl')):
        for l in open(p):
            if '"SLOT_SELECTED"' in l:
                m = re.search(r'"seed": ?(\d+)', l)
                if m:
                    consumed.append(int(m.group(1)))
                    roots_of.setdefault(int(m.group(1)), set()).add(p.split('/')[-3])
    retired = {json.loads(l)['seed'] for l in open(FACTORY + '/RETIRED-SEEDS.jsonl') if l.strip()}
    reg = set()
    for l in open(N + '/SEED-REGISTRY.jsonl'):
        if l.strip():
            reg |= {int(x) for x in re.findall(r'"seed": ?(\d+)', l)}
    c = set(consumed)
    # AUTONOMY-V1: a claimed seed that is neither consumed nor retired is PENDING (not a violation) only while its campaign is in flight
    # (its STATE phase is not terminal); a terminal campaign's unconsumed seeds must be retired (arena_factory retires them on a batch HALT).
    pending = set()
    for cl in by_campaign:
        sp = FACTORY + '/campaigns/%s/STATE.json' % re.sub(r'[^A-Za-z0-9._-]', '-', cl['campaign'])
        ph = json.load(open(sp)).get('phase') if os.path.isfile(sp) else None
        if ph is not None and ph not in TERMINAL_PHASES:
            pending |= set(cl['seeds']) - c - retired
    return {'claimed': len(claims), 'claimed_consumed': len(claims & c), 'claimed_retired': len(claims & retired),
            'claimed_pending': sorted(pending), 'claimed_neither': sorted(claims - c - retired - pending), 'consumed_and_retired': sorted(c & retired),
            'lr_slot_selected': len(consumed), 'lr_unique': len(c), 'registry_seeds': len(reg),
            'reused_across_roots': sorted(s_ for s_, r in roots_of.items() if len(r) > 1), 'registry_overlap': sorted(c & reg),
            'identity_holds': not (claims - c - retired - pending) and not (c & retired) and len(c) == len(consumed) and not (c & reg) and len(reg) > 0}


def staged_test_files(repo):
    """The basenames run_staged.py stages, with the repository bytes they come from."""
    out = {}
    for p in sorted(glob.glob(repo + '/ops/factory/**/*.py', recursive=True)):
        rel = os.path.relpath(p, repo)
        if '/archive/' in rel or '/provenance/' in rel or rel.startswith('ops/factory/preseed/validation/history'):
            continue
        out[os.path.basename(p)] = sha(p)
    for p in sorted(glob.glob(repo + '/ops/factory/records/*.json')):   # C13: the planner data files run_staged stages flat too
        out[os.path.basename(p)] = sha(p)
    return out


def test_run(path, repo, head):
    t = json.load(open(path))
    staged = {b: v['sha256'] for b, v in (t.get('staged_files') or {}).items()}
    want = staged_test_files(repo)
    return {'path': path, 'sha256': sha(path), 'schema': t.get('schema'), 'recorded_at': t.get('recorded_at'), 'verdict': t.get('verdict'),
            'head': (t.get('repository') or {}).get('head'), 'uncommitted_paths': (t.get('repository') or {}).get('uncommitted_paths'),
            'suites': [{k: s.get(k) for k in ('suite', 'status', 'rc', 'pass_lines', 'fail_lines', 'seconds')} for s in t.get('suites') or []],
            'binds_these_tool_bytes': staged == want, 'binds_this_head': (t.get('repository') or {}).get('head') == head}


def generate(out, test_run_path, release_id='FACTORY-RELEASE-V1', repo=REPO, c13=None):
    if os.path.exists(out):
        raise SystemExit(out + ' exists')
    head = git(repo, 'rev-parse', 'HEAD')
    dirty = git(repo, 'status', '--porcelain', '--', 'ops/factory', 'docs/day9/factory')
    prov = None
    vt = repo + '/ops/factory/provenance/verify_tool_provenance.py'
    if os.path.isfile(vt):
        r = subprocess.run([sys.executable, '-I', '-B', vt], capture_output=True, text=True)
        try:
            prov = json.loads(r.stdout)
        except ValueError:
            prov = {'verdict': 'ERROR', 'stderr': r.stderr[-500:]}
    doc = {'schema': SCHEMA, 'release_id': release_id, 'generated_at': now(), 'status': 'UNSIGNED: becomes the factory release record only when a human '
           'GO (decisions.decision ADOPT_RELEASE) names this file by sha256',
           'repository': {'path': repo, 'head': head, 'branch': git(repo, 'rev-parse', '--abbrev-ref', 'HEAD'),
                          'clean': dirty == '', 'uncommitted': (dirty or '').splitlines()},
           'factory_tools': factory_tools(repo), 'preseed_gate': preseed_gate(repo), 'c12_release': c12_release(),
           'test_run': test_run(test_run_path, repo, head), 'operator_records': operator_records(),
           'disclosures': {'sealed': [ref(p) for p in sorted(glob.glob(FACTORY + '/disclosures/*.json'))],
                           'staged': [dict(ref(p), path=os.path.relpath(p, repo)) for p in sorted(glob.glob(repo + '/ops/factory/disclosures/*.json'))]},
           'selection_ledger': ref(FACTORY + '/SELECTION-DECISIONS.jsonl'), 'seed_accounting': seed_accounting(),
           'tool_provenance': prov, 'install_layout': INSTALL_CAVEAT,
           'pre_gate_planner_snapshot': ref(PRE_GATE_PLANNER)}
    c13r = c13_release(c13, repo)
    if c13r is not None:
        doc['c13_release'] = c13r
    doc['summary'] = summarize(doc)
    with open(out, 'x') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
        f.write('\n')
    draft = {'_DRAFT_NOTICE': 'UNSIGNED DRAFT. Only the operator\'s explicit confirmation turns it into a GO input.', 'schema': 'day9.local-research.go-record.v1',
             'go': release_id + '-ADOPT', 'approved_by': '<OPERATOR NAME>', 'approved_at': '<SET AT CONFIRMATION>', 'approver_is_human': '<OPERATOR: true>',
             'channel': '<CHANNEL>', 'decisions': {'decision': '<OPERATOR: ADOPT_RELEASE>', 'release_id': release_id, 'release_manifest': os.path.abspath(out),
                                                   'release_manifest_sha256': sha(out), 'reviews': '<OPERATOR: the independent review(s) of this manifest>',
                                                   'not_authorized': ['any campaign or case', 'any seed consumption', 'threshold changes', 'canonical admission']}}
    if is_x32(doc):   # X32: the adoption GO is a record of the X32 installation message naming this exact release
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the FACTORY-RELEASE-X32 factory-tools adoption GO input only when it is completed '
                                  'under a verbatim Command Center installation message (go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-*X32*INSTALL*'
                                  '.verbatim.md, with its receipt) carrying exactly one line "INSTALL: %s %s %s %s", with the X32 scope message, '
                                  'the U-number decisions of proposals/PRODUCTION-V1.1/DECISIONS.md and >= 1 NO BLOCKER review naming the release '
                                  'commit; it is never a new human approval. Verify it with factory_release_manifest.py verify <manifest> --go <GO>.'
                                  % (release_id, doc['repository']['head'], sha(out), r5_active_policy(repo, doc['repository']['head'])))
        draft['approved_by'] = '<the delegating operator of the X32 installation message>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation={'path': '<go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-...X32...INSTALL....verbatim.md>',
                                                                        'sha256': '<sha256>'},
                     delegation_scope=[dict(x) for x in X32_SCOPE], approver_disclosure=X32_APPROVER_DISCLOSURE,
                     decision_ids=['<U-numbers of proposals/PRODUCTION-V1.1/DECISIONS.md>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent review of this release commit (REPORTS-*/, 0444)>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
        draft['decisions']['release_commit'] = doc['repository']['head']
        draft['decisions']['freshness_policy'] = r5_active_policy(repo, doc['repository']['head'])
    elif is_autonomy_v1_r5(doc):   # AUTONOMY-V1 R-5: the adoption GO is a record of the R-5 installation message naming this exact release
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the FACTORY-RELEASE-AUTONOMY-V1-R5 factory-tools adoption GO input only when it is '
                                  'completed under a verbatim Command Center installation message (go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-*R5*'
                                  'INSTALL*.verbatim.md, with its receipt) that names this release id, release_commit, the manifest sha256 and the '
                                  'active freshness policy %s, with the R-5 scope messages, the U-number decisions of proposals/PRODUCTION-V1.1/'
                                  'DECISIONS.md and >= 2 NO BLOCKER reviews naming the release commit; it is never a new human approval. Verify it '
                                  'with factory_release_manifest.py verify <manifest> --go <GO>.' % r5_active_policy(repo, doc['repository']['head']))
        draft['approved_by'] = '<the delegating operator of the R-5 installation message>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation={'path': '<go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-...R5...INSTALL....verbatim.md>',
                                                                        'sha256': '<sha256>'},
                     delegation_scope=[dict(x) for x in R5_SCOPE], approver_disclosure=R5_APPROVER_DISCLOSURE,
                     decision_ids=['<U-numbers of proposals/PRODUCTION-V1.1/DECISIONS.md>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent engineering / safety review of this release commit>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'},
                                         {'path': '<the independent scientific / data-integrity review of this release commit>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
        draft['decisions']['release_commit'] = doc['repository']['head']
        draft['decisions']['freshness_policy'] = r5_active_policy(repo, doc['repository']['head'])
    elif is_autonomy_v1(doc):   # AUTONOMY-V1: the adoption GO is a record of the R-3 delegation with its R-3a amendment only
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the FACTORY-RELEASE-AUTONOMY-V1 factory-tools adoption GO input only when it is '
                                  'completed under the R-3 delegation (go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-AUTONOMY-V1-R3-INSTALL.verbatim.md '
                                  'e3c503a1) with its R-3a amendment (abfc8363), citing the U-number decisions of proposals/PRODUCTION-V1.1/'
                                  'DECISIONS.md, the NO BLOCKER review(s) and the manifest repository head as release_commit; it is never a new '
                                  'human approval. Verify it with factory_release_manifest.py verify <manifest> --go <GO>.')
        draft['approved_by'] = '<the delegating operator of the R-3 message>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation=dict(AUTONOMY_V1_DELEGATION), delegation_amendment=dict(AUTONOMY_V1_AMENDMENT),
                     approver_disclosure=AUTONOMY_V1_APPROVER_DISCLOSURE, decision_ids=['<U-numbers of proposals/PRODUCTION-V1.1/DECISIONS.md>'],
                     decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent AUTONOMY-V1 review(s) of this release>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
        draft['decisions']['release_commit'] = doc['repository']['head']
    elif is_pv11g3(doc):   # PRODUCTION-V1.1-G3: the adoption GO is a record of the PV1-G3 Command Center delegation only
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the PRODUCTION-V1.1-G3 factory-tools adoption GO input only when it is completed under '
                                  'the PV1-G3 delegation (go-inputs/OPERATOR-MESSAGE-COMMAND-CENTER-PV1-G3-GRANT.verbatim.md f5eec477), citing the '
                                  'U-number decisions of proposals/PRODUCTION-V1.1/DECISIONS.md and the NO BLOCKER review(s); it is never a new human '
                                  'approval. Verify it with factory_release_manifest.py verify <manifest> --go <GO>.')
        draft['approved_by'] = '<the delegating operator of the PV1-G3 message>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation=dict(PV11G3_DELEGATION), approver_disclosure=PV11G3_APPROVER_DISCLOSURE,
                     decision_ids=['<U-numbers of proposals/PRODUCTION-V1.1/DECISIONS.md>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent PV1-G3 release review(s) of this manifest>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
    elif is_pv11(doc):   # PRODUCTION-V1.1: the adoption GO is a record of the Production V1.1 delegation only
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the PRODUCTION-V1.1 factory-tools adoption GO input only when it is completed under '
                                  'the Production V1.1 delegation (go-inputs/OPERATOR-MESSAGE-PRODUCTION-V1.1.verbatim.md 51c56318), citing the '
                                  'U-number decisions of proposals/PRODUCTION-V1.1/DECISIONS.md and the NO BLOCKER review(s); it is never a new human '
                                  'approval. Verify it with factory_release_manifest.py verify <manifest> --go <GO>.')
        draft['approved_by'] = '<the delegating operator of the Production V1.1 message>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation=dict(PV11_DELEGATION), approver_disclosure=PV11_APPROVER_DISCLOSURE,
                     decision_ids=['<U-numbers of proposals/PRODUCTION-V1.1/DECISIONS.md>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent Production V1.1 release review(s) of this manifest>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
    elif is_pv1(doc):   # PRODUCTION-V1 integration: the adoption GO is a record of the Production V1 delegation only
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the DAY9-PRODUCTION-V1 factory-tools adoption GO input only when it is completed under '
                                  'the Production V1 delegation (go-inputs/OPERATOR-MESSAGE-DAY9-PRODUCTION-V1.verbatim.md 629fb8d7), citing the '
                                  'V-number decisions of proposals/PRODUCTION-V1/DECISIONS.md and the NO BLOCKER review(s); it is never a new human '
                                  'approval. Verify it with factory_release_manifest.py verify <manifest> --go <GO>.')
        draft['approved_by'] = '<the delegating operator of the Production V1 message>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation=dict(PV1_DELEGATION), approver_disclosure=PV1_APPROVER_DISCLOSURE,
                     decision_ids=['<V-numbers of proposals/PRODUCTION-V1/DECISIONS.md>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent Production V1 release review(s) of this manifest>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
    elif is_c14(doc):   # C14 integration (release review B-1): the C14 adoption GO is a record of the bounded C14 delegation, never of C13's
        fr14 = _fr14()
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the C14 factory-tools adoption GO input only when it is completed under the bounded '
                                  'C14 delegation (go-inputs/OPERATOR-MESSAGE-C14-DELEGATED-LIVE.verbatim.md 75814c72, decision X11), citing the '
                                  'X-number decisions of proposals/COMPOUND/DECISIONS.md and the NO BLOCKER review(s); it is never a new human '
                                  'approval. Verify it with factory_release_manifest.py verify <manifest> --go <GO>.')
        draft['approved_by'] = '<the delegating operator of the C14 message (X11)>'
        draft['approver_is_human'] = '<true: the delegating human, DELEGATED (the disclosure below is mandatory)>'
        draft.update(nature=fr14.DELEGATION_NATURE, delegation=dict(fr14.C14_DELEGATION), approver_disclosure=fr14.C14_APPROVER_DISCLOSURE,
                     decision_ids=['<X-numbers of proposals/COMPOUND/DECISIONS.md, e.g. X11>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
        draft['decisions']['reviews'] = [{'path': '<the independent C14 release review(s) of this manifest>', 'sha256': '<sha256>', 'verdict': '<NO BLOCKER>'}]
    elif doc.get('c13_release'):   # C13 integration (release review MINOR-3): a C13 adoption GO carries the uniform delegation block
        draft['_DRAFT_NOTICE'] = ('UNSIGNED DRAFT. It becomes the factory-tools adoption GO input only when it is completed and confirmed under the '
                                  'delegated operator authority (DELEGATED-DECISIONS D1; the delegation block below), citing the decisions that '
                                  'adopt it; verify it with factory_release_manifest.py verify <manifest> --go <GO>.')
        draft['approved_by'] = '<the delegating human named in D1>'
        draft['approver_is_human'] = '<true: the delegating human (DELEGATED, D1)>'
        draft.update(nature='DELEGATED_OPERATOR_AUTHORITY', delegation=dict(C13_DELEGATION),
                     decision_ids=['<D-numbers of DELEGATED-DECISIONS.md, e.g. D1, D4, D20>'], decided_at='<SET AT DECISION: the actual date -u, RFC 3339 UTC>')
    with open(out[:-5] + '.GO.input.DRAFT.json' if out.endswith('.json') else out + '.GO.input.DRAFT.json', 'x') as f:
        json.dump(draft, f, indent=1, sort_keys=True)
    print(json.dumps({'manifest': out, 'sha256': sha(out), 'summary': doc['summary']}, indent=1))
    return doc


def summarize(doc):
    ft = doc['factory_tools']
    pg, c = doc['preseed_gate'], doc['c12_release']
    return {'factory_files': len(ft), 'installable': sum(1 for v in ft.values() if v['install_target']),
            'installed_equal': sum(1 for v in ft.values() if v['installed_equal']),
            'staged_not_installed': sorted(k for k, v in ft.items() if v['install_target'] and v['installed_equal'] is False),
            'new_not_installed': sorted(k for k, v in ft.items() if v['install_target'] and v['installed_sha256'] is None),
            'preseed_binaries_agree': all(b['sha256'] == b['gate_pin'] == b['binaries_sha256_file'] for b in pg['binaries'].values()),
            'c12_binaries_agree': all(b['sha256'] == b['pinned'] for b in c['binaries'].values()) and all(b['sha256'] == b['pinned'] for b in c['tools'].values()),
            'c12_image_agrees': c['runtime_image']['local_image_id'] == c['runtime_image']['pinned'],
            'test_run_verdict': doc['test_run']['verdict'], 'test_run_binds_tools': doc['test_run']['binds_these_tool_bytes'],
            'test_run_binds_head': doc['test_run']['binds_this_head'], 'repository_clean': doc['repository']['clean'],
            'tool_provenance': (doc.get('tool_provenance') or {}).get('verdict'), 'seed_identity_holds': doc['seed_accounting']['identity_holds'],
            **({'c13_binaries_agree': all(b['sha256'] == b['pinned'] for b in doc['c13_release']['binaries'].values()),
                'c13_helpers_built_agree': all(h['built_sha256'] == h['pinned'] for h in doc['c13_release']['helpers'].values()),
                'c13_helpers_installed': all(h['sha256'] == h['pinned'] for h in doc['c13_release']['helpers'].values()),
                'c13_image_agrees': doc['c13_release']['runtime_image']['local_image_id'] == doc['c13_release']['runtime_image']['pinned'],
                'c13_record_status': doc['c13_release']['status']} if doc.get('c13_release') else {})}


def unfilled(x, path='GO'):
    if isinstance(x, dict):
        return [p for k, v in x.items() for p in unfilled(v, '%s.%s' % (path, k))]
    if isinstance(x, list):
        return [p for i, v in enumerate(x) for p in unfilled(v, '%s[%d]' % (path, i))]
    return [path] if isinstance(x, str) and x.lstrip().startswith('<') else []


def verify(mpath, go=None, installed=False):
    m = json.load(open(mpath))
    why = []
    if m.get('schema') != SCHEMA:
        why.append('not a %s record' % SCHEMA)
    repo = m['repository']['path']
    now_tools = factory_tools(repo)
    for rel, v in m['factory_tools'].items():
        cur = now_tools.get(rel)
        if cur is None:
            why.append('%s is gone' % rel)
        elif cur['sha256'] != v['sha256']:
            why.append('%s changed (%s -> %s)' % (rel, v['sha256'][:8], cur['sha256'][:8]))
        elif installed and v['install_target'] and cur['installed_sha256'] != v['sha256']:
            why.append('%s is not installed as %s at %s' % (rel, v['sha256'][:8], v['install_target']))
    for rel in sorted(set(now_tools) - set(m['factory_tools'])):
        why.append('%s is not in the manifest' % rel)
    pg = preseed_gate(repo)
    for n, b in m['preseed_gate']['binaries'].items():
        if not (pg['binaries'][n]['sha256'] == b['sha256'] == b['gate_pin'] == b['binaries_sha256_file']):
            why.append('pre-seed gate binary %s is not its pin' % n)
    if pg['adoption_go']['sha256'] != m['preseed_gate']['adoption_go']['sha256']:
        why.append('the PRESEED adoption GO changed')
    c = c12_release()
    if c['record']['sha256'] != m['c12_release']['record']['sha256']:
        why.append('approved/C12/RELEASE.json changed')
    for grp in ('binaries', 'tools'):
        for n, b in c[grp].items():
            if b['sha256'] != b['pinned'] or b['sha256'] != m['c12_release'][grp][n]['sha256']:
                why.append('C12 %s %s is not its release pin' % (grp, n))
    if c['runtime_image']['local_image_id'] not in (None, c['runtime_image']['pinned']):
        why.append('the local C12 runtime image is not the pinned digest')
    if m.get('c13_release'):
        c3 = c13_release(m['c13_release']['record']['path'], repo)
        if c3 is None or c3['record']['sha256'] != m['c13_release']['record']['sha256']:
            why.append('the C13 release record changed or is missing')
        else:
            for n, b in c3['binaries'].items():
                if b['sha256'] != b['pinned']:
                    why.append('C13 binary %s is not its release pin' % n)
            for n, h in c3['helpers'].items():
                if (installed and h['sha256'] != h['pinned']) or (h['built'] and h['built_sha256'] != h['pinned']):
                    why.append('C13 helper %s is not its release pin (built or installed)' % n)
            if c3['runtime_image']['local_image_id'] not in (None, c3['runtime_image']['pinned']):
                why.append('the local C13 runtime image is not the pinned digest')
    tr = m['test_run']
    if not os.path.isfile(tr['path']) or sha(tr['path']) != tr['sha256']:
        why.append('the recorded test run %s is missing or changed' % tr['path'])
    if tr['verdict'] != 'PASS' or not tr['binds_these_tool_bytes']:
        why.append('the recorded test run is not a PASS over these exact tool bytes')
    for g in m['operator_records']['go_records'] + m['operator_records']['adopted_records'] + m['operator_records']['campaigns']:
        if not os.path.isfile(g['path']) or sha(g['path']) != g['sha256']:
            why.append('operator record %s changed or is missing' % g['path'])
    for d in m['disclosures']['sealed']:
        if sha(d['path']) != d['sha256']:
            why.append('disclosure %s changed' % d['path'])
    if not seed_accounting()['identity_holds']:
        why.append('the seed accounting identity does not hold (claimed = consumed + retired, no reuse, no registry overlap)')
    if (m.get('tool_provenance') or {}).get('verdict') != 'PASS':
        why.append('historical tool provenance does not verify')
    if go:
        g = json.load(open(go))
        d = g.get('decisions') or {}
        if is_x32(m):   # X32: an X32 installation message naming this exact release, the X32 scope, >= 1 review, the source binding from ece630c
            dw = (r5_delegation_problems(g, m, x32=True) + c14_review_problems(d) + r5_review_problems(d, 1, 'X32', X32_REVIEWS_NEEDED)
                  + r5_source_problems(m, d, x32=True))
            if dw:
                why.append('the X32 factory-tools adoption GO is not a valid delegated record: %s' % '; '.join(dw))
        elif is_autonomy_v1_r5(m):   # AUTONOMY-V1 R-5: an R-5 installation message naming this exact release, the R-5 scope, >= 2 reviews, the source binding
            dw = r5_delegation_problems(g, m) + c14_review_problems(d) + r5_review_problems(d) + r5_source_problems(m, d)
            if dw:
                why.append('the AUTONOMY-V1 R-5 factory-tools adoption GO is not a valid delegated record: %s' % '; '.join(dw))
        elif is_autonomy_v1(m):   # AUTONOMY-V1: the R-3 delegation with its R-3a amendment and the source binding only; every other is refused
            dw = autonomy_v1_delegation_problems(g) + c14_review_problems(d) + autonomy_v1_review_problems(d) + autonomy_v1_source_problems(m, d)
            if dw:
                why.append('the AUTONOMY-V1 factory-tools adoption GO is not a valid delegated record: %s' % '; '.join(dw))
        elif is_pv11g3(m):   # PRODUCTION-V1.1-G3: the PV1-G3 Command Center delegation only; 51c56318 and every earlier delegation are refused
            dw = pv11g3_delegation_problems(g) + c14_review_problems(d)
            if dw:
                why.append('the PV1-G3 release factory-tools adoption GO is not a valid delegated record: %s' % '; '.join(dw))
        elif is_pv11(m):   # PRODUCTION-V1.1: the Production V1.1 delegation only; every earlier delegation is refused
            dw = pv11_delegation_problems(g) + c14_review_problems(d)
            if dw:
                why.append('the Production V1.1 factory-tools adoption GO is not a valid delegated record: %s' % '; '.join(dw))
        elif is_pv1(m):   # PRODUCTION-V1 integration: the Production V1 delegation only; the C13 and C14 delegations are refused
            dw = pv1_delegation_problems(g) + c14_review_problems(d)
            if dw:
                why.append('the Production V1 factory-tools adoption GO is not a valid delegated record: %s' % '; '.join(dw))
        elif is_c14(m):   # C14 integration (release review B-1): the bounded C14 delegation only; the C13 delegation is refused
            dw = _fr14().c14_delegation_problems(g, need_manifest=False) + c14_review_problems(d)
            if dw:
                why.append('the C14 factory-tools adoption GO is not a valid bounded C14 delegated record: %s' % '; '.join(dw))
        elif m.get('c13_release'):
            fr = _fr()
            dw = fr.delegation_problems(g)
            if dw:
                why.append('the C13 release GO carries no valid delegation block: %s' % '; '.join(dw))
        if unfilled(g):
            why.append('the release GO still carries draft placeholders: %s' % ', '.join(unfilled(g)))
        if g.get('schema') != 'day9.local-research.go-record.v1' or g.get('approver_is_human') is not True:
            why.append('the release GO is not a human go-record')
        if d.get('decision') != 'ADOPT_RELEASE' or d.get('release_manifest_sha256') != sha(mpath) or d.get('release_id') != m.get('release_id'):
            why.append('the release GO does not adopt exactly this manifest (decision ADOPT_RELEASE, release_id, release_manifest_sha256)')
    rep = {'manifest': mpath, 'sha256': sha(mpath), 'valid': not why, 'reasons': why, 'go': go, 'installed_check': installed}
    print(json.dumps(rep, indent=1))
    return rep


def main(a):
    if len(a) >= 2 and a[0] == 'generate':
        o = dict(zip(a[2::2], a[3::2]))
        if '--test-run' not in o:
            raise SystemExit('generate needs --test-run <TEST-RUN.json> (tests/run_staged.py)')
        generate(os.path.abspath(a[1]), os.path.abspath(o['--test-run']), o.get('--release-id', 'FACTORY-RELEASE-V1'),
                 c13=os.path.abspath(o['--c13-release']) if o.get('--c13-release') else None)
        return 0
    if len(a) >= 2 and a[0] == 'verify':
        rest = a[2:]
        installed = '--installed' in rest
        rest = [x for x in rest if x != '--installed']
        o = dict(zip(rest[::2], rest[1::2]))
        return 0 if verify(os.path.abspath(a[1]), o.get('--go'), installed)['valid'] else 4
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
