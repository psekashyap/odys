package quiescence

// Minimal exports for q01c (D): q01c reuses q01's D-STAT-5a classification
// and binomial_upper arithmetic instead of forking them. Thin wrappers only;
// no behaviour change.

// ScientificCheck reports whether a Q01 check id is a SCIENTIFIC check
// (D-STAT-5a): only those are downgraded by a measured guard departure;
// integrity / precondition checks never are.
func ScientificCheck(id string) bool { return scientificCheck(id) }

// BinomialUpperEffectiveCounts are binomial_upper's directional effective
// counts (k_B, n_B, k_w, n_w) at inflation infl (>= 1; < 1 is read as 1):
// k_w and n_B floored, n_w and k_B ceiled (exact at multiples, 1e-9), each
// k capped at its n (iface 1.8 D-1 / D-2).
func BinomialUpperEffectiveCounts(kB, nB, kw, nw, infl float64) (kBe, nBe, kwe, nwe int64) {
	return upperEff(kB, nB, kw, nw, infl)
}

// BinomialUpperPValue is binomial_upper's p-value p*: the least level a at
// which the window's kw of nw rejects Binomial(nw, U_B(a/2) + d) at a/2,
// U_B the one-sided Clopper-Pearson upper bound of the baseline's kB of nB
// (bisection, 100 steps; 1 when it does not reject at 1). Pass the
// effective counts.
func BinomialUpperPValue(kB, nB, kw, nw int64, d float64) float64 {
	return upperPValue(kB, nB, kw, nw, d)
}

// BinomialUpperRejects is binomial_upper's test at level a on effective
// counts.
func BinomialUpperRejects(kB, nB, kw, nw int64, d, a float64) bool {
	return upperRejects(kB, nB, kw, nw, d, a)
}
