"""Unified 14-scenario catalog and standing catalog authorization (docs/factory-v2/UNIFIED-CATALOG-DESIGN.md).

The catalog of a release is GENERATED from the existing tables (planner.FAMILIES / COMPOUNDS, families.FAMILIES,
family_inputs release tables, the evaluator contracts and rule digests) plus RELEASE_BINDINGS below, the one explicit,
evidence-carrying table this module adds. `validate` regenerates it and requires byte identity with the committed
ops/factory/v2/catalog/CATALOG-<rev8>.json, so the tables stay the single source of truth.

A standing authorization (<store>/approved/CATALOG-AUTH-<n>.json, odys.factory.v2.catalog-authorization.v1, 0444, written
only by operator/60-adopt-catalog-authorization.sh) binds the catalog sha256, the installed release, its runtime image, the
cluster, the adopted policy, a validity window and a launch budget + cooldown per SUPPORTED scenario. While it is IN FORCE,
the scenarios it lists are catalog-governed: every launch is checked (route) and recorded at the runner GO only
(record_use: write-once, hash-chained <store>/catalog-uses/<auth sha256>/<KEY>.<k>.json, k <= budget). With no
authorization naming the installed release, every caller behaves exactly as before (state NONE).

What the catalog supersedes (only for a catalog-governed scenario of an in-force authorization): the per-campaign F04 lift
(the F04 entry keeps the bounded-lock rule digest; f04_governance.launch_problems / authority_problems still run) and the
RELEASE_NOT_INSTALLED token refusal for the (token, actuators) pairs RELEASE_BINDINGS proves source-identical. It never
supplies a provider opt-in, never raises a limit and never reactivates a consumed or expired record.
"""
import calendar
import glob
import hashlib
import json
import os
import re
import stat
import subprocess
import time

from . import common

SCHEMA = common.schema('scenario-catalog')
AUTH_SCHEMA = common.schema('catalog-authorization')
USE_SCHEMA = common.schema('catalog-use')
REVOCATION_SCHEMA = common.schema('catalog-revocation')
AUTH_DECISION = 'AUTHORIZE_CATALOG'
REVOKE_DECISION = 'REVOKE_CATALOG_AUTHORIZATION'
HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..'))
CATALOG_DIR = os.path.join(HERE, 'catalog')
USES_DIR = 'catalog-uses'
AUTH_RE = re.compile(r'^CATALOG-AUTH-([0-9]{1,6})\.json$')
REVOCATION_NAME = 'CATALOG-REVOCATION.%s.json'   # %s = the revoked authorization's file sha256
OPERATOR_RE = re.compile(r'^[a-z][a-z0-9._-]{0,63}$')   # = family_inputs.OPERATOR_RE
SUPPORTED, UNSUPPORTED = 'SUPPORTED', 'UNSUPPORTED_ON_RELEASE'
RELEASE_CHANGE, READOPTION = 'RELEASE_CHANGE_REQUIRED', 'CONTROL_PLANE_READOPTION_REQUIRED'
FAMILY_KEYS = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
COMPOUND_KEYS = ('DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2', 'QW-1v2')
SCENARIOS = FAMILY_KEYS + COMPOUND_KEYS
# route states
NONE, NOT_IN_FORCE, NOT_LISTED, GOVERNED, REFUSED = 'NONE', 'NOT_IN_FORCE', 'NOT_LISTED', 'GOVERNED', 'REFUSED'
EPISODE_SCIENCE = {
    'tool': 'ops/factory/v2/tools/episode_science.py', 'source': '~/odys-integration odys/product-2 @ 451611d8 (standalone tool)',
    'schema': 'odys.factory.v2.episode-science.v1', 'records': 'EPISODE-SCIENCE-RECORDS.jsonl',
    'q1': 'VALID | INVALID | INDETERMINATE (did the experiment work?)', 'q2': 'ADMIT | REFUSE (scientific use)',
    'sample_rule': 'a scientific sample is a catalog GO use whose record has q1 VALID and q2 ADMIT; nothing else counts',
    'post_seal_hook': 'apps/odys-demo/post_episode.sh (integration lane; recorded path + sha256 when present)'}

# The one explicit table: per release, what the catalog binds beyond family_inputs' tables, and why (VERIFIED evidence:
# `git rev-parse <rev>:<path>` equal at both revisions; re-derived read-only by verify_source).
RELEASE_BINDINGS = {
    'f38adc3806a9a6f25007f8bdfbb67881e1d225ad': {
        'release_id': 'f38adc3-DUAL-CADENCE-EXACT-STAGE-R2-RELEASE-CANDIDATE',
        'candidate_sha256': 'f65bda4cbe6a7a62baffae11c10de76103d7aa3100b62ff0dd9dea74d15bd2c3',
        'runtime_image': {'repository': 'localhost/arena-runtime',
                          'digest': 'sha256:77e2d64f3413be641d585d9b6c257f431f078ca73e83baf13a7cd0dc672b6a1e'},
        'guard_pin_sha256': 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102',   # guard v4 (candidate guard.pin)
        'equivalent_to': '72427b77eb70b2c86df32ba21b2e254eab12db0c',
        'source_identity': {
            'arena/cmd/arena-gate/factoryrun.go': '4a3a207d4c47c8ac3809f5db5041b797b924e359',
            'arena/cmd/arena-gate/pre_injection_gate.go': 'bc61d5539fcfdd8ee8b57cf3f4aa97d8d81b1523',
            'arena/cmd/arena-gate/factory.go': '52d61b55987ad16072b355109b541ddf682c4561',
            'arena/cmd/arena-gate/experiment_v2.go': '10b0fde073d5b0bb1f8c8c6c40115b6ff55ba428',
            'arena/internal/fault': '1b49bd87cf84137a55298936cce49d47c9d35535',
            'arena/internal/worldgen': '9a8be59accc8816400edfab8d0c77298571a23b2',
            'arena/internal/factory': '6b983250745dae5b9efe97a9b95116b07c8c9b14',
            'arena/cmd/factory-plan': '178a97f0670f7f3bc85aefc6bf106f95d31b2274',
            'arena/cmd/factory-target': '5bafcb88ba01a8000539798ff9d3b192cebbe55f',
            # the files that implement the E3/v10 and E4/v11 tokens and the gate inside the harness and the dataset manifest
            'arena/internal/episodeharness/compound_e3_member.go': 'e37b75ffd2f677ce6ee79fe6e367ae97c3385f99',
            'arena/internal/episodeharness/compound_e4_causal.go': 'c40480077282b90f98be0c1b8057f86eb63ea758',
            'arena/internal/episodeharness/scenario.go': '3a2c8b1755fa400b1fca08672c630c12b8553e75',
            'arena/internal/episodeharness/pre_injection_gate.go': '171ddfe39d7ac4861d6dfdd238ca4fff9478741e',
            'arena/internal/dataset/manifest_causal.go': 'b5b992fde6c5ad233b7288b763f53b7b36f7ffac',
            'arena/internal/dataset/manifest_gate.go': '5025efe3a83f761de18a7bbae1055592e1b31c4d'},
        # every non-test arena package that differs 72427b7 -> f38adc38 (git diff --name-only, VERIFIED); that the dual-cadence
        # changes are inert for the compound tokens is a HYPOTHESIS (source reading; no compound ran on f38adc38): a
        # non-injecting handoff_check.py run is required before the first live IC-2v2 / DC-2v2 / QW-1v2 use (package section 3A)
        'source_differs': {
            'arena/cmd/arena-gate': 'brain_plane_5s.go (new), dataset.go, dataset_dual_cadence.go (new), run.go: BRAIN_5S control '
                                    'and dataset fields; factoryrun.go / pre_injection_gate.go identical',
            'arena/internal/episodeharness': 'dual_cadence.go (new), runner.go BRAIN_5S additions',
            'arena/internal/liveworld': 'dual-cadence exact-stage files (episode_dual_cadence.go new, episode_finalize*.go, '
                                        'episode_telemetry.go)',
            'arena/internal/liveenv': 'dual_cadence.go (new), collect.go, liveenv.go, production.go',
            'arena/internal/episodestore': 'store_dual_cadence.go (new), store.go, archive.go',
            'arena/internal/brainview': 'brain5s.go, plane5s_status.go (new), logs.go, metrics.go, traces.go, validate.go',
            'arena/internal/brainexport': 'brainexport.go',
            'arena/internal/dataset': 'brainview5s.go (new), manifest.go',
            'inert_for_compounds': 'HYPOTHESIS: the changes are gated by ARENA_BRAIN_PLANE_5S=on or add BRAIN_5S fields; not '
                                   'verified by a compound run on f38adc38'},
        # (token, actuators in executor order) the catalog binds on this release (72427b7 implements them; source identical)
        'catalog_tokens': {'E3/v10': [['F-ERROR-RATE', 'F-POD-CRASH']],
                           'E4/v11': [['F-ERROR-RATE', 'F-POD-CRASH'], ['F-KAFKA-CONSUMER-SLOWDOWN', 'F-POD-CRASH'],
                                      ['F-SERVICE-LATENCY', 'F-POD-CRASH']]},
        'unsupported': {
            'F06': [RELEASE_CHANGE, 'operator directive: no F06-bearing experiment under guard v4 (GUARD-V5-RELEASE-CANDIDATE.md '
                                    ':11, IC1-GUARD-ADJUDICATION); guard v5 changes arena/internal/factory/guardbridge (a '
                                    'build); the bad-image records (f06/IMAGE-VERIFY) bind 72427b7 / image 85a3c4d4 and must be '
                                    're-made on the new release'],
            'IC-1': [RELEASE_CHANGE, 'its F06 member: guard v5 release + a bad image verified on that release (as F06)']},
        'notes': {
            'F02': 'rebound to f38adc38 (rules/f02_path_a.RELEASE_REVISION, family_inputs.RELEASE_GATE_TOKENS): refused by its own '
                   'activation until the operator re-adopts LIFT-F02-MTA-1 for the new Path A contract / lane control sha256s; '
                   'under the catalog the ORDINARY phase budget is the catalog budget (rules/f02_lane.launch_problems); the 5 '
                   'MEASURED Path A observations and ORDINARY 1 of 1 (72427b7) keep their meaning',
            'DC-1v2': 'rebound to f38adc38: needs the LIFT-F02-MTA-1 re-adoption (DC-1 v2 contract sha256) and the adoption of '
                      'evaluator compound-recovery.dc1v2 r2 (GATE_RELEASES 72427b7 + f38adc38); under the catalog the D-2 launch '
                      'budget is the catalog budget (rules/f02_lane.dc1_launch_problems); the D-2 K rule stays',
            'F01': 'last f38adc38 F01 episode ep-5e00019b5e5e5e5e5e5e INVALID (verdict preserved); the F01 observability rule '
                   '(branch factory-f01-observability-rule, parallel lane) applies when merged',
            'F07': 'deploy-time Kafka deadline non-answer can invalidate an episode before injection (fix 8ec1a9ff unbuilt)',
            'QW-1v2': 'deploy-time Kafka deadline non-answer can invalidate an episode before injection (fix 8ec1a9ff '
                      'unbuilt; ep-5e0001735e5e5e5e5e5e INVALID, ep-5e00012a5e5e5e5e5e5e VALID on 72427b7)'}},
}



def _consolidated_binding():
    """The consolidated candidate 3f5b8d5f (release-candidate-consolidated-f38adc38; arena tree 172e8d26): f38adc38 + guard v5 +
    the Kafka deploy retry. Evidence: `git rev-parse <rev>:<path>` equal at 3f5b8d5f and f38adc38 (verify_source); the build
    facts are family_inputs.CONSOLIDATED_BUILD (PENDING_BUILD until the post-build commit: nothing is in force meanwhile)."""
    from . import family_inputs as fi
    cb = fi.CONSOLIDATED_BUILD
    return {
        'release_id': cb['release_id'], 'candidate_sha256': cb['candidate_sha256'],
        'runtime_image': {'repository': 'localhost/arena-runtime', 'digest': cb['runtime_image_digest']},
        'guard_pin_sha256': '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69',   # guard v5 (GuardV5SHA256)
        'equivalent_to': 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad',
        'source_identity': {
            'arena/cmd/arena-gate/factoryrun.go': '4a3a207d4c47c8ac3809f5db5041b797b924e359',
            'arena/cmd/arena-gate/pre_injection_gate.go': 'bc61d5539fcfdd8ee8b57cf3f4aa97d8d81b1523',
            'arena/cmd/arena-gate/factory.go': '52d61b55987ad16072b355109b541ddf682c4561',
            'arena/cmd/arena-gate/experiment_v2.go': '10b0fde073d5b0bb1f8c8c6c40115b6ff55ba428',
            'arena/cmd/arena-gate/brain_plane_5s.go': '4999c3825a23d5ee904f8ac7fd25ac5b61759dab',
            'arena/cmd/arena-gate/run.go': '3a559b77e0dc2b8d7268dd6c65c45c43c29b0e27',
            'arena/internal/fault': '1b49bd87cf84137a55298936cce49d47c9d35535',
            'arena/internal/worldgen': '9a8be59accc8816400edfab8d0c77298571a23b2',
            'arena/internal/episodeharness': '80831f417c59d1d34707408cc610fdbe348bbf78',
            'arena/internal/dataset': '55da70a33ee5c828654b09dbe43b7530ef54d456',
            'arena/internal/factory/production': '62f55b8f01550eff01e0f1e5eced09c2b9f7e814',
            'arena/cmd/factory-plan': '178a97f0670f7f3bc85aefc6bf106f95d31b2274',
            'arena/cmd/factory-target': '5bafcb88ba01a8000539798ff9d3b192cebbe55f',
            'arena/Dockerfile.bad-deploy-v1': '56bc58e9fb6659547602280c258ad90a4136e813'},
        # every non-test, non-testdata arena file that differs f38adc38 -> 3f5b8d5f (git diff --name-only, VERIFIED)
        'source_differs': {
            'arena/internal/factory/guardbridge/guardbridge.go': 'guard v5 identity (GuardV5SHA256 4e42f9c6 is the only accepted '
                                                                 'guard; v4 refused, diagnostic only)',
            'arena/internal/factory/d9live/toolchain.go': 'ToolGuard = guard_v5_def010.py / GuardV5SHA256',
            'arena/internal/factory/d9live/d9livetest/fixture.go': 'test fixture for the v5 pin',
            'arena/internal/liveworld/kafka_qualification.go': 'deploy-time Kafka per-command deadline retry (bounded, total 3; '
                                                               'QW-1V2-KAFKA-RETRY-FIX.md); F07 / QW-1v2 deploy only',
            'inert_for_other_scenarios': 'HYPOTHESIS: guard v5 changes only the guard identity and the pod-list order of its '
                                         'IC-1 race check; the Kafka retry runs only for Kafka worlds'},
        # port review MAJOR-1: the compound tokens are CATALOG-only here, as on f38adc38 (family_inputs.RELEASE_SCENARIO_TOKENS
        # does not list 3f5b8d5f); every compound runs only while the catalog governs it (r1 M2 refuses it at prepare and GO
        # otherwise), so a re-adopted lift's legacy one-launch DC-1v2 grant is not usable on this release
        'catalog_tokens': {'E3/v10': [['F-ERROR-RATE', 'F-POD-CRASH']],
                           'E4/v11': [['F-ERROR-RATE', 'F-POD-CRASH'], ['F-KAFKA-CONSUMER-SLOWDOWN', 'F-POD-CRASH'],
                                      ['F-SERVICE-LATENCY', 'F-POD-CRASH']]},
        'unsupported': {},
        # F06 / IC-1 are SUPPORTED here only while these hold (catalog.route): guard v5 in the adopted policy, and the DEF-010
        # bad-image records verified for THIS release and its good image (planner.f06_problems, unchanged)
        'preconditions': {'F06': ['GUARD_V5_POLICY', 'F06_BAD_IMAGE_RECORDS'], 'IC-1': ['GUARD_V5_POLICY', 'F06_BAD_IMAGE_RECORDS']},
        'notes': {
            'F01': 'the F01 observability rule (branch factory-f01-observability-rule) is NOT merged; F01 runs under the existing '
                   'rules only',
            'F02': 'needs ONE LIFT-F02-MTA-1 re-adoption for the 3f5b8d5f contract shas (after the build fills '
                   'family_inputs.CONSOLIDATED_BUILD); under the catalog the ORDINARY budget is the catalog budget',
            'DC-1v2': 'needs the LIFT-F02-MTA-1 re-adoption WITH the DC-1 condition and the dc1v2 evaluator r2 adoption; under the '
                      'catalog the D-2 launch budget is the catalog budget',
            'F06': 'guard v5 release; supported only with a guard-v5 adopted policy and IMAGE-VERIFY / NODES-VERIFY made for this '
                   'release and good image (a new bad-v1 build: F06-BAD-IMAGE-PROCEDURE.md)',
            'IC-1': 'as F06 (its F06 member)',
            'QW-1v2': 'the Kafka deploy-time deadline retry (8ec1a9ff arena part) is in this release',
            'F07': 'the Kafka deploy-time deadline retry is in this release'},
    }


RELEASE_BINDINGS['3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53'] = _consolidated_binding()


def _live_binding():
    """The live-observation release 86dd1e4f (branch rc/odys-live-v1-arena; arena tree 922109c8): 3f5b8d5f + BLIND-2 window
    alignment, the opt-in live observation lane (15 s and BRAIN_5S live views), the ODYS recovery handoff with its intervention
    audit (refused by factory-run: C0) and the INTERVENED dataset reason. Evidence: `git rev-parse <rev>:<path>` equal at
    86dd1e4f and 3f5b8d5f (verify_source); the build facts are family_inputs.LIVE_BUILD (PENDING_BUILD until the post-build
    commit fills them from the build records: nothing is in force meanwhile)."""
    from . import family_inputs as fi
    lb = fi.LIVE_BUILD
    return {
        'release_id': lb['release_id'], 'candidate_sha256': lb['candidate_sha256'],
        'runtime_image': {'repository': 'localhost/arena-runtime', 'digest': lb['runtime_image_digest']},
        'guard_pin_sha256': '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69',   # guard v5, unchanged
        'equivalent_to': '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53',
        'source_identity': {
            'arena/cmd/arena-gate/pre_injection_gate.go': 'bc61d5539fcfdd8ee8b57cf3f4aa97d8d81b1523',
            'arena/cmd/arena-gate/factory.go': '52d61b55987ad16072b355109b541ddf682c4561',
            'arena/cmd/arena-gate/experiment_v2.go': '10b0fde073d5b0bb1f8c8c6c40115b6ff55ba428',
            'arena/cmd/arena-gate/brain_plane_5s.go': '4999c3825a23d5ee904f8ac7fd25ac5b61759dab',
            'arena/internal/fault': '1b49bd87cf84137a55298936cce49d47c9d35535',
            'arena/internal/worldgen': '9a8be59accc8816400edfab8d0c77298571a23b2',
            'arena/internal/factory': 'a6dbb7934ad53ed048727e65aebc0afc60a79431',
            'arena/cmd/factory-plan': '178a97f0670f7f3bc85aefc6bf106f95d31b2274',
            'arena/cmd/factory-target': '5bafcb88ba01a8000539798ff9d3b192cebbe55f',
            'arena/Dockerfile.bad-deploy-v1': '56bc58e9fb6659547602280c258ad90a4136e813',
            # the files that implement the E3/v10 and E4/v11 tokens, DC-1 and the gate inside the harness and the dataset
            'arena/internal/episodeharness/compound_e3_member.go': 'e37b75ffd2f677ce6ee79fe6e367ae97c3385f99',
            'arena/internal/episodeharness/compound_e4_causal.go': 'c40480077282b90f98be0c1b8057f86eb63ea758',
            'arena/internal/episodeharness/compound_dc1.go': '600feb9e28b7d2cce512a54ff95b3fd3c409e9b7',
            'arena/internal/episodeharness/compound_runtime.go': '09eff1e0b7034bd9d6cacec85f41ba920fde80cc',
            'arena/internal/episodeharness/scenario.go': '3a2c8b1755fa400b1fca08672c630c12b8553e75',
            'arena/internal/episodeharness/pre_injection_gate.go': '171ddfe39d7ac4861d6dfdd238ca4fff9478741e',
            'arena/internal/dataset/manifest_causal.go': 'b5b992fde6c5ad233b7288b763f53b7b36f7ffac',
            'arena/internal/dataset/manifest_gate.go': '5025efe3a83f761de18a7bbae1055592e1b31c4d'},
        # every non-test, non-testdata arena file that differs 3f5b8d5f -> 86dd1e4f (git diff --name-only, VERIFIED)
        'source_differs': {
            'arena/cmd/arena-gate': 'brain_live.go, brain_handoff.go, intervention_audit.go, noatime_*.go (new): the live lane, '
                                    'the handoff and its audit, each OFF unless its variable is set; run.go wires them; '
                                    'factoryrun.go only adds the refusal of ARENA_BRAIN_HANDOFF_DIR (C0); dataset.go marks an '
                                    'executed remediation INTERVENED',
            'arena/internal/episodeharness': 'onset.go: the observation window opens on a whole second (BLIND-2; every scenario); '
                                             'live_lane.go: the lane on its fixed schedule; remediation.go / runner.go: the '
                                             'handoff gate, the intervention audit, the lane lifecycle',
            'arena/internal/liveworld': 'episode_live_read.go: the record-nothing live reads (Factory step and BRAIN_5S)',
            'arena/internal/liveenv': 'live_observation.go: the live observation input',
            'arena/internal/remediation': 'handoff.go, audit.go (new), remediation.go: the handoff and its records',
            'arena/internal/dataset': 'admission.go: the INTERVENED reason',
            'inert_for_scenarios': 'HYPOTHESIS, offline-tested: without ARENA_BRAIN_LIVE_DIR (factory-run refuses the handoff and '
                                   'remediation) only BLIND-2 changes an episode (whole-second t0); a DC-1 compound with the '
                                   'handoff on keeps every predeclared instant (zz_odys_handoff_compound_test.go)'},
        'catalog_tokens': {'E3/v10': [['F-ERROR-RATE', 'F-POD-CRASH']],
                           'E4/v11': [['F-ERROR-RATE', 'F-POD-CRASH'], ['F-KAFKA-CONSUMER-SLOWDOWN', 'F-POD-CRASH'],
                                      ['F-SERVICE-LATENCY', 'F-POD-CRASH']]},
        'unsupported': {},
        'preconditions': {'F06': ['GUARD_V5_POLICY', 'F06_BAD_IMAGE_RECORDS'], 'IC-1': ['GUARD_V5_POLICY', 'F06_BAD_IMAGE_RECORDS']},
        'notes': {
            'F02': 'the pre-injection gate is not listed for this release (family_inputs.RELEASE_GATE_TOKENS): factoryrun.go '
                   'changed, so the gate evidence is not object-identical; F02 runs on 3f5b8d5f',
            'DC-1v2': 'as F02 (the gate)',
            'F03': 'the first live OBSERVE pilot of the live lane (ARENA_BRAIN_LIVE_DIR via live_campaign.py --live-observe)',
            'F06': 'supported only with a guard-v5 adopted policy and IMAGE-VERIFY / NODES-VERIFY made for this release and '
                   'its good image (a new bad-v1 build: F06-BAD-IMAGE-PROCEDURE.md)',
            'IC-1': 'as F06 (its F06 member)'},
    }


RELEASE_BINDINGS['86dd1e4f1cf3cd7733e6d31f04f0cfb930f70d04'] = _live_binding()


class CatalogRefused(ValueError):
    pass


# ---------------------------------------------------------------- the catalog (generated)
def _epoch(iso):
    return calendar.timegm(time.strptime(iso, '%Y-%m-%dT%H:%M:%SZ'))


def _iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


def _read(path):
    with open(path, 'rb') as f:
        return f.read()


def _sha_file(path):
    return hashlib.sha256(_read(path)).hexdigest()


def catalog_path(revision):
    return os.path.join(CATALOG_DIR, 'CATALOG-%s.json' % str(revision)[:8])


def _restrictions(key, pl, fi):
    r = []
    members = pl.COMPOUNDS[key]['members'] if key in pl.COMPOUNDS else (key,)
    if key in pl.COMPOUNDS:
        r.append({'id': 'RELATION', 'rule': 'planner.relation_problem (same service refused; independent: structurally '
                                            'independent non-entry services; causal: effect = cause or its direct callee)',
                  'enforced_by': 'planner.judge_compound'})
        if fi.VERSIONED_SCENARIOS.get(pl.COMPOUNDS[key]['scenario']):
            r.append({'id': 'MEMBER-ORDER', 'rule': 'non-F01 first, F-POD-CRASH second', 'enforced_by': 'family_inputs.build'})
    if 'F01' in members:
        r.append({'id': 'F01-OBSERVABILITY', 'rule': 'referenced, not duplicated: branch factory-f01-observability-rule',
                  'enforced_by': 'that branch, when merged', 'status': 'PENDING_MERGE'})
    if 'F02' in members:
        r.append({'id': 'F02-PATH-A', 'rule': 'measured-amplification screen behind the release pre-injection gate',
                  'enforced_by': 'rules/f02_path_a.py, rules/f02_lane.py, family_inputs.release_gate_problem'})
    if key == 'DC-1v2':
        r.append({'id': 'DC1V2-D2-K', 'rule': 'D-2 pre-sign B_pred x A x K x stress < ceiling (K = failure_retry_bound)',
                  'enforced_by': 'planner.dc1_presign, rules/f02_lane.dc1_effective'})
    if 'F04' in members:
        r.append({'id': 'F04-BOUNDED-LOCK', 'rule': 'one E2 fault, hold_ms %d, lock_rows 1, lock_timeout %d ms on every target '
                  'datastore, bounded-lock edge policy, PG route portforward, operator = the authorization approver'
                  % (pl.FAMILIES['F04']['params']['hold_ms'], _f4().LOCK_TIMEOUT_MS),
                  'enforced_by': 'rules/f04_bounded_lock.py (digest bound below), f04_governance.launch_problems, '
                                 'f04_governance.authority_problems, family_inputs.build'})
    if 'F06' in members:
        r.append({'id': 'F06-BAD-IMAGE', 'rule': 'DEF-010 strict swap to the verified bad-v1 image only (IMAGE-VERIFY / '
                  'NODES-VERIFY of this release); guard allowlist exactly as today; never a general image change',
                  'enforced_by': 'planner.f06_problems, planner.bad_deploy_allow, the guard'})
    if any(pl.FAMILIES[m].get('provider') for m in members):
        r.append({'id': 'PROVIDER-OPT-IN', 'rule': 'explicit --provider-opt-in <operator> per invocation',
                  'enforced_by': 'planner.offer_problem, family_inputs.build, campaign.scope_problems'})
    return r


def _f4():
    from .rules import f04_bounded_lock
    return f04_bounded_lock


def _entry(key, rev, b):
    from . import families, family_inputs as fi, planner as pl
    from .evaluator import compound_recovery as cr, compound_recovery_dc1 as crd
    comp = pl.COMPOUNDS.get(key)
    members = list(comp['members']) if comp else [key]
    acts = [pl.FAMILIES[m]['actuator'] for m in members]
    token = comp['scenario'] if comp and comp['scenario'] in fi.VERSIONED_SCENARIOS else None
    shape = pl.scenario_shape(key) if comp else 'E2'
    table = {'planner': comp if comp else pl.FAMILIES[key], 'members': {m: pl.FAMILIES[m] for m in members},
             'registry': {m: families.FAMILIES[m] for m in members}}
    e = {'scenario': key, 'kind': 'compound' if comp else 'family',
         'identity': {'scenario_identity': comp['id'] if comp else (pl.f02_path_a.SCENARIO_IDENTITY if key == 'F02' else
                                                                    'V2-%s:E2' % key), 'members': members,
                      'relationship': comp['relationship'] if comp else None, 'supersedes': (comp or {}).get('supersedes')},
         'executor': {'shape': shape, 'token': token, 'actuators': acts,
                      'params': {pl.FAMILIES[m]['actuator']: pl.FAMILIES[m]['params'] for m in members},
                      'pre_injection_gate': bool((comp or {}).get('gate')) or key == 'F02'},
         'contract_sha256': common.sha256_obj(table),
         'runtime_image': b['runtime_image']['digest'],
         'provider_consent': {'required': any(pl.FAMILIES[m].get('provider') for m in members),
                              'actuators': [a for a in acts if a in fi.PROVIDER_ACTUATORS],
                              'rule': 'explicit per-invocation --provider-opt-in <operator>; the catalog never supplies it'},
         'safety': {'policy': 'the adopted approved/POLICY-*.ADOPTED.json, bound by sha256 in the authorization',
                    'guard_pin_sha256': b['guard_pin_sha256'],
                    'traffic_share': min(pl.traffic_share(m) for m in members),
                    'limits': 'guard compiled ceilings + adopted policy, by reference; never stated or raised here'},
         'budget': {'source': 'the adopted catalog authorization scenarios.%s (launch_budget, cooldown_s)' % key,
                    'counts': 'runner GO uses (catalog ledger); plan-only never counts',
                    'science_samples': 'q1 VALID and q2 ADMIT only (EPISODE_SCIENCE.sample_rule)'},
         'seed': {'rule': '%s: fresh per selection, never reused, CONSUMED at the runner GO' % pl.STREAM_VERSION,
                  'enforced_by': 'planner.select / consumed_seeds / seed_go_problems / record_go_consumption'},
         'evaluation': {'verdict': 'independent sealed lifecycle verdict per episode (VALID or not)',
                        'episode_science': EPISODE_SCIENCE},
         'recovery_cleanup': {'cleanup': 'lifecycle CLEANUP always runs; next episode only after CLEAN + namespace absent '
                                         '(campaign.py); unsafe cleanup STOPs the campaign',
                              'experiment_restoration': 'ON (rule G)',
                              'application_remediation': {m: families.FAMILIES[m]['remediation'] for m in members}},
         'restrictions': _restrictions(key, pl, fi)}
    if key in cr.KEYS:
        e['evaluation']['recovery'] = {'contract_id': cr.CONTRACT['contract_id'], 'revision': cr.CONTRACT['contract_revision'],
                                       'contract_sha256': cr.CONTRACT_SHA256, 'adoption': cr.CONTRACT['adoption']['path']}
    if key == 'DC-1v2':
        e['evaluation']['recovery'] = {'contract_id': crd.CONTRACT['contract_id'], 'revision': crd.CONTRACT['contract_revision'],
                                       'contract_sha256': crd.CONTRACT_SHA256, 'releases': list(crd.GATE_RELEASES),
                                       'adoption': crd.CONTRACT['adoption']['path']}
    if 'F04' in members:
        e['rule_sha256'] = _f4().RULE_SHA256
    # release binding
    if key in b['unsupported']:
        cls, why = b['unsupported'][key]
        e.update(status=UNSUPPORTED, reason_class=cls, reason=why, release={'revision': rev, 'binding': None})
    elif e['executor']['pre_injection_gate'] and fi.release_gate_problem(token or 'E2', rev):
        e.update(status=UNSUPPORTED, reason_class=RELEASE_CHANGE, release={'revision': rev, 'binding': None},
                 reason=fi.release_gate_problem(token or 'E2', rev))
    elif token and token not in fi.RELEASE_SCENARIO_TOKENS.get(rev, ()):
        if acts in b['catalog_tokens'].get(token, []):
            e.update(status=SUPPORTED, release={'revision': rev, 'binding': 'CATALOG', 'equivalent_to': b['equivalent_to'],
                                                'evidence': 'source_identity (catalog release block)'})
        else:
            e.update(status=UNSUPPORTED, reason_class=RELEASE_CHANGE, release={'revision': rev, 'binding': None},
                     reason='the release does not implement %s for %s' % (token, acts))
    else:
        e.update(status=SUPPORTED, release={'revision': rev, 'binding': 'TABLE'})
    if key in b['notes']:
        e['note'] = b['notes'][key]
    if key in b.get('preconditions', {}):
        e['preconditions'] = list(b['preconditions'][key])
    return e


def build(revision):
    """The catalog document of a release, from the tables (raises CatalogRefused for a release without a binding block)."""
    b = RELEASE_BINDINGS.get(revision)
    if not b:
        raise CatalogRefused('no RELEASE_BINDINGS block for release %s' % str(revision)[:12])
    from . import families, planner as pl
    rel = {k: b[k] for k in ('release_id', 'candidate_sha256', 'runtime_image', 'guard_pin_sha256', 'equivalent_to',
                             'source_identity', 'source_differs')}
    rel['revision'] = revision
    return {'schema': SCHEMA, 'release': rel, 'scenario_order': list(SCENARIOS),
            'generated_from': {'families_registry_sha256': families.registry_sha256(),
                               'planner_families_sha256': common.sha256_obj(pl.FAMILIES),
                               'planner_compounds_sha256': common.sha256_obj(pl.COMPOUNDS),
                               'generator': 'ops/factory/v2/catalog.py build'},
            'entries': {k: _entry(k, revision, b) for k in SCENARIOS}}


def render(doc):
    return (json.dumps(doc, indent=1, sort_keys=True) + '\n').encode()


def validate(revision, path=None):
    """[] when the committed catalog file is exactly the one the tables generate now."""
    path = path or catalog_path(revision)
    try:
        want = render(build(revision))
    except CatalogRefused as e:
        return [str(e)]
    try:
        have = _read(path)
    except OSError as e:
        return ['catalog file unreadable: %s' % e]
    if have != want:
        return ['the catalog file %s is not the one the tables generate (sha256 %s, generated %s): tables drifted or the '
                'file was edited' % (path, hashlib.sha256(have).hexdigest()[:12], hashlib.sha256(want).hexdigest()[:12])]
    return []


def verify_source(revision, repo=REPO):
    """Re-derive the source-identity evidence with read-only git (`git rev-parse <rev>:<path>` at both revisions)."""
    b = RELEASE_BINDINGS.get(revision) or {}
    why = []
    for p, blob in sorted((b.get('source_identity') or {}).items()):
        for r in (revision, b.get('equivalent_to')):
            try:
                got = subprocess.run(['git', '-C', repo, 'rev-parse', '%s:%s' % (r, p)], capture_output=True, text=True,
                                     check=True).stdout.strip()
            except (OSError, subprocess.CalledProcessError) as e:
                why.append('%s at %s: git rev-parse failed (%s)' % (p, str(r)[:12], e))
                continue
            if got != blob:
                why.append('%s at %s is %s, the binding records %s' % (p, str(r)[:12], got[:12], blob[:12]))
    return why


def load(revision):
    """The committed catalog of a release, after validation (raises CatalogRefused)."""
    why = validate(revision)
    if why:
        raise CatalogRefused('; '.join(why))
    return common.read_json(catalog_path(revision))


# ---------------------------------------------------------------- lab facts (read-only, same rules as factory_cli.lab_context)
def installed(store_root):
    """(candidate, candidate file sha256) of <store>/releases/CANDIDATE.json; raises OSError / ValueError."""
    p = os.path.join(store_root, 'releases', 'CANDIDATE.json')
    raw = _read(p)
    return json.loads(raw), hashlib.sha256(raw).hexdigest()


def lab_scope(store_root):
    for p in reversed(sorted(glob.glob(os.path.join(store_root, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime)):
        try:
            s = common.read_json(p)
        except (OSError, ValueError):
            continue
        if s.get('decision') == 'APPROVE_LAB_INFRA' and s.get('operator_is_human') is True:
            return s
    return None


def adopted_policy(store_root):
    pols = sorted(glob.glob(os.path.join(store_root, 'approved', 'POLICY-*.ADOPTED.json')), key=os.path.getmtime)
    return pols[-1] if pols else None


def release_auth_expiry(store_root, cand, cand_sha, now):
    """The latest expires_at (epoch) of an unexpired human FACTORY_LAB authorization of exactly this candidate, or None."""
    best = None
    for p in glob.glob(os.path.join(store_root, 'approved', 'LAB-RELEASE-%s-*.json' % cand.get('release_id'))):
        try:
            r = common.read_json(p)
            t1 = _epoch(r['expires_at'])
        except (OSError, ValueError, KeyError, TypeError):
            continue
        if r.get('operator_is_human') is True and (r.get('release') or {}).get('candidate_sha256') == cand_sha and now < t1:
            best = t1 if best is None else max(best, t1)
    return best


# ---------------------------------------------------------------- the standing authorization
def auth_paths(store_root):
    d = os.path.join(store_root or '', 'approved')
    try:
        names = os.listdir(d)
    except OSError:
        return []
    return [os.path.join(d, n) for n in sorted(names, key=lambda n: int(AUTH_RE.match(n).group(1)) if AUTH_RE.match(n) else -1)
            if AUTH_RE.match(n)]


def revocation_path(store_root, auth_sha):
    return os.path.join(store_root, 'approved', REVOCATION_NAME % auth_sha)


SHAPE = {'release': dict, 'catalog': dict, 'runtime_image': dict, 'cluster': dict, 'policy': dict, 'scenarios': dict,
         'valid_from': str, 'valid_until': str, 'approver': str, 'schema': str, 'decision': str}


def shape_problems(doc):
    """Precise reasons a parsed record is not an authorization-shaped JSON object (empty = shaped)."""
    if not isinstance(doc, dict):
        return ['the authorization is not a JSON object (%s)' % type(doc).__name__]
    return ['field %s is missing or not a %s' % (k, t.__name__) for k, t in sorted(SHAPE.items()) if not isinstance(doc.get(k), t)]


def _record_problems(store_root, path, doc, sha, cand, cand_sha, now):
    """Record-level reasons an authorization is not in force (empty = in force)."""
    why = shape_problems(doc)
    if why:
        return why
    from . import family_inputs as fi
    pb = fi.pending_build_problem((cand.get('source') or {}).get('revision'))
    if pb:
        why.append(pb)
    st = os.lstat(path)
    if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) != 0o444:
        why.append('the authorization must be a read-only (0444) regular file')
    if os.path.lexists(os.path.join(store_root, 'STOP')):
        why.append('STOP latch present (%s)' % os.path.join(store_root, 'STOP'))
    if os.path.lexists(revocation_path(store_root, sha)):
        why.append('REVOKED by %s' % os.path.basename(revocation_path(store_root, sha)))
    if doc.get('schema') != AUTH_SCHEMA or doc.get('decision') != AUTH_DECISION:
        why.append('not an %s %s record' % (AUTH_DECISION, AUTH_SCHEMA))
    if doc.get('approver_is_human') is not True or not OPERATOR_RE.match(str(doc.get('approver') or '')):
        why.append('a named human approver is required (approver, approver_is_human true)')
    rev = (cand.get('source') or {}).get('revision')
    rel = doc.get('release') or {}
    if rel.get('revision') != rev or rel.get('release_id') != cand.get('release_id') or rel.get('candidate_sha256') != cand_sha:
        why.append('the authorization names release %s / candidate %s, the installed release is %s / %s' % (
            str(rel.get('revision'))[:12], str(rel.get('candidate_sha256'))[:12], str(rev)[:12], cand_sha[:12]))
    cat = doc.get('catalog') or {}
    cp = catalog_path(rev)
    try:
        csha = _sha_file(cp)
    except OSError:
        csha = None
    if cat.get('sha256') != csha or cat.get('release_revision') != rev:
        why.append('the authorization binds catalog %s, the committed catalog for %s is %s' % (
            str(cat.get('sha256'))[:12], str(rev)[:12], str(csha)[:12]))
    else:
        why += ['catalog: %s' % w for w in validate(rev)]
    b = RELEASE_BINDINGS.get(rev) or {}
    scope = lab_scope(store_root) or {}
    img = (doc.get('runtime_image') or {}).get('digest')
    if not img or img != (b.get('runtime_image') or {}).get('digest') or img != (scope.get('runtime_image') or {}).get('digest'):
        why.append('runtime image %s is not the catalog release image %s and the lab scope image %s' % (
            str(img)[:19], str((b.get('runtime_image') or {}).get('digest'))[:19], str((scope.get('runtime_image') or {}).get('digest'))[:19]))
    if (cand.get('guard') or {}).get('pin_sha256') != b.get('guard_pin_sha256'):
        why.append('the installed guard pin %s is not the catalog release guard pin' % str((cand.get('guard') or {}).get('pin_sha256'))[:12])
    pol = adopted_policy(store_root)
    if not pol or (doc.get('policy') or {}).get('sha256') != _sha_file(pol):
        why.append('the authorization binds policy %s, the adopted policy is %s' % (
            str((doc.get('policy') or {}).get('sha256'))[:12], _sha_file(pol)[:12] if pol else None))
    c = doc.get('cluster') or {}
    if not (c.get('context') and c.get('uid')):
        why.append('the authorization must name the cluster context and uid')
    try:
        t0, t1 = _epoch(doc['valid_from']), _epoch(doc['valid_until'])
        if now < t0:
            why.append('not yet valid (valid_from %s)' % doc['valid_from'])
        if now >= t1:
            why.append('expired at %s' % doc['valid_until'])
        rx = release_auth_expiry(store_root, cand, cand_sha, now)
        if rx is None:
            why.append('no unexpired human FACTORY_LAB authorization of the installed release')
        elif t1 >= rx:
            why.append('valid_until %s is at or after the release authorization expiry (%s)' % (doc['valid_until'], _iso(rx)))
        sx = _epoch(scope['expires_at']) if scope.get('expires_at') else None
        if sx is None or now >= sx:
            why.append('the lab scope is missing or expired')
        elif t1 >= sx:
            why.append('valid_until %s is at or after the lab scope expiry (%s)' % (doc['valid_until'], scope['expires_at']))
    except (KeyError, ValueError, TypeError, OverflowError):
        why.append('valid_from / valid_until must be YYYY-MM-DDTHH:MM:SSZ')
    sc = doc.get('scenarios')
    if not isinstance(sc, dict) or not sc:
        why.append('scenarios must name at least one scenario with launch_budget and cooldown_s')
    return why


def governing(store_root, now=None):
    """(record or None, problems). record = {'path', 'sha256', 'doc'} of the highest-numbered CATALOG-AUTH-<n>.json that names
    the installed release; None (and []) when there is none: every caller then behaves exactly as without the catalog."""
    now = time.time() if now is None else now
    if not store_root:
        return None, []
    try:
        cand, cand_sha = installed(store_root)
    except (OSError, ValueError):
        return None, []
    rev = (cand.get('source') or {}).get('revision')
    for p in reversed(auth_paths(store_root)):
        try:
            raw = _read(p)
            doc = json.loads(raw)
        except (OSError, ValueError) as e:
            return {'path': p, 'sha256': None, 'doc': {}}, ['authorization %s unreadable: %s (fail closed)' % (p, e)]
        rel = doc.get('release') if isinstance(doc, dict) else None
        if isinstance(rel, dict) and rel.get('revision') != rev:
            continue   # a record of another release never governs this one
        # a malformed record (not an object, no release object) cannot be ruled out as this release's: it governs, refused
        rec = {'path': p, 'sha256': hashlib.sha256(raw).hexdigest(), 'doc': doc}
        try:
            return rec, replaced_problems(store_root, p, rec['sha256']) + _record_problems(store_root, p, doc, rec['sha256'],
                                                                                         cand, cand_sha, now)
        except Exception as e:   # noqa: BLE001 - an unverifiable record is not in force
            return rec, ['the authorization could not be verified: %s: %s (fail closed)' % (type(e).__name__, e)]
    return None, []


# ---------------------------------------------------------------- the use ledger
TMP_PREFIX = '.tmp-'
USE_NAME_RE = re.compile(r'^[A-Za-z0-9-]+\.[0-9]+\.json$')


def ledger_names(store_root):
    """{authorization basename: {ledger sha256 dirs whose uses name it}} over <store>/catalog-uses (read-only; unreadable
    entries are reported under the key None)."""
    out = {}
    root = os.path.join(store_root or '', USES_DIR)
    try:
        dirs = sorted(os.listdir(root)) if os.path.isdir(root) else []
    except OSError:
        return {None: {'<unreadable %s>' % root}}
    for sha in dirs:
        d = os.path.join(root, sha)
        try:
            # only use-record names are scanned (a stray file such as .DS_Store in an old ledger must not void the current
            # record); a use-named file that cannot be read still fails closed below
            names = [n for n in os.listdir(d) if not n.startswith(TMP_PREFIX) and USE_NAME_RE.match(n)]
        except OSError:
            out.setdefault(None, set()).add(sha)
            continue
        for n in names:
            try:
                out.setdefault(common.read_json(os.path.join(d, n)).get('authorization'), set()).add(sha)
            except (OSError, ValueError, AttributeError):
                out.setdefault(None, set()).add(sha)
    return out


def replaced_problems(store_root, path, sha):
    """Port review MINOR-2: [] unless a use ledger names this authorization's basename under ANOTHER sha256 (the record was
    replaced after it was used: its budget would silently restart) or a ledger is unreadable."""
    ln = ledger_names(store_root)
    why = []
    other = sorted(s for s in ln.get(os.path.basename(path), set()) if s != sha)
    if other:
        why.append('authorization %s was replaced after use: the use ledger(s) %s recorded uses of that name under another '
                   'sha256 (fail closed; a new authorization needs a new, higher n)' % (
                       os.path.basename(path), ', '.join(s[:12] for s in other)))
    if None in ln:
        why.append('the catalog use ledger has unreadable entries %s (fail closed)' % sorted(ln[None]))
    return why


def uses_dir(store_root, auth_sha):
    return os.path.join(store_root, USES_DIR, auth_sha)


def read_uses(store_root, auth_sha):
    """(uses sorted by seq, problems). The chain must be contiguous: seq 1..n, each prev_sha256 the previous file's sha256."""
    d = uses_dir(store_root, auth_sha)
    if not os.path.lexists(d):
        return [], []
    out, why = [], []
    try:
        names = sorted(os.listdir(d))
    except OSError as e:
        return [], ['the catalog use ledger %s is unreadable (%s): fail closed' % (d, e)]
    for n in names:
        p = os.path.join(d, n)
        if n.startswith(TMP_PREFIX):
            continue   # an unlinked write-in-progress (record_use): never a use; the use exists only once linked complete
        if not USE_NAME_RE.match(n):
            why.append('unexpected file %s in the catalog use ledger: fail closed' % n)
            continue
        try:
            raw = _read(p)
            u = json.loads(raw)
            out.append(dict(u, _path=p, _sha256=hashlib.sha256(raw).hexdigest()))
        except (OSError, ValueError) as e:
            why.append('catalog use %s unreadable (%s): fail closed' % (n, e))
    out.sort(key=lambda u: u.get('seq') if isinstance(u.get('seq'), int) else -1)
    prev = None
    for i, u in enumerate(out, 1):
        if u.get('seq') != i or u.get('prev_sha256') != prev or u.get('authorization_sha256') != auth_sha \
                or os.path.basename(u['_path']) != '%s.%s.json' % (u.get('scenario'), u.get('slot')):
            why.append('the catalog use ledger is broken at %s (seq / chain / name): fail closed' % os.path.basename(u['_path']))
            break
        prev = u['_sha256']
    return out, why


def _own(u, own_run):
    return bool(own_run) and os.path.realpath(str(u.get('run_dir') or '')) == os.path.realpath(own_run)


def route(store_root, scenario, now=None, cluster_uid=None, own_run=None):
    """The catalog state of one scenario: {'state', 'auth', 'entry', 'problems', 'used', 'budget'}.
    NONE no authorization names the installed release (legacy route, unchanged); NOT_IN_FORCE one does but is not in force
    (problems); NOT_LISTED in force, scenario not listed; GOVERNED listed and every check passes; REFUSED listed, a check
    fails. own_run (lifecycle after the GO): that run's own use is not counted against budget or cooldown."""
    now = time.time() if now is None else now
    rec, why = governing(store_root, now)
    out = {'state': NONE, 'auth': rec, 'entry': None, 'problems': [], 'used': 0, 'budget': None}
    if rec is None:
        return out
    if why:
        return dict(out, state=NOT_IN_FORCE, problems=why)
    doc = rec['doc']
    lim = (doc.get('scenarios') or {}).get(scenario)
    if lim is None:
        return dict(out, state=NOT_LISTED)
    p = []
    try:
        cat = load(doc['release']['revision'])
        entry = cat['entries'].get(scenario)
    except (CatalogRefused, KeyError, OSError, ValueError) as e:
        return dict(out, state=REFUSED, problems=['catalog: %s' % e])
    out['entry'] = entry
    if not entry or entry.get('status') != SUPPORTED:
        p.append('%s is %s on this release: %s' % (scenario, (entry or {}).get('status'), (entry or {}).get('reason')))
    if 'F04' in ((entry or {}).get('identity') or {}).get('members', []) and entry.get('rule_sha256') != _f4().RULE_SHA256:
        p.append('the F04 bounded-lock rule digest %s is not the catalog entry\'s %s' % (_f4().RULE_SHA256[:12], str(entry.get('rule_sha256'))[:12]))
    p += precondition_problems(store_root, cat, entry)
    budget, cool = lim.get('launch_budget') if isinstance(lim, dict) else None, lim.get('cooldown_s') if isinstance(lim, dict) else None
    if not (isinstance(budget, int) and not isinstance(budget, bool) and budget >= 1) or \
            not (isinstance(cool, int) and not isinstance(cool, bool) and cool >= 0):
        p.append('scenarios.%s needs an integer launch_budget >= 1 and cooldown_s >= 0' % scenario)
        budget = 0
    if cluster_uid is not None and (doc.get('cluster') or {}).get('uid') != cluster_uid:
        p.append('the cluster uid %s is not the authorized %s' % (cluster_uid, (doc.get('cluster') or {}).get('uid')))
    uses, uwhy = read_uses(store_root, rec['sha256'])
    p += uwhy
    mine = [u for u in uses if u.get('scenario') == scenario and not _own(u, own_run)]
    out.update(used=len(mine), budget=budget)
    if budget and len(mine) >= budget:
        p.append('the %s launch budget of %s is used (%d of %d); a new catalog authorization is required' % (
            scenario, os.path.basename(rec['path']), len(mine), budget))
    if mine and isinstance(cool, int) and cool > 0:
        try:
            last = max(_epoch(u['used_at']) for u in mine)
            if now < last + cool:
                p.append('%s cooldown active: last launch %s, next allowed %s' % (scenario, _iso(last), _iso(last + cool)))
        except (KeyError, ValueError, TypeError):
            p.append('a %s use has no readable used_at: fail closed' % scenario)
    return dict(out, state=REFUSED if p else GOVERNED, problems=p)


def precondition_problems(store_root, cat, entry):
    """The entry's release preconditions (F06 / IC-1 on a guard-v5 release): [] when each holds now, else why. Fail closed."""
    p = []
    for pre in (entry or {}).get('preconditions') or []:
        try:
            if pre == 'GUARD_V5_POLICY':
                from . import safety_policy
                pin = safety_policy.effective_limits(common.read_json(adopted_policy(store_root)))['limits']['guard.pin_sha256']
                want = cat['release']['guard_pin_sha256']
                if pin != want:
                    p.append('%s needs an adopted policy pinning guard %s; the adopted policy pins %s' % (
                        entry['scenario'], want[:12], str(pin)[:12]))
            elif pre == 'F06_BAD_IMAGE_RECORDS':
                from . import planner
                scope = lab_scope(store_root) or {}
                img = '%s@%s' % ((scope.get('runtime_image') or {}).get('repository'), (scope.get('runtime_image') or {}).get('digest'))
                fp = planner.f06_problems(store_root, runtime_image=img, revision=cat['release']['revision'])[1]
                p += ['%s bad-image records: %s' % (entry['scenario'], x) for x in fp]
            else:
                p.append('unknown precondition %r (fail closed)' % pre)
        except Exception as e:   # noqa: BLE001 - an unverifiable precondition refuses
            p.append('%s precondition %s could not be verified: %s: %s' % (entry.get('scenario'), pre, type(e).__name__, e))
    return p


def catalog_only_problem(store_root, key, r=None):
    """Port review MAJOR-1: a scenario whose catalog entry on the INSTALLED release carries release preconditions (F06 / IC-1 on
    the guard-v5 release) runs only through the catalog: the refusal when its route is not GOVERNED, else None. None for every
    release / entry without preconditions (f38adc38: byte-identical behaviour)."""
    try:
        rev = installed(store_root)[0]['source']['revision']
    except (OSError, ValueError, KeyError, TypeError):
        return None
    if rev not in RELEASE_BINDINGS or key not in (RELEASE_BINDINGS[rev].get('preconditions') or {}):
        return None
    r = r or route(store_root, key)
    if r['state'] == GOVERNED:
        return None
    return ('%s on %s runs only through the catalog (preconditions %s); the catalog route is %s%s' % (
        key, rev[:12], ' + '.join(RELEASE_BINDINGS[rev]['preconditions'][key]), r['state'],
        (': ' + '; '.join(r['problems'])) if r.get('problems') else ''))


def spec_scenario(spec):
    """The catalog key a spec stands for (steps' families + executor token), or None."""
    from . import family_inputs as fi, planner as pl
    fams = tuple(s.get('family') for s in (spec or {}).get('steps') or [] if isinstance(s, dict))
    tok = (spec or {}).get('executor_scenario')
    if len(fams) == 1:
        return fams[0] if fams[0] in FAMILY_KEYS and tok is None else None
    for k in COMPOUND_KEYS:
        c = pl.COMPOUNDS[k]
        ctok = c['scenario'] if c['scenario'] in fi.VERSIONED_SCENARIOS else None
        if tuple(c['members']) == fams and ctok == tok:
            return k
    return None


def token_key(token, actuators):
    """The compound key whose executor is exactly (token, actuators), or None."""
    from . import planner as pl
    for k in COMPOUND_KEYS:
        c = pl.COMPOUNDS[k]
        if c['scenario'] == token and [pl.FAMILIES[m]['actuator'] for m in c['members']] == list(actuators):
            return k
    return None


def token_problem(store_root, token, actuators, revision, cluster_uid=None, now=None):
    """None when an in-force authorization makes this (token, actuators) executable on `revision` through the catalog's
    evidence-backed binding (family_inputs.release_token_problem refused it), else the reason (for a refusal message)."""
    key = token_key(token, actuators)
    r = route(store_root, key, now, cluster_uid) if key else {'state': NONE}
    if r['state'] == NONE:
        return 'no catalog authorization for this release'
    if r['state'] != GOVERNED:
        return 'catalog route for %s: %s' % (key, '; '.join(r['problems']) or r['state'])
    rel = (r['entry'] or {}).get('release') or {}
    if rel.get('binding') != 'CATALOG' or rel.get('revision') != revision:
        return 'the catalog entry %s does not bind %s on %s' % (key, token, str(revision)[:12])
    return None


def f04_route(approved_root, own_run=None, now=None):
    """(approver, problems) of the catalog F04 route (family_inputs.f04_activation calls this only when the lift refuses).
    (None, []) when no authorization names the installed release: the caller's lift problems stand unchanged."""
    store_root = os.path.dirname(os.path.abspath(approved_root)) if approved_root else None
    r = route(store_root, 'F04', now, own_run=own_run)
    if r['state'] == NONE:
        return None, []
    if r['state'] != GOVERNED:
        return None, ['catalog F04 route %s: %s' % (r['state'], '; '.join(r['problems']) or 'F04 is not listed')]
    return r['auth']['doc']['approver'], []


def go_problems(store_root, spec, environment, now=None):
    """(route or None, problems) at the runner GO, under the seed lock. None/[] when the spec is not catalog-governed (state
    NONE or not listed and not dependent on the catalog). A spec that needs the catalog route (an F04 without a verified lift,
    or a CATALOG-bound token) and does not have it is refused here as well (an authorization may lapse between prepare and GO)."""
    from . import family_inputs as fi
    key = spec_scenario(spec)
    uid = ((environment or {}).get('cluster') or {}).get('uid')
    r = route(store_root, key, now, cluster_uid=uid) if key else {'state': NONE, 'problems': []}
    if r['state'] == GOVERNED:
        return r, []
    if r['state'] == REFUSED:
        return None, ['catalog %s: %s' % (key, '; '.join(r['problems']))]
    # review r1 M2: in every other state (NONE included) a versioned executor token the installed release does not implement
    # by the table can only have been prepared under a catalog record that is no longer in force: refused here
    tok = (spec or {}).get('executor_scenario')
    if tok in fi.VERSIONED_SCENARIOS:
        try:
            rev = installed(store_root)[0]['source']['revision']
            tp = fi.release_token_problem(tok, rev)
        except (OSError, ValueError, KeyError, TypeError) as e:
            tp = 'the installed release is unreadable (%s)' % e
        if tp:
            return None, ['%s (%s) needs the catalog route, which is %s: %s; %s' % (
                key, tok, r['state'], '; '.join(r['problems']) or 'no in-force catalog authorization lists it', tp)]
    co = catalog_only_problem(store_root, key, r) if key else None
    if co:
        return None, [co]
    if not key or r['state'] == NONE:
        return None, []
    needs = False
    if key == 'F04':
        needs = bool(fi.f04_lift_activation(os.path.join(store_root, 'approved'))[1])
    else:
        try:
            cat = load(installed(store_root)[0]['source']['revision'])
            needs = ((cat['entries'].get(key) or {}).get('release') or {}).get('binding') == 'CATALOG'
        except (CatalogRefused, OSError, ValueError, KeyError):
            needs = True
    if needs:
        return None, ['%s needs the catalog route, which is %s: %s' % (key, r['state'], '; '.join(r['problems']) or 'not listed')]
    return None, []


def record_use(store_root, r, plan_path, spec, environment, now=None):
    """The write-once, hash-chained catalog use of one GO (O_EXCL on <KEY>.<slot>.json, slot <= budget, fsync, 0444).
    Called only by factory_episode._authorize_locked, under the seed lock, before the seed consumption and the GO file.
    Raises OSError / ValueError when it cannot be recorded (the GO is refused)."""
    now = time.time() if now is None else now
    auth_sha = r['auth']['sha256']
    key = spec_scenario(spec)
    uses, why = read_uses(store_root, auth_sha)
    if why:
        raise ValueError('; '.join(why))
    slot = 1 + len([u for u in uses if u.get('scenario') == key])
    if slot > r['budget']:
        raise ValueError('the %s launch budget is used' % key)
    plan = common.read_json(plan_path)
    doc = {'schema': USE_SCHEMA, 'authorization_sha256': auth_sha, 'authorization': os.path.basename(r['auth']['path']),
           'scenario': key, 'slot': slot, 'seq': len(uses) + 1, 'prev_sha256': uses[-1]['_sha256'] if uses else None,
           'episode_id': (plan.get('expected_episode') or {}).get('episode_id'), 'seed': spec.get('seed'),
           'run_dir': os.path.dirname(os.path.abspath(plan_path)), 'plan_sha256': _sha_file(plan_path),
           'cluster_uid': ((environment or {}).get('cluster') or {}).get('uid'),
           'catalog_sha256': (r['auth']['doc'].get('catalog') or {}).get('sha256'),
           'used_at': _iso(now),
           'note': 'written at the runner GO before seed consumption and the GO file: one launch of the catalog budget, '
                   'whatever the outcome; scientific samples count only q1 VALID + q2 ADMIT'}
    d = uses_dir(store_root, auth_sha)
    os.makedirs(d, mode=0o700, exist_ok=True)
    path = os.path.join(d, '%s.%d.json' % (key, slot))
    # complete-or-absent (like the GO file): write a temp file, fsync, then link it to the slot name (link never replaces)
    tmp = os.path.join(d, '%s%s.%d.%d' % (TMP_PREFIX, key, slot, os.getpid()))
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
        with os.fdopen(fd, 'w') as f:
            json.dump(doc, f, indent=1, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        os.link(tmp, path)
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass
    dfd = os.open(d, os.O_RDONLY)
    try:
        os.fsync(dfd)
    finally:
        os.close(dfd)
    return {'path': path, 'sha256': _sha_file(path), 'scenario': key, 'slot': slot}


# ---------------------------------------------------------------- read-only reports
def usage(store_root, science_paths=()):
    """Per authorization and scenario: launches (GO uses) and scientific samples (q1 VALID and q2 ADMIT only)."""
    lines, files = {}, []
    for p in science_paths or ():
        files.append({'path': os.path.abspath(p), 'sha256': _sha_file(p)})
        with open(p, encoding='utf-8') as f:
            for ln in f:
                if ln.strip():
                    r = json.loads(ln)
                    r = r if isinstance(r, dict) else {}
                    ok = r.get('schema') == EPISODE_SCIENCE['schema'] and (r.get('q1') or {}).get('verdict') == 'VALID' \
                        and (r.get('q2') or {}).get('verdict') == 'ADMIT'
                    lines.setdefault(r.get('episode_id'), []).append(ok)
    # a sample only when EVERY line for the episode is a schema-valid Q1 VALID + Q2 ADMIT record (a duplicate or conflicting
    # line never upgrades an episode)
    sci = {e: ('VALID', 'ADMIT') if v and all(v) else None for e, v in lines.items()}
    out = {'science_records': files, 'sample_rule': EPISODE_SCIENCE['sample_rule'], 'authorizations': []}
    for p in auth_paths(store_root):
        try:
            sha = _sha_file(p)
            doc = common.read_json(p)
        except (OSError, ValueError) as e:
            out['authorizations'].append({'path': p, 'problem': str(e)})
            continue
        uses, why = read_uses(store_root, sha)
        per = {}
        for k, lim in sorted((doc.get('scenarios') or {}).items()):
            mine = [u for u in uses if u.get('scenario') == k]
            per[k] = {'launch_budget': (lim or {}).get('launch_budget'), 'launches': len(mine),
                      'science_samples': sum(1 for u in mine if sci.get(u.get('episode_id')) == ('VALID', 'ADMIT')),
                      'not_sampled': sorted(u.get('episode_id') for u in mine if sci.get(u.get('episode_id')) != ('VALID', 'ADMIT'))}
        out['authorizations'].append({'path': p, 'sha256': sha, 'ledger_problems': why, 'scenarios': per,
                                      'revoked': os.path.lexists(revocation_path(store_root, sha))})
    return out


def check(store_root=None, revision=None, verify_src=False, now=None):
    """The read-only compatibility table: every scenario -> executable contract, binding, consent, status, and (with a
    store) its current catalog route state. Never writes."""
    if revision is None and store_root:
        revision = installed(store_root)[0]['source']['revision']
    doc = build(revision)
    rep = {'revision': revision, 'catalog_path': catalog_path(revision), 'catalog_problems': validate(revision),
           'source_problems': verify_source(revision) if verify_src else None, 'rows': []}
    try:
        rep['catalog_sha256'] = _sha_file(catalog_path(revision))
    except OSError:
        rep['catalog_sha256'] = None
    for k in SCENARIOS:
        e = doc['entries'][k]
        row = {'scenario': k, 'identity': e['identity']['scenario_identity'], 'token': e['executor']['token'] or e['executor']['shape'],
               'actuators': e['executor']['actuators'], 'binding': e['release']['binding'], 'image': e['runtime_image'][:19],
               'consent': 'REQUIRED' if e['provider_consent']['required'] else '-', 'contract': e['contract_sha256'][:12],
               'evaluator': (e['evaluation'].get('recovery') or {}).get('contract_id', 'lifecycle verdict') + ' + episode_science Q1/Q2',
               'status': e['status'] + (' (%s)' % e['reason_class'] if e.get('reason_class') else '') +
               (' [requires %s]' % ' + '.join(e['preconditions']) if e.get('preconditions') else '')}
        if store_root:
            r = route(store_root, k, now)
            row['route'] = r['state']
            row['route_problems'] = r['problems']
        rep['rows'].append(row)
    return rep


def main_check(store_root, revision=None, verify_src=False, say=print):
    rep = check(store_root, revision, verify_src)
    say('catalog %s (sha256 %s) for release %s: %s' % (rep['catalog_path'], str(rep['catalog_sha256'])[:12], rep['revision'][:12],
                                                     'VALID' if not rep['catalog_problems'] else rep['catalog_problems']))
    if verify_src:
        say('source identity evidence: %s' % ('VERIFIED (git rev-parse at both revisions)' if not rep['source_problems'] else rep['source_problems']))
    for r in rep['rows']:
        say('%-7s %-22s %-7s %-8s %-8s %-41s %s%s' % (r['scenario'], r['identity'], r['token'], r['binding'] or '-', r['consent'],
                                                   r['status'], r['evaluator'],
                                                   ('  route %s %s' % (r['route'], '; '.join(r['route_problems'])[:160])) if 'route' in r else ''))
    return 0 if not rep['catalog_problems'] and not rep['source_problems'] else 3


if __name__ == '__main__':
    raise SystemExit('run through: python3 -I -B ops/factory/v2/cli.py factory catalog check|build|usage')
