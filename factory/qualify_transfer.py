"""QUALIFY calibration registry and cross-world transfer test (odys.factory.v2.qualify-transfer.v1), offline, stdlib only. PROPOSED.

Why this exists (docs/factory-v2/QUALIFY-GENERALIZATION-V1.md section 1). A FROZEN QUALIFY contract (acceptance.py, science_policy
D-STAT-4) takes the long-scale variance of every judged window statistic from >= 3 healthy Gate-A segments OF THE SAME WORLD
SUBJECT spanning >= 6 h, >= 1 h apart. That is a multi-hour recalibration for every fresh world. This module keeps that standard
for the worlds that BUILD a calibration and adds one prospective, measured route that lets a fresh world reuse it:

  calibration   derive_calibration(): per stratum (regime, provider mix, host profile, release identity, scrape step) and from
                >= 2 worlds whose Gate-A evidence each meets D-STAT-4, the dimensionless variance-inflation factor
                VIF(signal, T) = V_hi(T) / V_poisson(T) of the exact window statistic Q01 judges (acceptance.WinStats: plateau, memory,
                kurtosis and dof rules unchanged, between-segment variance included), with its between-world one-sided
                (1 - alpha) log-normal prediction bound, the short-scale noise parameters (excess squared CV of the per-window rate,
                integrated autocorrelation time, error over-dispersion) and the validated coverage box of the world features and of
                the per-window counts.
  validation    validate_calibration(): prospective, on held-out worlds disjoint from the derivation set: each held-out world's own
                long-scale variance must not exceed the variance transferred from its own short baseline more often than the
                prediction level allows (binomial tail >= SELFTEST_GAMMA); only then status VALIDATED (never ADOPTED: adoption is a
                human record, adoption_template()).
  transfer      transfer_decision(): for a fresh world and its same-world healthy baseline, (1) ranks the registry by STRUCTURE only
                (coverage + distance; deterministic) and selects one calibration, (2) runs ONE pre-registered measured test on that
                calibration only (no shopping among calibrations): the per-window counts inside the validated count range (two-sided)
                and every noise parameter against the largest validated value at its upper 97.5 % bound (alpha / 2 per look, two
                looks at most: Bonferroni): a significant excess (CI lower end above it) refuses NOT_EQUIVALENT, (3) a bounded
                baseline extension when the projected bound would fit (one extension, capped by the adopted class-S baseline bound),
                otherwise the transferred variance is inflated by the factor the upper bound implies (pessimistic CI end, as in
                acceptance.py), (4) the transferred variance max(VIF_hi x inflation x V_poisson at the pessimistic same-world
                inputs, the measured same-world variance) and the same-world guard reference.
  freeze        freeze() / verify_freeze() / seal_freeze(): the prospective evaluation parameters are hash-bound (decision,
                calibration, baseline evidence, policy, code) and sealed before injection; verify_freeze refuses a freeze at or after
                onset, a different baseline or any modified byte.

Never: a calibration is not applied outside its coverage (a 20-service calibration is refused for a 200-service world because its
regime, structure and per-window counts lie outside what was measured), missing evidence never becomes ACCEPTED, the guard reference
is never transferred (always the same world), the Gate-A standard of the calibration worlds is not lowered, and nothing here adopts
anything: usable_for is FROZEN only with a valid human calibration adoption AND an adopted policy revision; otherwise DRAFT.
"""
import fcntl
import json
import math
import os

from . import acceptance, common, derive, science_policy as sp

CAL_SCHEMA = common.schema('qualify-calibration')
REGISTRY_SCHEMA = common.schema('qualify-calibration-registry')
DECISION_SCHEMA = common.schema('qualify-transfer-decision')
FREEZE_SCHEMA = common.schema('qualify-prospective-freeze')
LATE_SCHEMA = common.schema('qualify-late-check')
LEDGER_SCHEMA = common.schema('qualify-transfer-ledger')
MIN_LATE_SEGMENTS = 1    # review 2 M1: at least one late pre-injection segment >= MIN_GATE_A_GAP_S after the baseline end
ADOPTION_SCHEMA = common.schema('qualify-calibration-adoption')
REVISION_SCHEMA = common.schema('science-policy-revision-proposal')
REVISION_ADOPTION_SCHEMA = common.schema('science-policy-revision-adoption')
REVISION_ID = 'science-policy-v1-r2-transfer-t3'   # r2 of the review cycle (t1, t2 superseded)
STATUSES = ('CANDIDATE', 'VALIDATED', 'REFUSED')
DECISIONS = ('ACCEPTED', 'EXTEND_BASELINE', 'REFUSED_OUTSIDE_COVERAGE', 'NOT_EQUIVALENT', 'STATISTICAL_INSUFFICIENT', 'NO_CALIBRATION',
             'INVALID_INPUT')
SERIES = ('target', 'namespace', 'slot', 'queue')
STATS = ('ratio', 'lograte', 'p95')
SIGNALS = tuple('%s/%s' % (w, s) for w in SERIES for s in STATS if not (s == 'ratio' and w in ('slot', 'queue'))
                and not (s == 'p95' and w == 'queue'))
NUMERIC_FEATURES = ('services', 'sync_edges', 'async_edges', 'fanout', 'amplification')
CATEGORICAL_FEATURES = ('regime', 'providers', 'host_profile')
IDENTITY_FEATURES = ('generator_sha', 'runtime_image_digest', 'traffic_engine', 'step_s')
MAX_LOOKS = 2            # the initial baseline and ONE bounded extension: each look tests at alpha / 2 per side (Bonferroni)
MODULE_FILES = ('qualify_transfer.py', 'acceptance.py', 'derive.py', 'science_policy.py')
FILL = '<FILL'
REGISTRY_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'qualify_calibrations', 'REGISTRY.json')


class TransferError(ValueError):
    pass


def code_identity():
    here = os.path.dirname(os.path.abspath(__file__))
    mods = {m: common.sha256_file(os.path.join(here, m)) for m in MODULE_FILES}
    return {'modules': mods, 'sha256': common.sha256_obj(mods)}


# ---------------------------------------------------------------- statistics helpers (reuse acceptance / derive)

def t_ppf(p, df):
    """Student-t quantile by bisection on the exact CDF (acceptance._betainc)."""
    if df <= 0:
        return math.inf

    def cdf(t):
        x = df / (df + t * t)
        tail = 0.5 * acceptance._betainc(df / 2.0, 0.5, x)
        return 1 - tail if t >= 0 else tail
    lo, hi = -1e3, 1e3
    for _ in range(200):
        mid = (lo + hi) / 2
        lo, hi = (mid, hi) if cdf(mid) < p else (lo, mid)
    return hi


def binom_tail_ge(x, n, p):
    """P(X >= x), X ~ Binomial(n, p)."""
    return 1.0 if x <= 0 else 1.0 - acceptance._binom_cdf(x - 1, n, p)


def _v(M, k):
    x = M.get(k)
    return x.get('value') if isinstance(x, dict) else None


def _ci(M, k):
    x = M.get(k)
    c = (x.get('ci') if isinstance(x, dict) else None) or [None, None]
    return c


def measure(evidence, alpha):
    """derive.measure_v2 over pre-injection segments (95 % two-sided CIs at alpha = 0.05: the upper end is the alpha / 2 one-sided
    bound one look of the two-look transfer test uses)."""
    return derive.measure_v2({'evidence': evidence}, alpha)


def winstats(M, pp):
    lay = {w: M.get('%s.latency_le' % w) for w in SERIES if M.get('%s.latency_le' % w)}
    return acceptance.WinStats(M['raw'], lay, q=pp['q'], pp=pp)


def poisson_var(M, which, stat, T, side='point'):
    """The i.i.d. (Poisson / binomial / order-statistic) variance of the window statistic at length T from the SAME world's measured
    rate, error ratio and p95 density; side 'pessimistic' takes each input at the 95 % CI end that makes the variance larger."""
    rate = _v(M, '%s.rate' % which)
    if side == 'pessimistic':
        rate = _ci(M, '%s.rate' % which)[0] if _ci(M, '%s.rate' % which)[0] is not None else rate
    if not rate or rate <= 0:
        return None
    n = rate * T
    if stat == 'lograte':
        return 1.0 / n
    if stat == 'ratio':
        p = _v(M, '%s.p0' % which)
        if p is None or not math.isfinite(p):
            return None
        pq = p * (1 - p)
        if side == 'pessimistic':
            lo, hi = (_ci(M, '%s.p0' % which) + [None, None])[:2]
            cands = [x for x in (lo, hi, p) if x is not None] + ([0.5] if lo is not None and hi is not None and lo <= 0.5 <= hi else [])
            pq = max(x * (1 - x) for x in cands)
        return pq / n
    if stat == 'p95':
        f = _v(M, '%s.p95_density' % which)
        if side == 'pessimistic':
            f = _ci(M, '%s.p95_density' % which)[0] if _ci(M, '%s.p95_density' % which)[0] is not None else f
        if not f or f <= 0 or not math.isfinite(f):
            return None
        return 0.95 * 0.05 / (n * f * f)
    return None


def params_for(which):
    """The noise parameters that apply to a series (phi only where an error ratio exists)."""
    return ('cv2', 'tau') + (('phi',) if which in ('target', 'namespace') else ())


def noise(M, which, alpha):
    """Short-scale noise parameters of one series, each {value, hi} (hi = the upper end of the 1 - alpha two-sided CI) or absent:
      counts_per_window  rate x base step (two-sided coverage: the tail shape screened at calibration is count-level dependent)
      cv2                (D - 1) / mu, the excess squared coefficient of variation of the per-window rate (lambda-invariant)
      tau                integrated autocorrelation time of the per-window counts (memory)
      phi                Pearson over-dispersion of the per-window error ratio (target / namespace); absent (not measured) when
                         fewer than 3 windows carried errors"""
    out = {}
    step = _v(M, 'base_step_s')
    rate, rci = _v(M, '%s.rate' % which), _ci(M, '%s.rate' % which)
    if rate is None or not step:
        return out
    mu = rate * step
    out['counts_per_window'] = {'value': mu, 'lo': (rci[0] if rci[0] is not None else rate) * step,
                                'hi': (rci[1] if rci[1] is not None else rate) * step}
    D, Dci = _v(M, '%s.dispersion' % which), _ci(M, '%s.dispersion' % which)
    if D is not None and mu > 0:
        out['cv2'] = {'value': max(0.0, (D - 1) / mu), 'hi': max(0.0, ((Dci[1] if Dci[1] is not None else D) - 1) / mu),
                      'D': D, 'D_hi': Dci[1] if Dci[1] is not None else D, 'mu': mu}
    tau, tci = _v(M, '%s.tau' % which), _ci(M, '%s.tau' % which)
    if tau is not None:
        out['tau'] = {'value': tau, 'hi': tci[1] if tci[1] is not None else tau}
    ph_ = M.get('%s.phi' % which)
    if which in ('target', 'namespace') and isinstance(ph_, dict) and (ph_.get('n') or 0) > 2:
        ph, pci = _v(M, '%s.phi' % which), _ci(M, '%s.phi' % which)
        out['phi'] = {'value': ph, 'hi': pci[1] if pci[1] is not None else ph, 'n': ph_.get('n')}
    return out


def _sig(sig):
    if sig not in SIGNALS:
        raise TransferError('signal %r not in %s' % (sig, SIGNALS))
    return sig.split('/')


def _tkey(T):
    return '%g' % float(T)


# ---------------------------------------------------------------- world features

def features_problems(f):
    why = []
    if not isinstance(f, dict):
        return ['features is not an object']
    for k in NUMERIC_FEATURES:
        x = f.get(k)
        if not isinstance(x, (int, float)) or isinstance(x, bool) or not math.isfinite(x) or x < 0:
            why.append('features.%s must be a finite number >= 0 (got %r)' % (k, x))
    for k in CATEGORICAL_FEATURES + IDENTITY_FEATURES:
        if f.get(k) in (None, '', []):
            why.append('features.%s is required' % k)
    if not isinstance(f.get('providers'), list):
        why.append('features.providers must be a sorted list')
    elif f['providers'] != sorted(f['providers']):
        why.append('features.providers must be sorted')
    if not f.get('world_id'):
        why.append('features.world_id is required')
    return why


def _cat(f, k):
    v = f.get(k)
    return list(v) if isinstance(v, list) else v


def stratum_of(f):
    return {k: _cat(f, k) for k in CATEGORICAL_FEATURES + IDENTITY_FEATURES}


# ---------------------------------------------------------------- calibration derivation

def _ev_end(evidence):
    ends = [acceptance._t(s.get('end')) for s in evidence or []]
    return None if not ends or any(e is None for e in ends) else max(ends)


def worlds_by_id(worlds, wid):
    return next((w.get('evidence') for w in worlds if (w.get('features') or {}).get('world_id') == wid), None)


def _ev_sha(s):
    return s.get('sha256') if isinstance(s.get('sha256'), str) and len(s['sha256']) == 64 else common.sha256_obj(s)


def _within(WS, stat, which, T):
    """The SHORT-scale variance of the window statistic at T: pooled within-segment variance (each segment about its own mean, so
    hour-scale level differences between segments are excluded), variance-time max(V(T), 2 V(2T), 4 V(4T)) as WinStats."""
    k = max(1, int(round(T / WS.step)))
    out = []
    for f in (1, 2, 4):
        per = WS.values(stat, which, k * f)
        if per is None:
            return None
        ss, dof = 0.0, 0
        for _, vals in per:
            if len(vals) < 2:
                return None
            m = sum(vals) / len(vals)
            ss += sum((x - m) ** 2 for x in vals)
            dof += len(vals) - 1
        out.append(f * ss / dof)
    return max(out)


def _mid(s):
    a, b = acceptance._t(s.get('start')), acceptance._t(s.get('end'))
    return None if a is None or b is None else (a + b) / 2.0


def _hour(WS, stat, which, T, ev):
    """The HOUR-scale component of one world: half the mean squared difference of the segment means of the window statistic over
    every pair of Gate-A segments (a variogram estimate at the segment lags, hours apart), absolute for lograte and relative to the
    squared grand mean for ratio / p95; dof = segments - 1 (independent contrasts)."""
    k = max(1, int(round(T / WS.step)))
    per = WS.values(stat, which, k)
    if per is None or len(per) != len(ev) or any(not v for _, v in per):
        return None
    means = [sum(v) / len(v) for _, v in per]
    mids = [_mid(s) for s in ev]
    if any(m is None for m in mids) or len(means) < 2:
        return None
    grand = sum(means) / len(means)
    scale = 1.0 if stat == 'lograte' else grand * grand
    if not scale > 0:
        return None
    pairs = [((means[j] - means[i]) ** 2 / (2 * scale), abs(mids[j] - mids[i])) for i in range(len(means)) for j in range(i + 1, len(means))]
    return {'gamma': sum(p for p, _ in pairs) / len(pairs), 'dof': len(means) - 1, 'n_pairs': len(pairs),
            'min_lag_s': min(l for _, l in pairs), 'max_lag_s': max(l for _, l in pairs),
            'scale': 'absolute' if stat == 'lograte' else 'relative_to_squared_mean', 'segment_means': means}


def hour_bound(gammas, dofs, alpha):
    """The stratum hour-scale bound for a NEW world (review 2 M3): max of
      chi2        the pooled upper (1 - alpha) chi-square confidence bound of the common gamma (exact for Gaussian segment means),
      prediction  the log-scale between-world prediction bound exp(m + t_{1-alpha,k-1} s sqrt(1 + 1/k)) over the per-world
                  estimates (as the VIF): it carries between-world heterogeneity AND the per-world sampling noise (2 dof each),
      the largest per-world estimate.
    None when an estimate is 0 (no log scale) or fewer than 2 worlds."""
    k = len(gammas)
    if k < 2 or any(not g > 0 for g in gammas):
        return None
    nu = sum(dofs)
    pooled = sum(d * g for d, g in zip(dofs, gammas)) / nu
    chi = pooled * nu / derive.chi2_quantile(alpha, nu)
    lg = [math.log(g) for g in gammas]
    m = sum(lg) / k
    sd = math.sqrt(sum((x - m) ** 2 for x in lg) / (k - 1))
    pred = math.exp(m + t_ppf(1 - alpha, k - 1) * sd * math.sqrt(1 + 1.0 / k))
    return {'gamma_hi': max(chi, pred, max(gammas)), 'pooled': pooled, 'chi2': chi, 'prediction': pred, 'log_mean': m, 'log_sd': sd}


def world_entry(world, judged_lengths, signals, pp):
    """One calibration world: D-STAT-4 coverage of its Gate-A evidence (unchanged rule), its noise parameters and, per signal and
    judged length: the admissibility of the long-scale variance under every WinStats rule (INFEASIBLE entries keep their reason),
    V_point (the world's own long-run variance, segments pooled), the SHORT-scale within-segment variance at the same upper-CI
    factor, its ratio to the point Poisson variance (VIF), and the HOUR-scale component (_hour)."""
    f = world.get('features') or {}
    ev = world.get('evidence') or []
    out = {'world_id': f.get('world_id'), 'features': f, 'evidence_sha256': [_ev_sha(s) for s in ev], 'refusals': [], 'signals': {},
           'noise': {}}
    out['refusals'] += features_problems(f)
    cov = acceptance.gate_a_coverage(ev, pp)
    out['gate_a_coverage'] = {k: cov[k] for k in ('segments', 'span_s', 'min_gap_s', 'meets')}
    if not cov['meets']:
        out['refusals'].append('D-STAT-4: calibration evidence needs >= %s Gate-A segments spanning >= %s s, >= %s s apart (got %d '
                               'segments, %.0f s, min gap %s)' % (cov['required']['segments'], cov['required']['span_s'],
                                                                   cov['required']['gap_s'], cov['segments'], cov['span_s'], cov['min_gap_s']))
    if out['refusals']:
        return out
    M = measure(ev, 1 - pp['ci'])
    WS = winstats(M, pp)
    for w in sorted({_sig(s)[0] for s in signals}):
        out['noise'][w] = noise(M, w, 1 - pp['ci'])
    for sig in signals:
        which, stat = _sig(sig)
        per = {}
        for T in judged_lengths:
            v, why = WS.var_hi(stat, which, float(T), pp['ci'])
            if v is None:
                per[_tkey(T)] = {'refused': why}
                continue
            if float(T) / (v['tau_hi'] * WS.step) < pp['N_EFF_MIN']:
                per[_tkey(T)] = {'refused': 'a %.0f s window spans %.1f IATs (< N_EFF_MIN = %d)' % (
                    T, float(T) / (v['tau_hi'] * WS.step), pp['N_EFF_MIN'])}
                continue
            pv = poisson_var(M, which, stat, float(T), 'point')
            wv = _within(WS, stat, which, float(T))
            hr = _hour(WS, stat, which, float(T), ev)
            if not pv or wv is None or hr is None:
                per[_tkey(T)] = {'refused': 'no Poisson reference, within-segment variance or hour-scale component measurable'}
                continue
            fci = (v['V_hi'] - v['V_between']) / v['V_used'] if v['V_used'] > 0 else math.inf
            wv_hi = wv * fci
            vpt = v['V_used'] + v['V_between']
            per[_tkey(T)] = {'V_hi': v['V_hi'], 'V_point': vpt, 'V_within_hi': wv_hi, 'V_poisson': pv, 'vif': wv_hi / pv,
                             'nu': v['nu'], 'kurtosis': v['kurtosis'], 'tau_hi_windows': v['tau_hi'], 'hour': hr}
        out['signals'][sig] = per
    return out


def _box(entries, key_fn):
    xs = [key_fn(e) for e in entries]
    xs = [x for x in xs if x is not None]
    return [min(xs), max(xs)] if xs else None


def _noise_max(entries, series):
    """Per series and applicable parameter: the largest value over `entries`, or None when ANY entry lacks it (review 1 F4: a
    parameter missing in a derivation world is not validated, so a fresh decision needing it is INSUFFICIENT, never a pass)."""
    out = {}
    for w in series:
        out[w] = {}
        for p in params_for(w):
            vals = [((e['noise'].get(w) or {}).get(p) or {}).get('value') for e in entries]
            out[w][p] = max(vals) if vals and all(v is not None for v in vals) else None
    return out


def _coverage(entries, signals):
    series = sorted({_sig(s)[0] for s in signals})
    num = {k: _box(entries, lambda e, k=k: e['features'].get(k)) for k in NUMERIC_FEATURES}
    counts = {w: _box(entries, lambda e, w=w: ((e['noise'].get(w) or {}).get('counts_per_window') or {}).get('value')) for w in series}
    return {'numeric': num, 'counts_per_window': counts, 'noise_max': _noise_max(entries, series),
            'rule': 'numeric features and per-window counts: [min, max] of the DERIVATION worlds only (the VIF was derived there; '
                    'never widened by validation); noise parameters: the largest value over the derivation worlds and the held-out '
                    'worlds that passed every check, None (fresh decision INSUFFICIENT) when any derivation world lacks it'}


def derive_calibration(calibration_id, stratum_label, worlds, judged_lengths_s, signals, policy, derived_at, derived_by):
    """A CANDIDATE calibration from >= 2 worlds of ONE stratum whose Gate-A evidence each meets D-STAT-4 (else REFUSED, with every
    reason). Per (signal, T): the short-scale VIF prediction bound and the stratum HOUR-scale component with its upper (1 - alpha)
    chi-square bound (pooled over the derivation worlds' segment contrasts, never below the largest per-world value). An entry
    whose hour-scale component cannot be bounded is INFEASIBLE (transfer refused: the same-world D-STAT-4 path remains). Never
    effective by itself: validate_calibration() then a human adoption."""
    pv = sp.validate(policy)
    if pv:
        raise TransferError('policy invalid: %s' % pv)
    pp = sp.params(policy)
    if not common.ID_RE.match(str(calibration_id)):
        raise TransferError('calibration_id %r' % calibration_id)
    for s in signals:
        _sig(s)
    entries = [world_entry(w, judged_lengths_s, signals, pp) for w in worlds]
    ids = [e['world_id'] for e in entries]
    refusals = []
    if len(set(ids)) != len(ids):
        refusals.append('duplicate world ids %s' % sorted(i for i in set(ids) if ids.count(i) > 1))
    ok = [e for e in entries if not e['refusals']]
    strata = {common.sha256_obj(stratum_of(e['features'])) for e in ok}
    if len(strata) > 1:
        refusals.append('the admitted worlds span %d strata (regime / providers / host profile / release identity / step must be '
                        'equal): one calibration is one stratum' % len(strata))
    late = [e['world_id'] for e in ok if _ev_end(worlds_by_id(worlds, e['world_id'])) is None or acceptance._t(derived_at) is None
            or _ev_end(worlds_by_id(worlds, e['world_id'])) > acceptance._t(derived_at)]
    if late:
        refusals.append('derived_at %s is not after the end of the Gate-A evidence of %s (or an evidence end is undated)' % (derived_at, late))
    k = len(ok)
    if k < 2:
        refusals.append('%d admitted world(s): a between-world prediction bound needs >= 2 worlds' % k)
    alpha = float(policy['family_wise']['alpha'])
    table = {}
    for sig in signals:
        table[sig] = {}
        for T in judged_lengths_s:
            tk = _tkey(T)
            rows = [(e['world_id'], e['signals'][sig][tk]) for e in ok]
            bad = [(i, r['refused']) for i, r in rows if 'refused' in r]
            if bad or k < 2:
                table[sig][tk] = {'status': 'INFEASIBLE', 'refused': [{'world_id': i, 'why': w} for i, w in bad] or
                                  ['fewer than 2 admitted worlds']}
                continue
            logs = [math.log(r['vif']) for _, r in rows]
            m = sum(logs) / k
            s = math.sqrt(sum((x - m) ** 2 for x in logs) / (k - 1))
            tq = t_ppf(1 - alpha, k - 1)
            hi = max(math.exp(m + tq * s * math.sqrt(1 + 1.0 / k)), max(r['vif'] for _, r in rows))
            hs = [r['hour'] for _, r in rows]
            nu = sum(h['dof'] for h in hs)
            if nu < 2:
                table[sig][tk] = {'status': 'INFEASIBLE', 'refused': ['the hour-scale component cannot be bounded (%d contrast dof)' % nu]}
                continue
            hb = hour_bound([h['gamma'] for h in hs], [h['dof'] for h in hs], alpha)
            if hb is None:
                table[sig][tk] = {'status': 'INFEASIBLE', 'refused': ['the hour-scale component cannot be bounded (a zero segment '
                                                                       'contrast: no log-scale prediction bound)']}
                continue
            gbar, ghi = hb['pooled'], hb['gamma_hi']
            table[sig][tk] = {'status': 'MEASURED', 'vif_hi': hi, 'k': k, 'log_mean': m, 'log_sd': s, 't': tq,
                              'hour': {'gamma_hi': ghi, 'gamma_pooled': gbar, 'gamma_chi2': hb['chi2'], 'gamma_prediction': hb['prediction'],
                                       'nu': nu, 'scale': hs[0]['scale'],
                                       'max_horizon_s': min(h['max_lag_s'] for h in hs), 'min_lag_s': min(h['min_lag_s'] for h in hs),
                                       'rule': 'max(upper (1 - alpha) chi-square bound of the pooled segment-contrast variogram, the '
                                               'log-scale between-world (1 - alpha) prediction bound for a NEW world, the largest '
                                               'per-world value); valid for horizons <= max_horizon_s under a non-decreasing '
                                               'variogram (stated assumption)'},
                              'per_world': {i: {'vif': r['vif'], 'nu': r['nu'], 'gamma': r['hour']['gamma']} for i, r in rows}}
    status = 'REFUSED' if refusals else 'CANDIDATE'
    rec = {'schema': CAL_SCHEMA, 'calibration_id': calibration_id, 'version': 1, 'status': status, 'stratum_label': stratum_label,
           'stratum': stratum_of(ok[0]['features']) if ok else None, 'derived_at': derived_at, 'derived_by': derived_by,
           'judged_lengths_s': [float(T) for T in judged_lengths_s], 'signals': list(signals),
           'derivation_worlds': [e['world_id'] for e in ok],
           'excluded_worlds': [{'world_id': e['world_id'], 'refusals': e['refusals']} for e in entries if e['refusals']],
           'provenance': {e['world_id']: {'evidence_sha256': e['evidence_sha256'], 'gate_a_coverage': e['gate_a_coverage'],
                                          'features': e['features'], 'noise': e['noise'],
                                          'world_bundle_sha256': e['features'].get('world_bundle_sha256')} for e in ok},
           'vif': table, 'coverage': _coverage(ok, signals) if ok else None, 'validation': None, 'refusals': refusals,
           'prediction': {'level': 1 - alpha, 'form': 'short scale: log-normal between-world one-sided prediction bound exp(m + '
                          't_{1-alpha,k-1} s sqrt(1 + 1/k)) on the within-segment VIF, never below the largest derivation VIF; hour '
                          'scale: an additive transferred term 2 gamma_hi (section 2.3 of the doc)'},
           'policy_sha256': sp.policy_sha256(policy), 'code': code_identity(), 'effective': False,
           'adoption': 'a calibration is used by a FROZEN QUALIFY contract only with a human qualify-calibration-adoption record '
                       '(adoption_template) and an adopted %s; never automatic' % REVISION_ID}
    return common.stamp(rec)


# ---------------------------------------------------------------- prospective validation on held-out worlds

def _short(evidence, seconds):
    """The first `seconds` of the first segment, as a one-segment pre-injection baseline (the held-out world's own short baseline)."""
    s = dict(evidence[0])
    step = float(s['step_s'])
    k = max(1, int(round(seconds / step)))
    cut = {}
    for w in ('target', 'namespace'):
        if s.get(w):
            cut[w] = {kk: list(v)[:k] for kk, v in s[w].items()}
    if s.get('slot'):
        cut['slot'] = {kk: list(v)[:k] for kk, v in s['slot'].items()}
    if s.get('queue'):
        cut['queue'] = {kk: list(v)[:k] for kk, v in s['queue'].items()}
    lw = {w: list(v)[:k] for w, v in (s.get('latency_windows') or {}).items()}
    lat = {}
    for w, wins in lw.items():
        acc = {}
        for x in wins:
            for le, c in x.items():
                acc[le] = acc.get(le, 0.0) + float(c)
        lat[w] = acc
    out = {'evidence_id': s['evidence_id'] + '.short', 'phase': s.get('phase', 'healthy_episode'), 'step_s': step, 'start': s.get('start'),
           'scrape': {'gaps_s': list((s.get('scrape') or {}).get('gaps_s') or [])[:k]}, 'latency_windows': lw, 'latency': lat}
    out.update(cut)
    return out


def _ref_mean(WS, stat, which, T):
    k = max(1, int(round(float(T) / WS.step)))
    vals = [x for _, v in (WS.values(stat, which, k) or []) for x in v]
    return sum(vals) / len(vals) if vals else None


def transferred_variance(cal, sig, T, M, WS, baseline_s, horizon_s, inflation=1.0):
    """The transferred variance of the window statistic at T for one fresh world, or (None, why):
      V_short    max(VIF_hi x inflation x the pessimistic same-world Poisson variance, the measured same-world windowed variance)
      V_hour     the HOUR-scale component: 2 gamma_hi (x the squared same-world reference for ratio / p95), ADDED for every
                 contrast that reaches beyond the baseline (horizon_s = baseline END -> end of the last judged window, > 0): a short
                 baseline cannot measure hour-scale level shifts, so this term is transferred from the stratum, never measured on
                 the fresh world; a span baseline + horizon beyond the calibrated segment lags is refused (no extrapolation)
      V          V_short + V_hour (the variance of one judged window statistic about the same-world reference level)
      V_contrast V_short (1 + T / baseline_s) + V_hour (window minus baseline mean)."""
    which, stat = _sig(sig)
    e = ((cal.get('vif') or {}).get(sig) or {}).get(_tkey(T))
    if not e or e.get('status') != 'MEASURED' or not e.get('hour'):
        return None, 'the calibration has no measured VIF and bounded hour-scale component for %s at %g s' % (sig, T)
    pv = poisson_var(M, which, stat, float(T), 'pessimistic')
    if not pv:
        return None, 'the same-world baseline does not measure the %s Poisson reference (rate / error ratio / p95 density)' % sig
    v = e['vif_hi'] * max(1.0, inflation) * pv
    r = WS._v(stat, which, float(T))
    meas = r[0] if r is not None and math.isfinite(r[0]) else None
    ref = _ref_mean(WS, stat, which, T)
    h = e['hour']
    if horizon_s is None or not horizon_s > 0:
        return None, 'the contrast horizon is required'
    apply = True
    if baseline_s + horizon_s > h['max_horizon_s']:
        return None, ('the contrast span (baseline %.0f s + horizon %.0f s) exceeds the largest hour-scale lag the calibration measured '
                      '(%.0f s): no extrapolation of the hour-scale component' % (baseline_s, horizon_s, h['max_horizon_s']))
    if stat == 'lograte':
        scale = 1.0
    else:
        if ref is None:
            return None, 'no same-world reference level for the relative hour-scale component of %s' % sig
        lvl = max(ref, (_ci(M, '%s.p0' % which)[1] or 0.0) if stat == 'ratio' else ref)
        scale = lvl * lvl
    vh = 2.0 * h['gamma_hi'] * scale if apply else 0.0
    vs = max(v, meas or 0.0)
    return {'V': vs + vh, 'V_short': vs, 'V_hour': vh, 'V_contrast': vs * (1.0 + float(T) / baseline_s) + vh,
            'V_transferred': v, 'V_same_world_measured': meas, 'vif_hi': e['vif_hi'], 'inflation': max(1.0, inflation),
            'V_poisson_pess': pv, 'hour_gamma_hi': h['gamma_hi'], 'hour_applied': apply, 'horizon_s': horizon_s,
            'reference': ref}, None


def holdout_min(policy):
    """H_MIN, the smallest number of held-out worlds for which a zero-failure validation guarantees P(VALIDATED | per-world failure
    rate >= 1 - power) <= SELFTEST_GAMMA: (power)^H <= gamma  <=>  H >= ln(gamma) / ln(power) (18 at power 0.8, gamma 0.02)."""
    pp = sp.params(policy)
    return int(math.ceil(math.log(pp['SELFTEST_GAMMA']) / math.log(float(policy['power'])) - 1e-12))


def allowed_failures(H, policy):
    """The largest number of failing held-out worlds x with P(Binomial(H, 1 - power) <= x) <= SELFTEST_GAMMA (-1: none; H < H_MIN).
    Observing at most x failures is then itself evidence at level SELFTEST_GAMMA that the per-world failure rate is < 1 - power."""
    pp = sp.params(policy)
    rho = 1.0 - float(policy['power'])
    x = -1
    while x + 1 <= H and acceptance._binom_cdf(x + 1, H, rho) <= pp['SELFTEST_GAMMA']:
        x += 1
    return x


def validate_calibration(cal, holdout_worlds, policy, validated_at, baseline_s, horizon_s=None):
    """Prospective, WORLD-level validation (review 1 F2). Held-out worlds: ids disjoint from the derivation set, inside the structural
    coverage, D-STAT-4 Gate-A evidence ending before validated_at (a world failing these preconditions is excluded and does not
    count). A counted world FAILS when, for any calibrated MEASURED (signal, T), (i) its own entry is INFEASIBLE / unmeasurable or
    (ii) its own long-run variance (segments pooled, hour scale included) exceeds the variance transferred from its own first
    `baseline_s` seconds with the hour-scale term applied (horizon = the calibration's largest admissible horizon unless given).
    VALIDATED only with >= H_MIN counted worlds and at most allowed_failures(H) failing worlds. Guarantee (worlds independent): if a
    fraction >= 1 - power of the stratum's worlds would fail, P(VALIDATED) <= SELFTEST_GAMMA. Returns a new version (never mutates
    `cal`)."""
    if not common.verify_stamp(cal) or cal.get('schema') != CAL_SCHEMA:
        raise TransferError('not a stamped calibration record')
    if cal['status'] != 'CANDIDATE':
        raise TransferError('only a CANDIDATE calibration is validated (status %s)' % cal['status'])
    pp = sp.params(policy)
    hmin = holdout_min(policy)
    ids = [(w.get('features') or {}).get('world_id') for w in holdout_worlds]
    overlap = sorted(set(ids) & set(cal['derivation_worlds']))
    rec = {k: v for k, v in cal.items() if k != 'content_sha256'}
    rec.update({'version': cal['version'] + 1, 'supersedes': cal['content_sha256']})
    if overlap:
        rec.update(status='REFUSED', refusals=cal['refusals'] + ['validation worlds overlap the derivation set: %s' % overlap])
        return common.stamp(rec)
    if len(set(ids)) != len(ids):
        rec.update(status='REFUSED', refusals=cal['refusals'] + ['duplicate held-out world ids'])
        return common.stamp(rec)
    measured_entries = [(s, T) for s in cal['signals'] for T in cal['judged_lengths_s']
                        if (cal['vif'].get(s) or {}).get(_tkey(T), {}).get('status') == 'MEASURED']
    hz = horizon_s if horizon_s is not None else min(
        [cal['vif'][s][_tkey(T)]['hour']['max_horizon_s'] for s, T in measured_entries] or [baseline_s]) - baseline_s
    checks, excluded, worlds, passed = [], [], [], []
    for w in holdout_worlds:
        f = w.get('features') or {}
        sp_ = structural_problems(cal, f)
        if sp_:
            excluded.append({'world_id': f.get('world_id'), 'why': sp_})
            continue
        end = _ev_end(w.get('evidence'))
        if end is None or acceptance._t(validated_at) is None or end > acceptance._t(validated_at):
            excluded.append({'world_id': f.get('world_id'), 'why': ['evidence undated or ending after validated_at %s' % validated_at]})
            continue
        own = world_entry(w, cal['judged_lengths_s'], cal['signals'], pp)
        if own['refusals']:
            excluded.append({'world_id': f.get('world_id'), 'why': own['refusals']})
            continue
        Ms = measure([_short(w['evidence'], baseline_s)], 1 - pp['ci'])
        WSs = winstats(Ms, pp)
        wfail = []
        for sig, T in measured_entries:
            o = own['signals'][sig][_tkey(T)]
            if 'refused' in o:
                wfail.append('%s at %g s INFEASIBLE in the held-out world: %s' % (sig, T, o['refused']))
                checks.append({'world_id': f['world_id'], 'signal': sig, 'T': T, 'status': 'FAIL', 'why': 'INFEASIBLE'})
                continue
            tv, why = transferred_variance(cal, sig, T, Ms, WSs, baseline_s, hz)
            if tv is None:
                wfail.append('%s at %g s: no transferred variance (%s)' % (sig, T, why))
                checks.append({'world_id': f['world_id'], 'signal': sig, 'T': T, 'status': 'FAIL', 'why': why})
                continue
            scale = 1.0 if _sig(sig)[1] == 'lograte' else (tv['reference'] or 0.0) ** 2
            own_contrast = o['V_within_hi'] * (1.0 + float(T) / baseline_s) + 2.0 * o['hour']['gamma'] * scale
            fail_lr, fail_c = o['V_point'] > tv['V'], own_contrast > tv['V_contrast']
            fail = fail_lr or fail_c
            if fail_lr:
                wfail.append('%s at %g s: own long-run variance %.4g > transferred %.4g' % (sig, T, o['V_point'], tv['V']))
            if fail_c:
                wfail.append('%s at %g s: own contrast variance (within x (1 + T / baseline) + 2 gamma_own) %.4g > transferred '
                             'V_contrast %.4g' % (sig, T, own_contrast, tv['V_contrast']))
            checks.append({'world_id': f['world_id'], 'signal': sig, 'T': T, 'own_V_point': o['V_point'], 'transferred_V': tv['V'],
                           'own_contrast': own_contrast, 'transferred_V_contrast': tv['V_contrast'],
                           'V_hour': tv['V_hour'], 'status': 'FAIL' if fail else 'PASS'})
        worlds.append({'world_id': f['world_id'], 'status': 'FAIL' if wfail else 'PASS', 'why': wfail})
        if not wfail:
            passed.append(own)
    H, X = len(worlds), sum(w['status'] == 'FAIL' for w in worlds)
    gamma = pp['SELFTEST_GAMMA']
    xa = allowed_failures(H, policy)
    ok = H >= hmin and X <= xa and bool(measured_entries)
    val = {'validated_at': validated_at, 'holdout_worlds': [w['world_id'] for w in worlds], 'excluded': excluded, 'checks': checks,
           'worlds': worlds, 'H': H, 'H_min': hmin, 'failing_worlds': X, 'allowed_failing_worlds': xa, 'n': len(checks),
           'failures': sum(c['status'] == 'FAIL' for c in checks), 'gamma': gamma,
           'rho_max': 1.0 - float(policy['power']), 'baseline_s': baseline_s, 'horizon_s': hz,
           'rule': 'world-level: a counted held-out world fails on ANY failing or INFEASIBLE calibrated entry; VALIDATED iff H >= H_MIN '
                   '= ceil(ln SELFTEST_GAMMA / ln power) and the failing worlds X satisfy P(Binomial(H, 1 - power) <= X) <= '
                   'SELFTEST_GAMMA; then P(VALIDATED | per-world failure rate >= 1 - power) <= SELFTEST_GAMMA (worlds independent)'}
    rec['validation'] = val
    if ok:
        dw = [{'world_id': i, 'noise': cal['provenance'][i]['noise']} for i in cal['derivation_worlds']]
        rec['coverage'] = dict(cal['coverage'], noise_max=_noise_max(dw + [{'world_id': o['world_id'], 'noise': o['noise']} for o in passed],
                                                                      sorted({_sig(s)[0] for s in cal['signals']})))
        rec['status'] = 'VALIDATED'
    else:
        rec['status'] = 'REFUSED'
        why = []
        if H < hmin:
            why.append('prospective validation: %d counted held-out worlds < H_MIN %d' % (H, hmin))
        if X > xa:
            why.append('prospective validation: %d / %d held-out worlds fail (allowed %d) (%s)' % (
                X, H, max(xa, 0), [w['world_id'] for w in worlds if w['status'] == 'FAIL']))
        if not measured_entries:
            why.append('no MEASURED calibration entry to validate')
        rec['refusals'] = cal['refusals'] + why
    return common.stamp(rec)


# ---------------------------------------------------------------- registry

def calibration_problems(c):
    why = []
    if not isinstance(c, dict) or c.get('schema') != CAL_SCHEMA:
        return ['not a %s record' % CAL_SCHEMA]
    if not common.verify_stamp(c):
        why.append('%s v%s: content_sha256 does not match' % (c.get('calibration_id'), c.get('version')))
    if c.get('status') not in STATUSES:
        why.append('status %r' % c.get('status'))
    if c.get('effective') is not False:
        why.append('a calibration record is never effective by itself')
    for k in ('calibration_id', 'version', 'stratum', 'derivation_worlds', 'vif', 'coverage', 'signals', 'judged_lengths_s', 'code',
              'policy_sha256'):
        if k not in c:
            why.append('%s missing' % k)
    return why


def empty_registry():
    return common.stamp({'schema': REGISTRY_SCHEMA, 'registry_version': 1, 'calibrations': [],
                         'note': 'No calibration exists yet: the first one needs D-STAT-4 Gate-A evidence (>= 3 segments over >= 6 h, '
                                 '>= 1 h apart) on >= 2 derivation worlds of a stratum plus held-out validation worlds.'})


def add_to_registry(reg, cal):
    """A new registry version with `cal` appended (append-only: an existing (id, version) is never replaced)."""
    why = registry_problems(reg) + calibration_problems(cal)
    if any((c['calibration_id'], c['version']) == (cal['calibration_id'], cal['version']) for c in reg['calibrations']):
        why.append('%s v%d is already registered (append-only)' % (cal['calibration_id'], cal['version']))
    if why:
        raise TransferError('; '.join(why))
    r = {k: v for k, v in reg.items() if k != 'content_sha256'}
    r.update(registry_version=reg['registry_version'] + 1, calibrations=reg['calibrations'] + [cal], supersedes=reg['content_sha256'])
    return common.stamp(r)


def registry_problems(reg):
    if not isinstance(reg, dict) or reg.get('schema') != REGISTRY_SCHEMA:
        return ['not a %s record' % REGISTRY_SCHEMA]
    why = [] if common.verify_stamp(reg) else ['registry content_sha256 does not match']
    for c in reg.get('calibrations') or []:
        why += calibration_problems(c)
    return why


def load_registry(path=REGISTRY_PATH):
    reg = common.read_json(path)
    why = registry_problems(reg)
    if why:
        raise TransferError('registry %s: %s' % (path, '; '.join(why)))
    return reg


def latest(reg):
    """The latest version of every calibration id."""
    by = {}
    for c in reg.get('calibrations') or []:
        if c['calibration_id'] not in by or c['version'] > by[c['calibration_id']]['version']:
            by[c['calibration_id']] = c
    return [by[k] for k in sorted(by)]


# ---------------------------------------------------------------- adoption (human; templates only)

def adoption_template(cal):
    """The exact UNFILLED human adoption record for one VALIDATED calibration version. This module never writes or fills it."""
    return {'schema': ADOPTION_SCHEMA, 'decision': 'ADOPT_QUALIFY_CALIBRATION', 'calibration_id': cal['calibration_id'],
            'calibration_version': cal['version'], 'calibration_content_sha256': cal['content_sha256'],
            'policy_revision_id': REVISION_ID,
            'approver_is_human': True, 'approved_by': FILL + ': the human scientific reviewer (not the preparer)>',
            'prepared_by': cal.get('derived_by'), 'decided_at': FILL + ': RFC 3339 instant>',
            'independent_review': {'reviewer': FILL + ': second party>', 'report_sha256': FILL + ': sha256 of the review report>'},
            'statement': 'I reviewed the derivation evidence, the D-STAT-4 coverage of every derivation world, the prospective '
                         'validation on held-out worlds and the coverage box, and adopt this calibration version for QUALIFY transfer '
                         'inside its coverage only.'}


def adoption_problems(ad, cal, now=None):
    if not isinstance(ad, dict):
        return ['no adoption record']
    why = []
    if any(isinstance(v, str) and v.startswith(FILL) for v in _leaves(ad)):
        why.append('the adoption still carries placeholders')
    if ad.get('schema') != ADOPTION_SCHEMA or ad.get('decision') != 'ADOPT_QUALIFY_CALIBRATION' or ad.get('approver_is_human') is not True:
        why.append('not a human %s ADOPT_QUALIFY_CALIBRATION record' % ADOPTION_SCHEMA)
    if ad.get('calibration_content_sha256') != cal.get('content_sha256'):
        why.append('the adoption names another calibration version')
    if cal.get('status') != 'VALIDATED':
        why.append('only a VALIDATED calibration can be adopted (status %s)' % cal.get('status'))
    if not ad.get('approved_by') or ad.get('approved_by') == cal.get('derived_by'):
        why.append('the approver must be a named party other than the preparer')
    if not (ad.get('independent_review') or {}).get('reviewer'):
        why.append('an independent review is required')
    da = acceptance._t(ad.get('decided_at'))
    if da is None or (now is not None and da >= acceptance._t(now)):
        why.append('decided_at must be an instant before the transfer decision')
    return why


def revision_adoption_problems(ad, now=None):
    if not isinstance(ad, dict):
        return ['the policy revision %s is not adopted (no adoption record)' % REVISION_ID]
    why = []
    if any(isinstance(v, str) and v.startswith(FILL) for v in _leaves(ad)):
        why.append('the revision adoption still carries placeholders')
    if ad.get('schema') != REVISION_ADOPTION_SCHEMA or ad.get('revision_id') != REVISION_ID or ad.get('approver_is_human') is not True \
            or ad.get('decision') != 'ADOPT_POLICY_REVISION':
        why.append('not a human ADOPT_POLICY_REVISION record for %s' % REVISION_ID)
    if ad.get('revision_content_sha256') != proposed_policy_revision()['content_sha256']:
        why.append('the revision adoption names other revision content')
    da = acceptance._t(ad.get('decided_at'))
    if da is None or (now is not None and da >= acceptance._t(now)):
        why.append('decided_at must be an instant before the transfer decision')
    return why


def _leaves(x):
    if isinstance(x, dict):
        for v in x.values():
            yield from _leaves(v)
    elif isinstance(x, list):
        for v in x:
            yield from _leaves(v)
    else:
        yield x


# ---------------------------------------------------------------- transfer test

def structural_problems(cal, f, signals=(), judged_lengths=()):
    """Coverage problems of world features f against a calibration (and, when given, of the signals / judged lengths)."""
    why = []
    why += features_problems(f)
    st = cal.get('stratum') or {}
    for k in CATEGORICAL_FEATURES + IDENTITY_FEATURES:
        if _cat(f, k) != st.get(k):
            why.append('%s %r != calibrated %r' % (k, _cat(f, k), st.get(k)))
    for k, rng in sorted(((cal.get('coverage') or {}).get('numeric') or {}).items()):
        x = f.get(k)
        if rng is None or not isinstance(x, (int, float)) or not rng[0] <= x <= rng[1]:
            why.append('%s %r outside the validated range %s' % (k, x, rng))
    for s in signals:
        if s not in cal.get('signals', []):
            why.append('signal %s not calibrated' % s)
            continue
        for T in judged_lengths:
            e = (cal['vif'].get(s) or {}).get(_tkey(T))
            if not e:
                why.append('%s: judged length %g s outside the calibrated lengths %s (no extrapolation in T)' % (s, T, cal['judged_lengths_s']))
            elif e.get('status') != 'MEASURED':
                why.append('%s at %g s: INFEASIBLE in the calibration' % (s, T))
    return why


def distance(cal, f):
    d = 0.0
    for k, rng in ((cal.get('coverage') or {}).get('numeric') or {}).items():
        if rng and rng[1] > rng[0] and isinstance(f.get(k), (int, float)):
            d += ((f[k] - (rng[0] + rng[1]) / 2) / (rng[1] - rng[0])) ** 2
    return math.sqrt(d)


def _project_hi(value, hi, W, W2):
    """Planning projection of a CI's upper end from W to W2 windows (relative log half-width ~ 1 / sqrt(W)); the extended baseline is
    then judged by its own measured CI, never by the projection."""
    if value is None or hi is None or value <= 0 or hi <= value:
        return hi
    return value * (hi / value) ** math.sqrt(W / float(W2))


def _factor(p, hi, mx, x):
    """The variance inflation implied by a noise parameter's upper bound `hi` above the validated maximum `mx` (1 when hi <= mx):
    tau and phi enter the windowed variance linearly (long-run variance = tau x the per-window variance; binomial variance x phi);
    the excess squared CV enters the per-window count variance as (1 + mu cv2)."""
    if hi <= mx:
        return 1.0
    if p == 'cv2':
        return (1 + x['mu'] * hi) / (1 + x['mu'] * mx)
    return hi / mx if mx > 0 else math.inf


def _noise_test(cal, N, which, W, step, w_max, last_look):
    """Per series: the per-window counts two-sided inside the DERIVATION range (else FAIL when disjoint, INSUFFICIENT when
    straddling); each applicable noise parameter one-sided against the largest validated value:
      PASS     upper bound <= validated max
      FAIL     the CI lower end > validated max (a significant excess: the world is outside the calibrated population)
      EXTEND   (first look only) the projected upper bound fits within the bounded extension
      INFLATE  otherwise: the transferred variance is multiplied by the factor the upper bound implies (pessimistic CI end)
      INSUFFICIENT  the parameter is not measured on the baseline, or the calibration has no validated value for it (missing in a
                    derivation world: review 1 F4).
    Returns (tests, worst, windows needed, inflation factor of the series)."""
    tests, need, infl = [], W, 1.0
    cov = cal['coverage']
    rng = (cov.get('counts_per_window') or {}).get(which)
    c = N.get('counts_per_window')
    if not c or not rng:
        tests.append({'series': which, 'param': 'counts_per_window', 'status': 'INSUFFICIENT', 'why': 'not measured / not calibrated'})
    elif c['lo'] >= rng[0] and c['hi'] <= rng[1]:
        tests.append({'series': which, 'param': 'counts_per_window', 'status': 'PASS', 'ci': [c['lo'], c['hi']], 'range': rng})
    elif c['hi'] < rng[0] or c['lo'] > rng[1]:
        tests.append({'series': which, 'param': 'counts_per_window', 'status': 'FAIL', 'ci': [c['lo'], c['hi']], 'range': rng,
                      'why': 'per-window counts outside the validated range (traffic level / amplification not calibrated)'})
    else:
        tests.append({'series': which, 'param': 'counts_per_window', 'status': 'INSUFFICIENT', 'ci': [c['lo'], c['hi']], 'range': rng,
                      'why': 'the counts CI straddles the validated range edge'})
    nm = (cov.get('noise_max') or {}).get(which) or {}
    for p in params_for(which):
        mx = nm.get(p)
        if mx is None:
            tests.append({'series': which, 'param': p, 'status': 'INSUFFICIENT',
                          'why': 'no validated value: the parameter is missing in a derivation world (never a pass)'})
            continue
        x = N.get(p)
        if x is None:
            tests.append({'series': which, 'param': p, 'status': 'INSUFFICIENT', 'why': 'not measured on the same-world baseline'})
            continue
        t = {'series': which, 'param': p, 'value': x['value'], 'upper': x['hi'], 'validated_max': mx}
        if x['hi'] <= mx:
            t['status'] = 'PASS'
        elif _lower_exceeds(x, mx, p):
            t.update(status='FAIL', why='significant excess: the CI lower end is above the validated maximum')
        else:
            W2 = None
            if not last_look and x['value'] <= mx:
                for W_ in range(W + 1, w_max + 1):
                    if p == 'cv2':
                        proj = max(0.0, (_project_hi(x['D'], x['D_hi'], W, W_) - 1) / x['mu'])
                    else:
                        proj = _project_hi(x['value'], x['hi'], W, W_)
                    if proj <= mx:
                        W2 = W_
                        break
            if W2 is not None:
                t.update(status='EXTEND', windows_needed=W2, why='upper bound above the validated maximum; projected to fit at %d windows '
                         '(%.0f s)' % (W2, W2 * step))
                need = max(need, W2)
            else:
                fct = _factor(p, x['hi'], mx, x)
                t.update(status='INFLATE', factor=fct, why='upper bound above the validated maximum and no bounded extension can fit: the '
                         'transferred variance is inflated by %.4g (pessimistic CI end)' % fct)
                infl *= fct
        tests.append(t)
    order = {'PASS': 0, 'INFLATE': 1, 'EXTEND': 2, 'INSUFFICIENT': 3, 'FAIL': 4}
    return tests, max((t['status'] for t in tests), key=lambda s: order[s]), need, infl


def _stability_test(cal, M, which, alpha):
    """Within-baseline level stability (a partial, fresh-world check of the hour-scale assumption): the log mean rate of the first
    and second half of the same-world baseline; z = difference / sqrt(2 VIF_hi V_poisson(half) + 2 gamma_hi) with the stratum's
    lograte calibration at its shortest calibrated length; |z| > z_{1 - alpha / 4} (two-sided, alpha / 2 per look) is a significant
    level shift inside the baseline: FAIL (NOT_EQUIVALENT). It detects only shifts INSIDE the baseline; shifts after it are covered
    by the transferred hour-scale term, not detected."""
    sig = '%s/lograte' % which
    ent = [(float(T), (cal['vif'].get(sig) or {}).get(_tkey(T))) for T in cal['judged_lengths_s']]
    ent = [(T, e) for T, e in ent if e and e.get('status') == 'MEASURED' and e.get('hour')]
    if not ent:
        return {'series': which, 'param': 'level_stability', 'status': 'NOT_APPLICABLE', 'why': 'no calibrated lograte entry'}
    T, e = min(ent, key=lambda x: x[0])
    xs = []
    for sg in M['raw']['segments']:
        xs += list(sg.get('slot_ops') if which == 'slot' else (sg.get('queue') or {}).get('consumed') if which == 'queue'
                   else (sg.get(which) or {}).get('requests') or [])
    h = len(xs) // 2
    step = float(M['raw']['step_s'])
    if h < 2 or not sum(xs[:h]) > 0 or not sum(xs[h:2 * h]) > 0:
        return {'series': which, 'param': 'level_stability', 'status': 'INSUFFICIENT', 'why': 'baseline too short or silent'}
    a, b = sum(xs[:h]), sum(xs[h:2 * h])
    lam = (a + b) / (2.0 * h * step)
    vhalf = e['vif_hi'] / (lam * h * step)
    se = math.sqrt(2 * vhalf + 2 * e['hour']['gamma_hi'])
    zz = (math.log(b) - math.log(a)) / se
    crit = acceptance.z(1 - alpha / 4.0)
    return {'series': which, 'param': 'level_stability', 'value': zz, 'z_crit': crit, 'calibrated_length_s': T,
            'status': 'FAIL' if abs(zz) > crit else 'PASS',
            'why': None if abs(zz) <= crit else 'a significant level shift inside the same-world baseline'}


def _prior_problems(prior, fresh, registry, policy, decided_at, ev):
    """Round 1 is bound to a stamped round-0 EXTEND_BASELINE decision of the SAME world (review 1 F5)."""
    why = []
    if not isinstance(prior, dict) or prior.get('schema') != DECISION_SCHEMA or not common.verify_stamp(prior):
        return ['round 1 needs the stamped round-0 transfer decision (prior)']
    f = fresh.get('features') or {}
    if prior.get('decision') != 'EXTEND_BASELINE' or prior.get('extension_round') != 0:
        why.append('the prior decision is not a round-0 EXTEND_BASELINE (%s, round %s): at most %d looks' % (
            prior.get('decision'), prior.get('extension_round'), MAX_LOOKS))
    for k, mine in (('world_id', f.get('world_id')), ('registry_sha256', (registry or {}).get('content_sha256')),
                    ('policy_sha256', sp.policy_sha256(policy)), ('family', fresh.get('family')), ('signals', list(fresh.get('signals') or [])),
                    ('judged_lengths_s', list(fresh.get('judged_lengths_s') or [])), ('horizon_s', fresh.get('horizon_s'))):
        if prior.get(k) != mine:
            why.append('round 1 differs from round 0 in %s' % k)
    shas = [_ev_sha(s) for s in ev]
    p0 = (prior.get('baseline') or {}).get('evidence_sha256') or []
    if shas[:len(p0)] != p0 or len(shas) <= len(p0):
        why.append('the round-1 baseline must be the registered round-0 baseline followed by its extension (same evidence prefix)')
    t0 = acceptance._t(prior.get('decided_at'))
    if t0 is None or acceptance._t(decided_at) is None or acceptance._t(decided_at) <= t0:
        why.append('round 1 must be decided after round 0')
    return why


def _lower_exceeds(x, mx, p):
    """The CI lower end lies above the validated maximum (a significant excess) - mirrored from the upper end on the log scale."""
    v, hi = x['value'], x['hi']
    if p == 'cv2':
        D, Dh = x['D'], x['D_hi']
        if D <= 0 or Dh <= D:
            return (D - 1) / x['mu'] > mx
        Dl = D * D / Dh
        return (Dl - 1) / x['mu'] > mx
    if v <= 0 or hi <= v:
        return v > mx
    return v * v / hi > mx


def transfer_decision(registry, fresh, policy, bounds, decided_at, prior=None, adoptions=None, revision_adoption=None, ledger=None):
    """The QUALIFY transfer decision for one fresh world (see the module doc). `fresh` = {features, baseline_evidence: [pre-injection
    segments of the SAME world], signals, judged_lengths_s, family, horizon_s (baseline END -> end of the last judged window, from
    the planned schedule), registered_baseline_s (the baseline length registered before it was taken)}; `bounds` = the adopted
    class-S bounds (baseline_s = [min, max]). `prior` = None for round 0; for round 1 the stamped round-0 EXTEND_BASELINE decision
    (MAX_LOOKS = 2 is enforced by that binding)."""
    pp = sp.params(policy)
    alpha = 1 - pp['ci']
    f = fresh.get('features') or {}
    ev = fresh.get('baseline_evidence') or []
    signals, lengths = list(fresh.get('signals') or []), list(fresh.get('judged_lengths_s') or [])
    rnd = 0 if prior is None else 1
    hz = fresh.get('horizon_s')
    base = {'schema': DECISION_SCHEMA, 'world_id': f.get('world_id'), 'world_bundle_sha256': f.get('world_bundle_sha256'),
            'regime': f.get('regime'), 'family': fresh.get('family'), 'decided_at': decided_at,
            'extension_round': rnd, 'signals': signals, 'judged_lengths_s': lengths, 'horizon_s': hz,
            'registered_baseline_s': fresh.get('registered_baseline_s'),
            'prior_sha256': (prior or {}).get('content_sha256') if prior is not None else None,
            'policy_sha256': sp.policy_sha256(policy), 'registry_sha256': (registry or {}).get('content_sha256'), 'code': code_identity(),
            'baseline': {'evidence_sha256': [_ev_sha(s) for s in ev], 'evidence_ids': [s.get('evidence_id') for s in ev]},
            'generalization': 'one fresh world judged under a transferred calibration: SINGLE_WORLD evidence, never population-level; '
                              'its hour-scale variance is TRANSFERRED from the stratum, not measured on this world',
            'usable_for': None, 'selected': None, 'candidates': [], 'tests': [], 'transferred': {}, 'reasons': []}

    def done(decision, *reasons, **kw):
        base.update(kw)
        base['decision'] = decision
        base['reasons'] += list(reasons)
        return common.stamp(base)
    why = features_problems(f)
    if not ev:
        why.append('no same-world baseline evidence (MISSING: never ACCEPTED)')
    for s in ev:
        if s.get('phase') not in derive.PRE_INJECTION_PHASES:
            why.append('%s: phase %r is not pre-injection' % (s.get('evidence_id'), s.get('phase')))
    end = _ev_end(ev)
    if ev and (end is None or acceptance._t(decided_at) is None or end > acceptance._t(decided_at)):
        why.append('the baseline evidence is undated or ends after decided_at %s (the decision is taken on finished evidence)' % decided_at)
    base['baseline']['end'] = end
    try:
        for s in signals:
            _sig(s)
    except TransferError as e:
        why.append(str(e))
    if not signals or not lengths:
        why.append('signals and judged_lengths_s are required')
    if not isinstance(hz, (int, float)) or isinstance(hz, bool) or not hz > 0:
        why.append('horizon_s (baseline end -> end of the last judged window, planned) is required')
    rb = fresh.get('registered_baseline_s')
    if not isinstance(rb, (int, float)) or isinstance(rb, bool) or not rb > 0:
        why.append('registered_baseline_s (the baseline length registered before the baseline was taken) is required')
    b = (bounds or {}).get('baseline_s')
    if not (isinstance(b, (list, tuple)) and len(b) == 2 and all(isinstance(x, (int, float)) and x > 0 for x in b) and b[0] <= b[1]):
        why.append('bounds.baseline_s [min, max] (adopted class-S bound) is required')
        b = None
    reg_why = registry_problems(registry)
    if reg_why:
        why += ['registry: ' + w for w in reg_why]
    if prior is not None and not why:
        why += _prior_problems(prior, fresh, registry, policy, decided_at, ev)
    lwhy = ledger_problems(ledger, f.get('world_id'), 'ROUND1' if prior is not None else 'ROUND0', fresh, prior)
    why += lwhy
    if why:
        return done('INVALID_INPUT', *why)
    base['ledger'] = ledger.describe()
    real_done = done

    def done(decision, *reasons, **kw):                 # every judged round is appended to the per-world ledger (review 2 M5)
        rec = real_done(decision, *reasons, **kw)
        if decision != 'INVALID_INPUT':
            ledger.append(f.get('world_id'), 'ROUND1' if prior is not None else 'ROUND0', rec)
        return rec
    cands = [c for c in latest(registry) if c['status'] == 'VALIDATED']
    if not cands:
        return done('NO_CALIBRATION', 'the registry holds no VALIDATED calibration (statistical insufficiency: no transfer, never a PASS)')
    ranked = []
    for c in cands:
        pr = structural_problems(c, f, signals, lengths)
        ranked.append({'calibration_id': c['calibration_id'], 'version': c['version'], 'content_sha256': c['content_sha256'],
                       'covered': not pr, 'problems': pr, 'distance': distance(c, f), '_c': c})
    ranked.sort(key=lambda r: (not r['covered'], r['distance'], r['calibration_id']))
    base['candidates'] = [{k: v for k, v in r.items() if k != '_c'} for r in ranked]
    if not ranked[0]['covered']:
        return done('REFUSED_OUTSIDE_COVERAGE', 'no VALIDATED calibration covers this world (structure, providers, release identity, '
                    'judged lengths): transfer refused, a same-world D-STAT-4 Gate-A remains the route')
    cal = ranked[0]['_c']
    if prior is not None and (prior.get('selected') or {}).get('content_sha256') != cal['content_sha256']:
        return done('INVALID_INPUT', 'round 1 selects another calibration than round 0')
    base['selected'] = {'calibration_id': cal['calibration_id'], 'version': cal['version'], 'content_sha256': cal['content_sha256'],
                        'rule': 'the structurally nearest covered VALIDATED calibration (deterministic order); it alone is tested'}
    M = measure(ev, alpha)
    step = float(_v(M, 'base_step_s'))
    W = sum(sg.get('n', 0) for sg in M['raw']['segments'])
    base['baseline'].update(windows=W, seconds=W * step)
    if W * step < float(b[0]) - 1e-9:
        return done('INVALID_INPUT', 'the baseline (%.0f s) is shorter than bounds.baseline_s minimum %.0f s' % (W * step, b[0]))
    if W * step > float(b[1]) + 1e-9:
        return done('INVALID_INPUT', 'the baseline (%.0f s) exceeds bounds.baseline_s maximum %.0f s' % (W * step, b[1]))
    want = float(rb) if prior is None else float((prior.get('extension') or {}).get('seconds_total') or -1)
    if abs(W * step - want) > step + 1e-9:
        return done('INVALID_INPUT', 'the baseline (%.0f s) is not the registered length (%.0f s): a baseline is judged at the length '
                    'registered before it was taken (round 0) or the round-0 extension total (round 1)' % (W * step, want))
    w_max = int(math.floor(float(b[1]) / step))
    worst_all, need, infl = 'PASS', W, {}
    order = {'NOT_APPLICABLE': 0, 'PASS': 0, 'INFLATE': 1, 'EXTEND': 2, 'INSUFFICIENT': 3, 'FAIL': 4}
    last = rnd >= MAX_LOOKS - 1
    for which in sorted({_sig(s)[0] for s in signals}):
        N = noise(M, which, alpha)
        tests, worst, nd, fct = _noise_test(cal, N, which, W, step, w_max, last)
        st = _stability_test(cal, M, which, 1 - pp['ci'])
        tests.append(st)
        worst = max(worst, st['status'], key=lambda s: order[s])
        base['tests'] += tests
        need, infl[which] = max(need, nd), fct
        worst_all = max(worst_all, worst, key=lambda s: order[s])
    if worst_all == 'FAIL':
        return done('NOT_EQUIVALENT', 'the same-world baseline is significantly outside the calibration\'s validated noise or count '
                    'range, or shifts level inside the baseline: transfer refused (no extension can change a significant excess)')
    if worst_all == 'INSUFFICIENT':
        return done('STATISTICAL_INSUFFICIENT', 'a required parameter is not measured on the same-world baseline, has no validated '
                    'value, or its counts straddle the validated range (statistical insufficiency: INCONCLUSIVE, never FAIL and never PASS)')
    if worst_all == 'EXTEND':
        return done('EXTEND_BASELINE', 'one bounded baseline extension (same world, pre-injection, before any freeze)',
                    extension={'windows_total': need, 'seconds_total': need * step, 'additional_seconds': (need - W) * step,
                               'cap_seconds': w_max * step,
                               'rule': 'smallest baseline at which every projected upper bound fits; capped by bounds.baseline_s max; '
                                       'one extension only (round 1 must cite this stamped decision)'})
    WS = winstats(M, pp)
    for sig in signals:
        base['transferred'][sig] = {}
        for T in lengths:
            tv, why2 = transferred_variance(cal, sig, T, M, WS, W * step, float(hz), infl.get(_sig(sig)[0], 1.0))
            if tv is None:
                return done('STATISTICAL_INSUFFICIENT', why2)
            tv['guard_reference'] = tv.pop('reference')
            tv['guard_reference_source'] = 'same-world baseline mean of the window statistic (never transferred)'
            base['transferred'][sig][_tkey(T)] = tv
    base['inflation'] = infl
    ur = adoption_problems((adoptions or {}).get(cal['content_sha256']), cal, decided_at) + revision_adoption_problems(revision_adoption,
                                                                                                                       decided_at)
    base['usable_reasons'] = ur
    return done('ACCEPTED', 'every measured test passed on the selected calibration; the hour-scale term is transferred, not measured' + (
        '' if all(v == 1.0 for v in infl.values()) else ' (with pessimistic variance inflation %s)' % {
            k: round(v, 4) for k, v in infl.items()}), usable_for='DRAFT' if ur else 'FROZEN')


# ---------------------------------------------------------------- M1: the mandatory late pre-injection segment(s)

def _lr_mean(segs, which):
    xs = []
    for sg in segs:
        xs += list(((sg.get(which) or {}).get('requests')) or [])
    return xs


def late_check(decision, baseline_evidence, late_evidence, registry, policy, checked_at, ledger):
    """Review 2 M1 (MANDATORY under D-STAT-4T). After an ACCEPTED transfer decision the same world records >= MIN_LATE_SEGMENTS
    pre-injection segment(s), each starting >= MIN_GATE_A_GAP_S (the frozen 1 h Gate-A separation) after the baseline END and at
    least as long as the longest judged window. Per calibrated lograte series: z = (m_late - m_baseline) / sqrt(VIF_hi V_poisson
    (baseline) + VIF_hi V_poisson(late) + 2 gamma_hi), with the calibration's own numbers; |z| > z_{1 - alpha/2} on ANY late
    segment refuses NOT_EQUIVALENT (a refusal is the safe side: no multiplicity correction is taken, which lowers the refusal
    threshold). This samples the fresh world's own hour-scale level ONCE more; it detects a level shift between the baseline and
    the late segment, not one after the late segment. Returns a stamped record: CONFIRMED | NOT_EQUIVALENT |
    STATISTICAL_INSUFFICIENT | INVALID_INPUT."""
    pp = sp.params(policy)
    alpha = float(policy['family_wise']['alpha'])
    base = {'schema': LATE_SCHEMA, 'decision_sha256': (decision or {}).get('content_sha256'), 'world_id': (decision or {}).get('world_id'),
            'checked_at': checked_at, 'late_evidence_sha256': [_ev_sha(x) for x in late_evidence or []], 'tests': [], 'reasons': [],
            'late_end': _ev_end(late_evidence or []), 'code': code_identity()}

    def done(status, *why):
        base.update(status=status)
        base['reasons'] += list(why)
        rec = common.stamp(base)
        if status != 'INVALID_INPUT':
            ledger.append(base['world_id'], 'LATE', rec)
        return rec
    why = []
    if not isinstance(decision, dict) or decision.get('schema') != DECISION_SCHEMA or not common.verify_stamp(decision) \
            or decision.get('decision') != 'ACCEPTED':
        why.append('the late check needs a stamped ACCEPTED transfer decision')
        return common.stamp(dict(base, status='INVALID_INPUT', reasons=why))
    if [_ev_sha(x) for x in baseline_evidence or []] != decision['baseline']['evidence_sha256']:
        why.append('the baseline evidence is not the decision\'s baseline')
    late_evidence = late_evidence or []
    if len(late_evidence) < MIN_LATE_SEGMENTS:
        why.append('%d late segment(s): D-STAT-4T needs >= %d late pre-injection segment(s)' % (len(late_evidence), MIN_LATE_SEGMENTS))
    bend = decision['baseline']['end']
    need_len = max(decision['judged_lengths_s'])
    for x in late_evidence:
        a, b = acceptance._t(x.get('start')), acceptance._t(x.get('end'))
        if x.get('phase') not in derive.PRE_INJECTION_PHASES:
            why.append('%s: not a pre-injection segment' % x.get('evidence_id'))
        if a is None or b is None or a - bend < pp['MIN_GATE_A_GAP_S'] - 1e-9:
            why.append('%s starts %s s after the baseline end (< MIN_GATE_A_GAP_S %s)' % (
                x.get('evidence_id'), None if a is None else round(a - bend), pp['MIN_GATE_A_GAP_S']))
        if a is not None and b is not None and b - a < need_len - 1e-9:
            why.append('%s lasts %.0f s (< the longest judged window %.0f s)' % (x.get('evidence_id'), b - a, need_len))
        if b is not None and acceptance._t(checked_at) is not None and b > acceptance._t(checked_at):
            why.append('%s ends after checked_at' % x.get('evidence_id'))
    why += ledger_problems(ledger, decision.get('world_id'), 'LATE', None, decision, late_evidence)
    if why:
        return done('INVALID_INPUT', *why)
    cal = next((c for c in (registry or {}).get('calibrations') or [] if c.get('content_sha256') == (decision.get('selected') or {}).get(
        'content_sha256')), None)
    if cal is None:
        return done('INVALID_INPUT', 'the selected calibration is not in the registry')
    crit = acceptance.z(1 - alpha / 2.0)
    tested = 0
    for which in sorted({_sig(x)[0] for x in decision['signals']}):
        sig = '%s/lograte' % which
        ent = [(float(T), (cal['vif'].get(sig) or {}).get(_tkey(T))) for T in cal['judged_lengths_s']]
        ent = [(T, e) for T, e in ent if e and e.get('status') == 'MEASURED' and e.get('hour')]
        if not ent:
            continue
        _, e = min(ent, key=lambda t: t[0])
        b = _lr_mean(baseline_evidence, which)
        step = float(baseline_evidence[0]['step_s'])
        if not b or not sum(b) > 0:
            return done('STATISTICAL_INSUFFICIENT', 'no %s requests in the baseline' % which)
        lam = sum(b) / (len(b) * step)
        mb = math.log(sum(b) / (len(b) * step))
        for x in late_evidence:
            l_ = _lr_mean([x], which)
            if not l_ or not sum(l_) > 0:
                return done('STATISTICAL_INSUFFICIENT', 'no %s requests in late segment %s' % (which, x.get('evidence_id')))
            ml = math.log(sum(l_) / (len(l_) * step))
            v = e['vif_hi'] / (lam * len(b) * step) + e['vif_hi'] / (lam * len(l_) * step) + 2 * e['hour']['gamma_hi']
            zz = (ml - mb) / math.sqrt(v)
            tested += 1
            base['tests'].append({'series': which, 'late': x.get('evidence_id'), 'z': zz, 'z_crit': crit,
                                  'lag_s': acceptance._t(x.get('start')) - bend, 'status': 'FAIL' if abs(zz) > crit else 'PASS'})
    if not tested:
        return done('STATISTICAL_INSUFFICIENT', 'no calibrated lograte series to run the mandatory late check')
    if any(t['status'] == 'FAIL' for t in base['tests']):
        return done('NOT_EQUIVALENT', 'the late pre-injection segment departs from the baseline level beyond the calibrated short- and '
                    'hour-scale bound: the fresh world drifts more than its stratum; transfer refused')
    # the reference closest to onset: the LAST late segment (review 2 delta measurement: it removes most of the jump-model false
    # departures that a baseline reference keeps); V_contrast against it = V_short (1 + T / late length) + V_hour
    pp_ = sp.params(policy)
    last = max(late_evidence, key=lambda x: acceptance._t(x.get('start')))
    try:
        ML = measure([last], 1 - pp_['ci'])
        WL = winstats(ML, pp_)
    except Exception as e_:   # noqa: BLE001 - an unmeasurable late segment never confirms
        return done('STATISTICAL_INSUFFICIENT', 'the late segment is not measurable: %s' % e_)
    llen = acceptance._t(last.get('end')) - acceptance._t(last.get('start'))
    params = {}
    for sig, per in decision['transferred'].items():
        which, stat = _sig(sig)
        params[sig] = {}
        for tk, tv in per.items():
            ref = _ref_mean(WL, stat, which, float(tk))
            if ref is None:
                return done('STATISTICAL_INSUFFICIENT', 'no %s reference on the late segment' % sig)
            params[sig][tk] = dict(tv, guard_reference=ref, guard_reference_source='the last late pre-injection segment (same world)',
                                   V_contrast=tv['V_short'] * (1.0 + float(tk) / llen) + tv['V_hour'], reference_length_s=llen)
    base['parameters'] = params
    return done('CONFIRMED', 'the late pre-injection segment(s) agree with the baseline level within the calibrated bound')


def late_problems(late, decision):
    if not isinstance(late, dict) or late.get('schema') != LATE_SCHEMA or not common.verify_stamp(late):
        return ['no stamped late-check record']
    why = []
    if late.get('status') != 'CONFIRMED':
        why.append('late check %s' % late.get('status'))
    if late.get('decision_sha256') != (decision or {}).get('content_sha256'):
        why.append('the late check belongs to another decision')
    return why


class TransferLedger(object):
    """Review 2 M5: the durable per-world attempt ledger of D-STAT-4T. One append-only, hash-chained JSONL file per world under
    `root` (<root>/<sha256(world_id)>.jsonl), written under an exclusive flock. Entries: REGISTER (the baseline length and the late
    plan, BEFORE any evidence is taken; exactly once per world: the file is created with O_EXCL), ROUND0, ROUND1, LATE (each a
    decision sha). Round 0 is allowed exactly once after REGISTER, round 1 only after an EXTEND round 0, the late check only after
    the ACCEPTED round. A broken chain refuses. Residual (as attempts.py): a same-user actor can delete or rewrite the file; there
    is no off-host immutability here."""

    def __init__(self, root):
        self.root = os.path.abspath(root)
        os.makedirs(self.root, exist_ok=True)

    def describe(self):
        return {'schema': LEDGER_SCHEMA, 'root': self.root}

    def _path(self, world_id):
        return os.path.join(self.root, '%s.jsonl' % common.sha256_obj(world_id))

    def entries(self, world_id):
        p = self._path(world_id)
        if not os.path.exists(p):
            return []
        out, prev = [], '0' * 64
        with open(p) as fh:
            for i, line in enumerate(fh):
                e = json.loads(line)
                if e.get('prev_sha256') != prev or e.get('seq') != i + 1 or not common.verify_stamp(e, 'entry_sha256') \
                        or e.get('world_id') != world_id:
                    raise TransferError('transfer ledger %s: broken chain at line %d' % (p, i + 1))
                prev = e['entry_sha256']
                out.append(e)
        return out

    def _write(self, world_id, kind, payload, create=False):
        p = self._path(world_id)
        flags = os.O_WRONLY | os.O_APPEND | os.O_CREAT | (os.O_EXCL if create else 0)
        try:
            fd = os.open(p, flags, 0o644)
        except FileExistsError:
            raise TransferError('world %s is already registered: a baseline is registered exactly once' % world_id)
        with os.fdopen(fd, 'a') as fh:
            fcntl.flock(fh, fcntl.LOCK_EX)
            ent = self.entries(world_id) if not create else []
            e = common.stamp({'schema': LEDGER_SCHEMA, 'world_id': world_id, 'seq': len(ent) + 1,
                              'prev_sha256': ent[-1]['entry_sha256'] if ent else '0' * 64, 'kind': kind, **payload}, 'entry_sha256')
            fh.write(json.dumps(e, sort_keys=True) + '\n')
            fh.flush()
            os.fsync(fh.fileno())
            fcntl.flock(fh, fcntl.LOCK_UN)
        return e

    def register(self, world_id, registered_baseline_s, late_plan, at):
        """late_plan = [[offset_after_baseline_end_s, duration_s], ...] (>= MIN_LATE_SEGMENTS entries)."""
        return self._write(world_id, 'REGISTER', {'registered_baseline_s': float(registered_baseline_s),
                                                  'late_plan': [[float(a), float(b)] for a, b in late_plan], 'at': at}, create=True)

    def append(self, world_id, kind, rec):
        return self._write(world_id, kind, {'record_sha256': rec['content_sha256'],
                                            'status': rec.get('decision') or rec.get('status')})


def ledger_problems(ledger, world_id, kind, fresh=None, prior=None, late_evidence=None):
    if not isinstance(ledger, TransferLedger):
        return ['a TransferLedger is required (durable per-world attempt ledger: review 2 M5)']
    try:
        ent = ledger.entries(world_id)
    except (TransferError, ValueError) as e:
        return [str(e)]
    kinds = [e['kind'] for e in ent]
    if not ent or kinds[0] != 'REGISTER':
        return ['world %s has no ledger registration (register the baseline and late plan before taking them)' % world_id]
    reg = ent[0]
    why = []
    if kind == 'ROUND0':
        if kinds != ['REGISTER']:
            why.append('round 0 was already judged for world %s (ledger %s): it is never re-run' % (world_id, kinds))
        if fresh is not None and fresh.get('registered_baseline_s') != reg['registered_baseline_s']:
            why.append('registered_baseline_s differs from the ledger registration (%s)' % reg['registered_baseline_s'])
    elif kind == 'ROUND1':
        if kinds != ['REGISTER', 'ROUND0'] or ent[1]['record_sha256'] != (prior or {}).get('content_sha256') or ent[1]['status'] != 'EXTEND_BASELINE':
            why.append('round 1 needs exactly one ledgered round-0 EXTEND_BASELINE equal to the prior (ledger %s)' % kinds)
    elif kind == 'LATE':
        last = ent[-1]
        if kinds[-1] not in ('ROUND0', 'ROUND1') or last['record_sha256'] != (prior or {}).get('content_sha256') or last['status'] != 'ACCEPTED':
            why.append('the late check needs the ledgered ACCEPTED round as its decision and no earlier late check (ledger %s)' % kinds)
        plan = reg.get('late_plan') or []
        end = (prior or {}).get('baseline', {}).get('end')
        got = sorted([round(acceptance._t(x.get('start')) - end), round(acceptance._t(x.get('end')) - acceptance._t(x.get('start')))]
                     for x in late_evidence or [] if end is not None and acceptance._t(x.get('start')) is not None)
        want = sorted([round(a), round(b)] for a, b in plan)
        if got != want:
            why.append('the late segments %s are not the registered late plan %s' % (got, want))
    return why


# ---------------------------------------------------------------- freeze (hash-bound, sealed before injection)

def freeze(decision, late, freeze_at, frozen_by, planned_onset_at=None):
    if not common.verify_stamp(decision) or decision.get('schema') != DECISION_SCHEMA:
        raise TransferError('not a stamped transfer decision')
    if decision['decision'] != 'ACCEPTED':
        raise TransferError('only an ACCEPTED transfer decision is frozen (got %s)' % decision['decision'])
    lw = late_problems(late, decision)
    if lw:
        raise TransferError('the mandatory late pre-injection check is not CONFIRMED for this decision: %s' % '; '.join(lw))
    fz = acceptance._t(freeze_at)
    if fz is None or fz < late['late_end']:
        raise TransferError('freeze_at must follow the end of the late pre-injection segment(s)')
    if fz is None or fz < acceptance._t(decision['decided_at']):
        raise TransferError('freeze_at must be an instant at or after the decision')
    if decision['baseline'].get('end') is None or fz < decision['baseline']['end']:
        raise TransferError('freeze_at must follow the end of the frozen baseline evidence')
    if planned_onset_at is not None and acceptance._t(planned_onset_at) <= fz:
        raise TransferError('the planned onset must follow freeze_at')
    if planned_onset_at is not None and decision['baseline'].get('end') is not None and decision.get('horizon_s') is not None:
        if acceptance._t(planned_onset_at) - decision['baseline']['end'] >= decision['horizon_s']:
            raise TransferError('the planned onset lies beyond the frozen contrast horizon (baseline end + horizon_s)')
    rec = {'schema': FREEZE_SCHEMA, 'status': 'FROZEN_PROSPECTIVE', 'world_id': decision['world_id'], 'family': decision['family'],
           'freeze_at': freeze_at, 'frozen_by': frozen_by, 'planned_onset_at': planned_onset_at,
           'decision_sha256': decision['content_sha256'], 'late_sha256': late['content_sha256'], 'calibration': decision['selected'],
           'baseline_evidence_sha256': common.sha256_obj(decision['baseline']['evidence_sha256']),
           'policy_sha256': decision['policy_sha256'], 'code': code_identity(), 'usable_for': decision['usable_for'],
           'parameters': late['parameters'], 'judged_lengths_s': decision['judged_lengths_s'], 'signals': decision['signals'],
           'horizon_s': decision['horizon_s'], 'registered_baseline_s': decision['registered_baseline_s'],
           'rule': 'every evaluation parameter is fixed here, before injection; verify_freeze refuses a freeze at / after onset, other '
                   'baseline evidence, another decision or any modified byte'}
    return common.stamp(rec)


def verify_freeze(rec, decision, onset_at, baseline_evidence, late=None):
    why = []
    if not isinstance(rec, dict) or rec.get('schema') != FREEZE_SCHEMA or not common.verify_stamp(rec):
        return ['the freeze record is missing, of another schema or modified (content_sha256)']
    if not isinstance(late, dict) or late.get('content_sha256') != rec.get('late_sha256'):
        why.append('the freeze is not bound to the given late-check record')
    else:
        why += ['late: ' + w for w in late_problems(late, decision)]
    if not common.verify_stamp(decision) or rec['decision_sha256'] != decision.get('content_sha256'):
        why.append('the freeze is bound to another (or a modified) transfer decision')
    on = acceptance._t(onset_at)
    if on is None or on <= acceptance._t(rec['freeze_at']):
        why.append('onset %s is not after freeze_at %s: not prospective' % (onset_at, rec['freeze_at']))
    end = ((decision or {}).get('baseline') or {}).get('end')
    if on is not None and end is not None and rec.get('horizon_s') is not None and on - end >= rec['horizon_s']:
        why.append('onset %s lies beyond the frozen contrast horizon (baseline end + %.0f s): the transferred hour-scale term does '
                   'not cover it' % (onset_at, rec['horizon_s']))
    if common.sha256_obj([_ev_sha(s) for s in baseline_evidence]) != rec['baseline_evidence_sha256']:
        why.append('the baseline evidence differs from the frozen baseline')
    for s in baseline_evidence:
        e = acceptance._t(s.get('end'))
        if e is not None and e > acceptance._t(rec['freeze_at']):
            why.append('%s ends after freeze_at' % s.get('evidence_id'))
    if rec['code']['sha256'] != code_identity()['sha256']:
        why.append('the transfer code changed since the freeze (code identity)')
    return why


def seal_freeze(rec, path):
    """Write the freeze once, read-only (0444); never replaces."""
    common.write_once(path, rec)
    return common.sha256_file(path)


# ---------------------------------------------------------------- the PROPOSED policy revision (never adopted here)

COMPOSITE_BOUND = (
    'review 2 M2 (chosen: keep rho_max = 1 - power and STATE the composite bound). A VALIDATED calibration bounds, at confidence '
    '1 - SELFTEST_GAMMA, the share rho of the stratum\'s worlds that fail validation below rho_max = 1 - power = 0.2; it does NOT '
    'bound it near alpha. For a fresh world drawn from the stratum, P(false departure) <= (1 - rho) alpha + rho f_fail <= alpha + '
    'rho_max f_fail, where f_fail (<= 1) is the false-departure rate of a failing (e.g. drifting) world after the mandatory late '
    'check; worst case alpha + rho_max = 0.25; measured per out-of-stratum world after the late check (review-2 models, one late segment, '
    'late reference): 0.10 / 0.14 / 0.06 for iid hour-scale offsets sd 0.05 / 0.1 / 0.2 and 0.01 / 0.03 / 0.00 for 1/h jumps of sd 0.1 / 0.2 / 0.3. '
    'Tightening rho_max to alpha would need H_MIN = ceil(ln SELFTEST_GAMMA / ln(1 - alpha)) = 77 held-out D-STAT-4 worlds AND would '
    'refuse correct calibrations, because the frozen per-world screens alone refuse about alpha (~5 %) of healthy worlds per signal '
    '(INFEASIBLE = FAIL); so it is not chosen.')

REVISION_CHANGES = [
    'D-STAT-4T (alternative for FROZEN): the variance of every judged window statistic may come from a VALIDATED, human-ADOPTED '
    'stratum calibration when the fresh world\'s transfer decision is ACCEPTED AND its mandatory late check is CONFIRMED: V = '
    'V_short + V_hour, V_short = max(VIF_hi x inflation x V_poisson(pessimistic same-world inputs), measured same-world V), V_hour '
    '= 2 gamma_hi added for every contrast beyond the baseline',
    'hour-scale bound for a NEW world: gamma_hi = max(the pooled chi-square confidence bound, the log-scale between-world '
    '(1 - alpha) prediction bound over the derivation worlds, the largest per-world value); an unbounded component or a span beyond '
    'the calibrated lags refuses',
    'MANDATORY late pre-injection segment(s): >= 1 segment starting >= MIN_GATE_A_GAP_S after the baseline end, as long as the '
    'longest judged window, registered in the per-world ledger before the baseline; refusal when the late-vs-baseline level '
    'contrast exceeds z_{1-alpha/2} sqrt(VIF_hi V_poisson(baseline) + VIF_hi V_poisson(late) + 2 gamma_hi). The hour-scale '
    'component remains TRANSFERRED; the late segment samples the fresh world\'s level once more and refuses gross drift',
    'D-STAT-4 unchanged for every derivation and validation world; a drifting fresh world that the same-world rules would refuse is '
    'not refused by those rules under D-STAT-4T (only by the late check and the stability test): a stated difference',
    'MAX_GATE_A_AGE_S unchanged for same-world Gate-A; under D-STAT-4T the calibration is bound to the release identity',
    'guards compare the pre-injection window with the SAME-WORLD baseline mean; se from V_contrast',
    'transfer test (pre-registered): one structurally selected calibration; counts in the derivation range; noise parameters '
    'one-sided (missing in any derivation world: INSUFFICIENT); within-baseline stability; at most two looks; every round and the '
    'late check ledgered in a durable per-world attempt ledger (registration exactly once, round 0 exactly once)',
    'validation world-level: >= H_MIN = 18 held-out worlds; a world fails on any failing or INFEASIBLE entry or when its own CONTRAST '
    'variance (within x (1 + T / baseline) + 2 gamma_own) or long-run variance exceeds the transferred one; VALIDATED iff P(Bin(H, '
    '1 - power) <= failures) <= SELFTEST_GAMMA',
    'composite bound (stated, not hidden): ' + COMPOSITE_BOUND,
    'unchanged: alpha, power, attenuation, count_assurance, telemetry_alpha, K_REP, K_TAU, N_EFF_MIN, PLATEAU_TOL, TAU_TREND, '
    'OBM_DOF, guard_alpha, SELFTEST_GAMMA, KURTOSIS_MAX, MIN_GATE_A_*, every minimum effect, the same-world INFEASIBLE rules; new: '
    'MAX_LOOKS = 2, H_MIN = 18 (derived), MIN_LATE_SEGMENTS = 1']


def proposed_policy_revision():
    base = sp.default_policy()
    rec = {'schema': REVISION_SCHEMA, 'revision_id': REVISION_ID, 'status': 'PROPOSED', 'effective': False,
           'base_policy_id': base['policy_id'], 'base_policy_sha256': sp.policy_sha256(base), 'changes': REVISION_CHANGES,
           'new_constants': {'MAX_LOOKS': {'value': MAX_LOOKS, 'why': 'the initial same-world baseline and one bounded extension; '
                                           'Bonferroni over the two looks keeps the per-side error at alpha'},
                             'H_MIN': {'value': holdout_min(base), 'why': 'ceil(ln SELFTEST_GAMMA / ln power): zero failing held-out '
                                       'worlds then bound P(VALIDATED | per-world failure rate >= 1 - power) by SELFTEST_GAMMA'},
                             'MIN_LATE_SEGMENTS': {'value': MIN_LATE_SEGMENTS, 'why': 'one fresh-world sample of the level >= the frozen '
                                                   '1 h Gate-A separation after the baseline (review 2 M1)'}},
           'supersedes': 'science-policy-v1-r2-transfer-t2 (review 2: M1 late segment, M2 composite bound, M3 prediction-form hour '
                         'bound, M4 contrast validation, M5 verified records and attempt ledger); t1 (review 1)',
           'composite_bound': COMPOSITE_BOUND,
           'justification': 'docs/factory-v2/QUALIFY-GENERALIZATION-V1.md section 5',
           'adoption': 'human only: revision_adoption_template(); this record is never effective by itself'}
    return common.stamp(rec)


def revision_adoption_template():
    rev = proposed_policy_revision()
    return {'schema': REVISION_ADOPTION_SCHEMA, 'decision': 'ADOPT_POLICY_REVISION', 'revision_id': REVISION_ID,
            'revision_content_sha256': rev['content_sha256'], 'base_policy_sha256': rev['base_policy_sha256'],
            'approver_is_human': True, 'approved_by': FILL + ': the human operator>', 'decided_at': FILL + ': RFC 3339 instant>',
            'independent_review': {'reviewer': FILL + ': the independent statistical reviewer>',
                                   'report_sha256': FILL + ': sha256 of the review report>'},
            'statement': 'I adopt %s prospectively. It adds the D-STAT-4T transfer route; it does not change D-STAT-4 for the worlds '
                         'that build a calibration, any error rate, power, minimum effect or INFEASIBLE rule, or any frozen record.'
                         % REVISION_ID}
