// Package adversarial holds independent negative controls of the production controller.
//
// It contains no production code. Every control is a black-box test written
// against the exported API of productionrun, production, qualification and
// snapshot, from the threat model (H27 hostile audit §C.3, §C.6, §D.4; A3-v2
// C1; O3D B07/B08/B11) rather than from the authors' tests.
//
// Each control logs one machine-readable line
//
//	A7RESULT id=<ID> expect=<rule> observed=<what> verdict=<PASS|FINDING|BLOCKED|OBSERVATION>
//
// and fails (t.Error) when the expected refusal is not observed. A failing
// control is a finding to report, never a test to soften. The suite writes
// only under t.TempDir() and touches no cluster, network or historical state.
package adversarial
