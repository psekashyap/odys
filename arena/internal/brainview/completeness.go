package brainview

import (
	"fmt"
	"time"
)

// CaptureStatus is the collector's report for one plane in one window.
type CaptureStatus string

const (
	CaptureComplete    CaptureStatus = "COMPLETE"
	CaptureIncomplete  CaptureStatus = "INCOMPLETE"
	CaptureUnavailable CaptureStatus = "UNAVAILABLE"
)

// Capture is collector-side input. CoveredFrom/CoveredTo optionally bound
// the part of the window an INCOMPLETE capture actually covers.
type Capture struct {
	Status      CaptureStatus
	CoveredFrom time.Time
	CoveredTo   time.Time
}

// PlaneStatus is what the Brain is told about a plane. It lets the Brain
// tell "observed, and nothing happened" (COMPLETE with no symptom) apart from
// "not observed" (MISSING) and "partly observed" (INCOMPLETE). Absence of
// telemetry is never reported as COMPLETE.
type PlaneStatus string

const (
	PlaneComplete   PlaneStatus = "COMPLETE"
	PlaneIncomplete PlaneStatus = "INCOMPLETE"
	PlaneMissing    PlaneStatus = "MISSING"
)

// PlaneCompleteness deliberately has no reason field: why a plane is missing
// is not Brain-visible.
type PlaneCompleteness struct {
	Status  PlaneStatus `json:"status"`
	Covered *Window     `json:"covered,omitempty"`
}

// Completeness is reported independently for each frozen plane.
type Completeness struct {
	Logs       PlaneCompleteness `json:"logs"`
	Metrics    PlaneCompleteness `json:"metrics"`
	Traces     PlaneCompleteness `json:"traces"`
	Kubernetes PlaneCompleteness `json:"kubernetes"`
}

// planeCompleteness maps a collector report to Brain-visible completeness.
//
//   - no report and no records       -> MISSING (never assumed complete)
//   - no report but records present  -> INCOMPLETE, coverage unknown
//   - UNAVAILABLE                    -> MISSING; records alongside it are a contradiction
//   - COMPLETE                       -> covers exactly the window
//   - INCOMPLETE                     -> coverage clipped to the window when given
func planeCompleteness(plane string, c Capture, w Window, records int) (PlaneCompleteness, error) {
	bad := func(format string, args ...any) (PlaneCompleteness, error) {
		return PlaneCompleteness{}, fmt.Errorf("%w: %s capture: %s", ErrInvalidInput, plane, fmt.Sprintf(format, args...))
	}

	switch c.Status {
	case "":
		if records == 0 {
			return PlaneCompleteness{Status: PlaneMissing}, nil
		}

		return PlaneCompleteness{Status: PlaneIncomplete}, nil
	case CaptureUnavailable:
		if records != 0 {
			return bad("UNAVAILABLE with %d record(s)", records)
		}

		return PlaneCompleteness{Status: PlaneMissing}, nil
	case CaptureComplete:
		if !c.CoveredFrom.IsZero() || !c.CoveredTo.IsZero() {
			if !c.CoveredFrom.Equal(w.Start) || !c.CoveredTo.Equal(w.End) {
				return bad("COMPLETE coverage must equal the window")
			}
		}
		covered := w

		return PlaneCompleteness{Status: PlaneComplete, Covered: &covered}, nil
	case CaptureIncomplete:
		if c.CoveredFrom.IsZero() || c.CoveredTo.IsZero() {
			return PlaneCompleteness{Status: PlaneIncomplete}, nil
		}
		from, to := c.CoveredFrom.UTC(), c.CoveredTo.UTC()
		if from.Before(w.Start) {
			from = w.Start
		}
		if to.After(w.End) {
			to = w.End
		}
		if !to.After(from) {
			return bad("INCOMPLETE coverage does not intersect the window")
		}
		covered := Window{Start: from, End: to}

		return PlaneCompleteness{Status: PlaneIncomplete, Covered: &covered}, nil
	default:
		return bad("unknown status %q", c.Status)
	}
}
