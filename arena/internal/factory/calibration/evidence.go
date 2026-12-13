package calibration

import "encoding/json"

// EncodeEvidence is the only encoding for authoritative Gate-A evidence files
// (plan, rung results, cleanup proofs, calibrations, sealed parameters).
//
// The live process hashes json.Marshal's compact bytes of every embedded
// json.RawMessage (attempt envelope, raw arena-gate receipt). json.Marshal
// re-emits already-compact raw messages byte for byte, so the stored bytes
// are exactly the hashed bytes and later revalidation (cleanup, calibration,
// sealing, production receipt admission) reads them back unchanged. An
// indenting encoder rewrites raw messages and must never write evidence.
func EncodeEvidence(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	return append(raw, '\n'), nil
}
