package main

// DUAL-CADENCE CANDIDATE (not activated): the dataset record names the
// archived BRAIN_5S view (brainview_5s_sha256) only when it is verified
// against its raw record and carries no privileged value or forbidden key.
// A withheld view never changes the Factory admission facts: ODYS must take
// a 5 s view only when the dataset record names it.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

func brainView5sDigest(a admission, res episodeharness.Result, extra []string, m *dataset.Manifest) []string {
	brainJSON, present, leaked, err := episodeharness.ArchivedBrainView5s(a.archive, a.scenario, res, extra...)
	if !present {
		// The reason is Brain-plane provenance, never a Factory diagnostic:
		// "" (disabled) leaves the 72427b7 record unchanged.
		m.BrainView5sStatus = string(res.BrainPlane5s)
		if res.BrainPlane5s == brainview.Plane5sArchived {
			// The run archived a plane the archive does not hold.
			m.BrainView5sStatus = string(brainview.Plane5sWithheld)
		}
		return nil
	}
	m.BrainView5sStatus = string(brainview.Plane5sWithheld)
	if err != nil {
		return []string{"brainview-5s withheld: " + err.Error()}
	}
	if keys, kerr := dataset.ForbiddenKeys(brainJSON); kerr != nil {
		return []string{"brainview-5s withheld: keys: " + kerr.Error()}
	} else if len(keys) > 0 || len(leaked) > 0 {
		return []string{"brainview-5s withheld: privileged values or forbidden keys in the 5 s view"}
	}
	sum := sha256.Sum256(brainJSON)
	m.BrainView5sSHA256 = hex.EncodeToString(sum[:])
	m.BrainView5sStatus = string(brainview.Plane5sArchived)

	return nil
}

// brainView5sRecordConsistent: a record names a 5 s view iff its status is
// ARCHIVED (a record without a status predates it, or has the Brain plane
// disabled, and then names none), and the status is a known one.
func brainView5sRecordConsistent(m dataset.Manifest) error {
	if m.BrainView5sStatus == "" {
		if m.BrainView5sSHA256 != "" {
			return fmt.Errorf("brainview-5s named without a brainview_5s_status")
		}
		return nil
	}
	known := false
	for _, s := range brainview.Plane5sStatuses() {
		known = known || string(s) == m.BrainView5sStatus
	}
	if !known {
		return fmt.Errorf("brainview_5s_status %q is not a known status", m.BrainView5sStatus)
	}
	if (m.BrainView5sStatus == string(brainview.Plane5sArchived)) != (m.BrainView5sSHA256 != "") {
		return fmt.Errorf("brainview_5s_status %s with brainview_5s_sha256 %q", m.BrainView5sStatus, m.BrainView5sSHA256)
	}

	return nil
}
