package evalplane

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// OracleParityDomain separates the digest of an export's oracle parity
// results from every other digest.
const OracleParityDomain = "odys.oracle-parity.v1"

// OracleResultsSHA256 is the digest a release binding commits to as
// parity_result_sha256: sha256(OracleParityDomain + "\x00" +
// Canonical(results)). The exporter records it in PROVENANCE.json and the
// evaluator server recomputes it from the results it serves, so there is
// exactly one definition.
func OracleResultsSHA256(results []Check) (string, error) {
	if results == nil {
		results = []Check{}
	}
	canon, err := release.Canonical(results)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(OracleParityDomain+"\x00"), canon...))

	return hex.EncodeToString(sum[:]), nil
}
