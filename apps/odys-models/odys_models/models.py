"""One scoring function per stream, shared by golden-vector parity and SHADOW inference.

Every scorer takes an ArrayBlock (odys_ml2b.arrays.ArrayBlock built by `block()`: X NaN where empty, routing flags,
index episode/window_index/service only, no label/phase/arm) and returns (score, status, contributions):
  score  float64 per row, NaN unless status == 0
  status 0 SCORED, 1 INSUFFICIENT_HISTORY, 2 UNSEEN_SERVICE, 3 MISSING_REQUIRED_INPUT (odys_ml2b.detectors)
  contributions  None, or per row a list of (name, value)

M1, M2: the hash-verified pickled detectors' own score() (pickle only; no native format exists).
M3: autoencoder.json weights + its embedded, identity-checked pipeline state, through the research classes'
    transform/_forward/_masked_mse (no pickle).
M4: xgboost-model.json through the native Booster (no pickle).
M5-D01/D02: the custody-verified adapter v1.3 and its own ArrayBlock bridge (the inventory's inference entry point). The
    fitted model is rebuilt as the training executor built it and must reproduce the published identity. Wired, but
    reachable only behind golden-vector parity (runner.view_gates), which no M5 stream has: both streams abstain.
"""
import json
import os

from . import common

STATUS_NAMES = {0: 'SCORED', 1: 'INSUFFICIENT_HISTORY', 2: 'UNSEEN_SERVICE', 3: 'MISSING_REQUIRED_INPUT'}


def block(X, features, episode, window_index, service, routing):
    import numpy as np
    from odys_ml2b.arrays import ArrayBlock
    X = np.array(X, dtype=np.float64)
    index = {'episode': np.array(episode, dtype=object), 'window_index': np.array(window_index, dtype=np.int32),
             'service': np.array(service, dtype=object)}
    return ArrayBlock(X, ~np.isnan(X), np.zeros(X.shape, dtype=np.int8), features, index,
                      np.array(routing, dtype=np.float64), {'kind': 'VIEW', 'purpose': 'ODYS_SHADOW_INFERENCE'})


class _Pickled:
    def __init__(self, spec):
        import joblib
        self.spec = spec
        self.det = joblib.load(spec.file_path(spec.scoring_file))
        if tuple(self.det.features) != tuple(spec.features):
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', '%s detector features differ from inventory features_ordered' % spec.stream_id)
        if self.det.min_window_index != spec.min_window_index:
            raise common.TrustError('BUNDLE_TRUST_FAILED', '%s detector min_window_index %s != inventory %s' % (spec.stream_id, self.det.min_window_index, spec.min_window_index))
        if self.det.pipeline.identity() != spec.raw['preprocessing_identity']:
            raise common.TrustError('BUNDLE_TRUST_FAILED', '%s pipeline identity differs from inventory preprocessing_identity' % spec.stream_id)
        self.contribution_method = None


class RulesScorer(_Pickled):
    contribution_method = 'RULE_TERMS'

    def __init__(self, spec):
        super().__init__(spec)
        self.contribution_method = 'RULE_TERMS'

    def score(self, blk):
        import numpy as np
        s, st = self.det.score(blk)
        S, _ = self.det.evidence(blk)      # per-rule train-normal tail evidence; the score is their max (aggregation=max)
        contrib = [[(rid, float(v[i])) for rid, v in S.items() if not np.isnan(v[i])] if st[i] == 0 else [] for i in range(len(blk))]
        return np.asarray(s, dtype=float), np.asarray(st), contrib


class IForestScorer(_Pickled):
    def score(self, blk):
        import numpy as np
        s, st = self.det.score(blk)
        return np.asarray(s, dtype=float), np.asarray(st), None   # no genuine per-feature attribution for IsolationForest


class AutoencoderScorer:
    contribution_method = 'RECONSTRUCTION_ERROR'

    def __init__(self, spec):
        from odys_ml2b.preprocess import Pipeline
        self.spec = spec
        ae = common.read_json(spec.file_path('autoencoder.json'))
        pj = common.read_json(spec.file_path('pipeline.json'))
        if ae.get('schema') != 'odys.ml2b.autoencoder.v1' or ae['features'] != spec.features:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'M3 autoencoder.json schema/features differ from the inventory')
        if ae['pipeline']['sha256'] != pj['sha256'] or pj['sha256'] != spec.raw['preprocessing_identity']:
            raise common.TrustError('BUNDLE_TRUST_FAILED', 'M3 pipeline identity differs between autoencoder.json, pipeline.json and inventory')
        self.pipe = Pipeline.from_json(json.dumps(ae['pipeline']), expected_sha256=spec.raw['preprocessing_identity'])
        self.w = ae['weights']
        self.kept = self.pipe.state['kept']

    def score(self, blk):
        import numpy as np
        from odys_ml2b.detectors import AutoencoderDetector, _status_after, STATUS_MISSING
        Z, obs, st = self.pipe.transform(blk)
        st = _status_after(blk, st, self.spec.min_window_index)
        # row by row: a batched matmul may round a row differently depending on how many rows share the call (BLAS
        # blocking), which would make a score depend on the size of the view; one row per call makes it a function
        # of that row alone (prefix invariance is exact, not within 1e-15)
        R = np.vstack([AutoencoderDetector._forward(self.w['coefs'], self.w['intercepts'], self.w['activation'], Z[i:i + 1])
                       for i in range(Z.shape[0])]) if Z.shape[0] else Z.copy()
        s = AutoencoderDetector._masked_mse(R, Z, obs)
        st[(st == 0) & np.isnan(s)] = STATUS_MISSING
        s = np.array(s, dtype=float)
        s[st != 0] = np.nan
        n_obs = np.maximum(obs.sum(axis=1), 1)
        E = (R - Z) ** 2 * obs / n_obs[:, None]        # exact decomposition: row sum == score
        contrib = [[(f, float(E[i, j])) for j, f in enumerate(self.kept) if obs[i, j]] if st[i] == 0 else [] for i in range(len(blk))]
        return s, st, contrib


class XGBoostScorer:
    contribution_method = 'TREE_SHAP'

    def __init__(self, spec):
        import xgboost
        self.xgb, self.spec = xgboost, spec
        pj = common.read_json(spec.file_path('pipeline.json'))['state']
        if pj['spec']['mode'] != 'NONE' or pj['kept'] != spec.features or pj['features_in'] != spec.features:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'M4 pipeline.json feature order differs from the inventory (model stores no names)')
        self.bst = xgboost.Booster(model_file=spec.file_path('xgboost-model.json'))
        self.bst.set_param({'nthread': 2})
        if self.bst.num_features() != len(spec.features):
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'M4 booster has %d inputs, inventory %d' % (self.bst.num_features(), len(spec.features)))

    def score(self, blk):
        import numpy as np
        from odys_ml2b.detectors import _status_after
        X = np.asarray(blk.X, dtype=np.float64)
        st = _status_after(blk, np.zeros(len(blk), dtype=np.int8), self.spec.min_window_index)
        s = np.asarray(self.bst.inplace_predict(X, missing=np.nan), dtype=float)
        s[st != 0] = np.nan
        C = self.bst.predict(self.xgb.DMatrix(X, missing=np.nan), pred_contribs=True)   # margin (log-odds) SHAP + bias
        contrib = [[(f, float(C[i, j])) for j, f in enumerate(self.spec.features)] if st[i] == 0 else [] for i in range(len(blk))]
        return s, st, contrib


M5_ROOT = 'research/ml5/M5'
M5_ADAPTER = 'research/ml5/M5/review/auditor/adapter-v1.3'
G4P2_PROTOCOL_SPEC_SHA256 = '87b4757a5adbd8192df8c0633bcad2c5a7b5e8a9dd3e3845945710cb6bc42bcb'   # as in m5-export/acceptance/path1_adapter.py


def m5_adapter():
    """(adapter package, its ArrayBlock bridge module). Every adapter source file is checked against the custody manifest
    before the package is imported; the adapter core uses the standard library only."""
    import glob
    import sys
    root = os.path.join(common.MODEL_ROOT, M5_ADAPTER)
    sources = sorted(glob.glob(os.path.join(root, 'odys_m5_adapter_v1_3', '*.py')))
    if not sources:
        raise common.TrustError('BUNDLE_TRUST_FAILED', 'adapter v1.3 sources not found under %s' % M5_ADAPTER)
    for p in sources:
        common.verify_custody(p)
    if root not in sys.path:
        sys.path.insert(0, root)
    import odys_m5_adapter_v1_3 as adapter
    from odys_m5_adapter_v1_3 import odys_bridge
    return adapter, odys_bridge


class FormulaArtifact:
    """M5-D01 / M5-D02 through the ORIGINAL inference specification: adapter v1.3 `score_block` behind the adapter's own
    reviewed bridge for an ODYS ArrayBlock (CommonFormulaDetector). This is the code the training executor scored the
    fitted models with (docs/odys-integration/m5-export/acceptance, path 1). The model is rebuilt exactly as the executor
    did and its identity must equal the published fitted_model_identity; nothing here re-implements the formula.

    Gated twice. runner.view_gates never reaches score() without an honoured golden-parity PASS, and score() checks the
    same thing itself (require_parity), so calling it directly refuses too. M5 has no fitted threshold, so a SCORED row
    could never carry an ANOMALOUS verdict."""
    contribution_method = None          # no per-term attribution is exported: contributions stay unsupported

    def __init__(self, spec):
        from fractions import Fraction
        self.spec = spec
        m = common.read_json(spec.file_path(spec.scoring_file))
        if m.get('fitted_model_identity') != spec.raw['fitted_model_identity'] or m.get('features') != spec.features:
            raise common.TrustError('BUNDLE_TRUST_FAILED', '%s fitted model identity/features differ from the inventory' % spec.stream_id)
        if m.get('version_label') != spec.candidate_id:
            raise common.TrustError('BUNDLE_TRUST_FAILED', '%s version label differs from the inventory candidate id' % spec.stream_id)
        A, bridge = m5_adapter()
        m5 = os.path.join(common.MODEL_ROOT, M5_ROOT)
        parent = A.load_model(spec.stream_id.split('-', 1)[1], m5, expected_model_identity=m['parent_model_identity'])
        reg = m['constraint_region']
        if reg['id'] == 'CODEX_NATIVE_CAPPED_SIMPLEX':
            cs = A.codex_native_capped_simplex(m5)
        else:
            cs = A.declared_bounds(reg['id'], max_weight=reg['upper'], weight_sum=reg['weight_sum'],
                                   weight_sum_tolerance=reg['weight_sum_tolerance_export'],
                                   source='G4-P2 protocol specification sha256 %s' % G4P2_PROTOCOL_SPEC_SHA256)
        model = A.replace_coefficients(parent, [Fraction(c) for c in m['learned_term_coefficients']], cs,
                                       m['adapter_provenance'], m['version_label'])
        if model.identity_sha256() != m['fitted_model_identity']:
            raise common.TrustError('BUNDLE_TRUST_FAILED', '%s rebuilt model identity differs from the published one' % spec.stream_id)
        with open(spec.file_path('%s-NORMALIZATION-STATE.json' % spec.stream_id)) as fh:
            state_text = fh.read()
        # the provenance record is handed to the adapter's own verification; this module does not interpret it
        provenance = common.read_json(spec.file_path('%s-NORMALIZATION-PROVENANCE.json' % spec.stream_id))
        state_sha = m['normalization_state']['state_sha256']
        state = A.load_state(state_text, state_sha, parent, provenance)      # bound to the frozen parent, as the executor did
        self.detector = bridge.CommonFormulaDetector(model, state, m['fitted_model_identity'], state_sha)
        if list(self.detector.features) != list(spec.features):
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', '%s adapter feature order differs from the inventory' % spec.stream_id)
        self.fitted = m

    def require_parity(self):
        """The inference entry point refuses on its own, whatever its caller checked: no score without an honoured
        golden-parity PASS for these artifact files, this adapter code and this runtime (parity.honoured). The files are
        re-hashed and the evidence re-checked at every call."""
        import types
        from . import parity, trust
        hashes = trust.verify_files(self.spec)
        b = types.SimpleNamespace(spec=self.spec, hashes=hashes, artifact_sha256=hashes[self.spec.scoring_file], packages={})
        ok, reason, detail = parity.honoured(parity.load_record().get(self.spec.stream_id), b)
        if not ok:
            raise common.TrustError(reason, detail)

    def score(self, blk):
        self.require_parity()
        s, st = self.detector.score(blk)            # NaN unless the status code is 0; codes as STATUS_NAMES
        return s, st, None

    def exact_rows(self, blk):
        """[(episode, window_index, service, adapter status, 'n/d' or None)] in block order: the exact rational scores, for
        the parity harness, which is how parity gets established and therefore cannot require it. Same adapter call as
        score(); it writes no score record and is never called by the runner."""
        return [(r['episode'], r['window_index'], r['service'], r['status'], r['score_exact']) for r in self.detector.result(blk, 'score')['rows']]


LOADERS = {'M1': RulesScorer, 'M2': IForestScorer, 'M3': AutoencoderScorer, 'M4': XGBoostScorer,
           'M5-D01': FormulaArtifact, 'M5-D02': FormulaArtifact}


def load(spec):
    return LOADERS[spec.stream_id](spec)
