package slotadmission

import (
	"context"
	"errors"
	"time"
)

// Request is one slot's Gate-A sub-phase request.
type Request struct {
	// Want is the binding the stage must qualify. It has passed Preflight.
	Want Binding
	// EvidenceDir is the empty directory the stage writes its sealed
	// evidence into (the recorded-stage layout, see LoadStageDir).
	EvidenceDir string
	// Deadline bounds the whole stage (deploy is done by the caller; this is
	// the qualification, restoration and cleanup). The slot-budget component sets it.
	Deadline time.Time
	// World names the slot's own sealed world, for a Qualifier that deploys
	// it (LW-1). It is not part of the admission: Admit judges the stage
	// evidence against Want only, so a Qualifier that deploys another world
	// fails WORLD_IDENTITY (G02), never qualifies.
	World World
}

// World is the sealed schedule identity of a slot's world.
type World struct {
	EpisodeID   string
	Seed        int64
	Regime      string
	LoadProfile string
}

// Qualifier runs exactly one live Gate-A stage for one slot, on the slot's
// own world and target, and leaves sealed evidence in Request.EvidenceDir.
//
// Contract for an implementation:
//   - one attempt only: no retry, no second target, no substitute world;
//   - it never decides admission: the caller admits with AdmitStageDir;
//   - any error, timeout or partial run leaves whatever evidence exists and
//     returns; the slot then closes GATE_A_NOT_QUALIFIED (G01), consumed.
//
// No live implementation exists in this package and none has been executed
// so far. NotExecuted is the only implementation provided.
type Qualifier interface {
	Qualify(ctx context.Context, req Request) error
}

// ErrLiveNotExecuted is returned by NotExecuted.
var ErrLiveNotExecuted = errors.New("slotgatea: live Gate-A is NOT_EXECUTED on the Day 9 candidate (no live Qualifier is wired)")

// NotExecuted is the offline Qualifier: it never touches anything and
// always refuses, so wiring it yields GATE_A_NOT_QUALIFIED for every fault
// slot.
type NotExecuted struct{}

func (NotExecuted) Qualify(context.Context, Request) error { return ErrLiveNotExecuted }

// AdmitStageDir loads the sealed stage directory for want.ActuatorID
// (LoadStageDir: full on-disk seal verification first) and admits it.
// An unsealed or incomplete directory is NOT_QUALIFIED (G01); a directory
// whose seal does not verify is FORGED (G03).
func AdmitStageDir(dir string, want Binding, policy Policy, now time.Time) Verdict {
	if pf := Preflight(want, policy); pf.State != GateAQualified {
		return pf
	}
	raw, err := LoadStageDir(dir, want.ActuatorID)
	if err != nil {
		var f findings
		if errors.Is(err, ErrStageSealMismatch) {
			f.add(Forged, "%v", err)
		} else {
			f.add(NotQualified, "%v", err)
		}

		return f.verdict(Verdict{})
	}

	return Admit(raw, want, policy, now)
}

// RunSlot is the whole Gate-A sub-phase of one fault slot: Preflight, one
// Qualify call, then AdmitStageDir at now(). It never retries. A Qualify
// error is NOT_QUALIFIED (G01) even when evidence was left behind: an
// interrupted stage never qualifies.
func RunSlot(ctx context.Context, q Qualifier, req Request, policy Policy, now func() time.Time) Verdict {
	if pf := Preflight(req.Want, policy); pf.State != GateAQualified {
		return pf
	}
	if q == nil {
		var f findings
		f.add(NotQualified, "no Qualifier")

		return f.verdict(Verdict{})
	}
	if err := q.Qualify(ctx, req); err != nil {
		var f findings
		f.add(NotQualified, "Gate-A stage did not complete: %v", err)

		return f.verdict(Verdict{})
	}

	return AdmitStageDir(req.EvidenceDir, req.Want, policy, now())
}
