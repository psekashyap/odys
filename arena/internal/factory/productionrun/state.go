package productionrun

import (
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// Slot phases, in their only legal order.
const (
	PhaseNone     = ""
	PhaseSelected = "SELECTED"
	// D9 fault slots: the per-slot Gate-A sub-phase between SELECTED and
	// PLANNED. Once GATE_A_STARTED is recorded the slot is consumed.
	PhaseGateAStarted  = "GATE_A_STARTED"
	PhaseGateAAdmitted = "GATE_A_ADMITTED"
	// C14-COMPOUND: member B's Gate-A sub-phase, after member A's.
	PhaseGateABStarted  = "GATE_A_B_STARTED"
	PhaseGateABAdmitted = "GATE_A_B_ADMITTED"
	PhasePlanned        = "PLANNED"
	PhasePreflightOK    = "PREFLIGHT_OK"
	PhaseStarted        = "STARTED"
	PhaseReturned       = "EPISODE_RETURNED"
	PhaseArchive        = "ARCHIVE_VERIFIED"
	PhaseCleanup        = "CLEANUP_VERIFIED"
	PhaseAdmission      = "ADMISSION_RECORDED"
	PhaseTruth          = "EVALUATOR_TRUTH_RECORDED"
	PhaseDQ             = "DQ_VERIFIED"
	PhasePostflight     = "POSTFLIGHT_OK"
	PhaseClosed         = "CLOSED"
)

var phaseOrder = map[string]int{
	PhaseNone: 0, PhaseSelected: 1, PhaseGateAStarted: 1, PhaseGateAAdmitted: 1, PhaseGateABStarted: 1, PhaseGateABAdmitted: 1, PhasePlanned: 2, PhasePreflightOK: 3, PhaseStarted: 4, PhaseReturned: 5,
	PhaseArchive: 6, PhaseCleanup: 7, PhaseAdmission: 8, PhaseTruth: 9, PhaseDQ: 10, PhasePostflight: 11, PhaseClosed: 12,
}

var kindPhase = map[string]string{
	KindSlotSelected: PhaseSelected, KindGateAStarted: PhaseGateAStarted, KindGateAAdmitted: PhaseGateAAdmitted,
	KindGateABStarted: PhaseGateABStarted, KindGateABAdmitted: PhaseGateABAdmitted, KindPlanned: PhasePlanned, KindPreflightOK: PhasePreflightOK, KindStart: PhaseStarted,
	KindEpisodeReturned: PhaseReturned, KindArchiveVerified: PhaseArchive, KindCleanupVerified: PhaseCleanup,
	KindAdmission: PhaseAdmission, KindTruthRecorded: PhaseTruth, KindDQVerified: PhaseDQ, KindPostflightOK: PhasePostflight,
}

// Slot outcomes.
const (
	OutcomeAccepted       = "ACCEPTED"
	OutcomeStopped        = "STOPPED"
	OutcomeInterrupted    = "INTERRUPTED"
	OutcomeEmpty          = "EMPTY"
	OutcomeSkippedNotAuth = "SKIPPED_NOT_AUTHORIZED"
	// OutcomeGateANotQualified closes a D9 fault slot whose per-slot Gate-A
	// did not qualify (G01): consumed, never retried, no substitute world.
	OutcomeGateANotQualified = "GATE_A_NOT_QUALIFIED"
)

// Outcome classes of an executed slot.
const (
	ClassInclude              = "INCLUDE"
	ClassReviewContinue       = "REVIEW_CONTINUE"
	ClassNotTrainableContinue = "NOT_TRAINABLE_CONTINUE"
	ClassStoppedOutcome       = "STOPPED"
	ClassNotExecuted          = "NOT_EXECUTED"
)

// Ledger record payloads.
type (
	InitRecord struct {
		CampaignID                 string             `json:"campaign_id"`
		AuthoritySHA256            string             `json:"production_authority_sha256"`
		SelectorVersion            string             `json:"selector_version"`
		Runtime                    production.Runtime `json:"runtime"`
		SealedParametersSHA256     string             `json:"sealed_parameters_sha256"`
		HistoricalLedgerHeadSHA256 string             `json:"historical_ledger_head_sha256"`
		ProtectedRoots             map[string]string  `json:"protected_roots_tree_sha256"`
	}
	AuthorizedRecord struct {
		AuthorizationSHA256 string                `json:"authorization_sha256"`
		AuthorizedBy        string                `json:"authorized_by"`
		FirstSequence       int64                 `json:"first_sequence"`
		EpisodeModes        []factory.EpisodeMode `json:"episode_modes_authorized"`
		FaultFamilies       []string              `json:"fault_families_authorized"`
		SlotPolicy          string                `json:"controlled_fault_slot_policy"`
		CanaryReviewRef     string                `json:"canary_review_ref,omitempty"`
		QualificationMode   string                `json:"qualification_mode"`
		// CompoundPairs (C14-COMPOUND) is the authorization's compound_pairs.
		CompoundPairs []string `json:"compound_pairs,omitempty"`
	}
	EpochSealedRecord struct {
		Epoch               int64  `json:"epoch"`
		EpochID             string `json:"epoch_id"`
		SchedulePath        string `json:"schedule_path"`
		ScheduleSHA256      string `json:"schedule_sha256"`
		PriorScheduleSHA256 string `json:"prior_schedule_sha256"`
		Status              string `json:"status"`
		EmptySlots          int    `json:"empty_slots"`
	}
	SelectedRecord struct {
		EpochID     string              `json:"epoch_id"`
		SlotIndex   int                 `json:"slot_index"`
		EpisodeMode factory.EpisodeMode `json:"episode_mode"`
		FaultFamily string              `json:"fault_family,omitempty"`
		CandidateID string              `json:"candidate_id,omitempty"`
		EpisodeID   string              `json:"episode_id,omitempty"`
		Seed        int64               `json:"seed,omitempty"`
		Regime      string              `json:"regime"`
		LoadProfile string              `json:"load_profile"`
		Empty       bool                `json:"empty"`
		Runnable    bool                `json:"runnable"`
		// WorldBundleSHA256 is the slot's world bundle: the E7 world-group
		// split key (datasetsplit.LedgerSlotPaths reads it).
		WorldBundleSHA256 string `json:"world_bundle_sha256,omitempty"`
		// CompoundFamily (C14-COMPOUND) is member B's family of a compound
		// slot; it decides the slot's legal Gate-A phases at replay.
		CompoundFamily string `json:"compound_family,omitempty"`
	}
	PlannedRecord struct {
		RunDir              string   `json:"run_dir"`
		DQSidecarRoot       string   `json:"dq_sidecar_root"`
		ExperimentTruthRoot string   `json:"experiment_truth_root"`
		ScenarioID          string   `json:"scenario_id"`
		FaultIDs            []string `json:"fault_ids"`
		TargetsSHA256       string   `json:"targets_sha256"`
		ContextSHA256       string   `json:"context_sha256"`
	}
	StartRecord struct {
		EpisodeID string `json:"episode_id"`
		// GateAGap (C12) is a gated slot's Gate-A gap evidence.
		GateAGap *GateAGapRecord `json:"gate_a_gap,omitempty"`
	}
	ReturnedRecord struct {
		RunnerError     string  `json:"runner_error,omitempty"`
		DurationSeconds float64 `json:"duration_seconds"`
	}
	ArchiveRecord struct {
		ArchiveSHA256 string `json:"archive_sha256"`
		Size          int64  `json:"size"`
		Members       int    `json:"members"`
	}
	CleanupRecord struct {
		NamespaceGoneSeconds float64 `json:"namespace_gone_seconds"`
	}
	AdmissionRecord struct {
		ManifestSHA256 string   `json:"manifest_sha256"`
		Disposition    string   `json:"disposition"`
		Reasons        []string `json:"reasons"`
	}
	// TruthRecord pins the evaluator-private experiment truth by digest only.
	TruthRecord struct {
		ExperimentTruthSHA256 string `json:"experiment_truth_sha256"`
		InjectionRecorded     bool   `json:"injection_recorded"`
		RecoveryVerified      bool   `json:"recovery_verified"`
	}
	DQRecord struct {
		SidecarSHA256                string     `json:"sidecar_sha256"`
		Fitness                      string     `json:"dataset_fitness"`
		Reasons                      []string   `json:"fitness_reasons"`
		ControlledFaultLoadQualified string     `json:"controlled_fault_load_qualified,omitempty"`
		Telemetry                    RowMetrics `json:"telemetry"`
	}
	ClosedRecord struct {
		Outcome      string              `json:"outcome"`
		OutcomeClass string              `json:"outcome_class"`
		StopRule     RuleID              `json:"stop_rule,omitempty"`
		EpisodeMode  factory.EpisodeMode `json:"episode_mode"`
		FaultFamily  string              `json:"fault_family,omitempty"`
		Disposition  string              `json:"disposition,omitempty"`
		Fitness      string              `json:"dataset_fitness,omitempty"`
		Reasons      []string            `json:"reasons,omitempty"`
		SumsSHA256   string              `json:"generation_sha256sums_sha256,omitempty"`
		// D9: the world-group key and the custody manifests of the two
		// sealed trees (episode, evaluator-private).
		WorldBundleSHA256     string `json:"world_bundle_sha256,omitempty"`
		EpisodeManifestSHA256 string `json:"episode_manifest_sha256,omitempty"`
		PrivateManifestSHA256 string `json:"private_manifest_sha256,omitempty"`
		// LocalResearchWithheld (C11): every canonical gate passed and the
		// canonical INCLUDE was withheld (local-research mode); the
		// recorded class is REVIEW_CONTINUE and the canonical class INCLUDE.
		LocalResearchWithheld bool `json:"local_research_withheld,omitempty"`
	}
	// GateAStartedRecord opens a D9 fault slot's Gate-A sub-phase.
	GateAStartedRecord struct {
		Binding     slotgatea.Binding `json:"binding"`
		EvidenceDir string            `json:"evidence_dir"`
	}
	// GateAVerdictRecord is the slotgatea verdict, reasons in full.
	GateAVerdictRecord struct {
		State                      string   `json:"state"`
		RuleID                     string   `json:"rule_id"`
		ReceiptSHA256              string   `json:"receipt_sha256"`
		QualificationReceiptSHA256 string   `json:"qualification_receipt_sha256"`
		SealSHA256                 string   `json:"seal_sha256"`
		AttemptID                  string   `json:"attempt_id"`
		Reasons                    []string `json:"reasons"`
	}
	// ExternalDQRecord is the external DQ + eligibility verdict (E3).
	ExternalDQRecord struct {
		VerdictSHA256 string             `json:"verdict_sha256"`
		Verdict       externaldq.Verdict `json:"verdict"`
		StageSeal     string             `json:"stage_seal_sha256"`
	}
	// QuiescenceRecord is the post-Gate-A quiescence verdict (Q01).
	// Recorded twice under a pre-registered Q01 contract: not established
	// at Gate-A, then the contract's evaluation of the sealed episode stage
	// at SLOT_ACCEPT (Contract, Outcome and the hashes are set).
	QuiescenceRecord struct {
		Established      bool     `json:"established"`
		Reasons          []string `json:"reasons"`
		Contract         string   `json:"contract,omitempty"`
		Outcome          string   `json:"outcome,omitempty"`
		TolerancesSHA256 string   `json:"tolerances_sha256,omitempty"`
		VerdictSHA256    string   `json:"verdict_sha256,omitempty"`
	}
	// StageSealedRecord pins the custody seal of the stage the external
	// tools validated (the run directory).
	StageSealedRecord struct {
		ManifestSHA256 string `json:"manifest_sha256"`
	}
	// GateARegistryHeadRecord witnesses the Gate-A attempt registry head of
	// one authority/family after a gatea-run (D9-010 ExpectHead).
	GateARegistryHeadRecord struct {
		RegistryRoot    string `json:"gate_a_registry_root"`
		AuthoritySHA256 string `json:"production_authority_sha256"`
		Family          string `json:"family"`
		Sequence        int    `json:"sequence"`
		HeadSHA256      string `json:"head_sha256"`
	}
	// UploadRecord is the off-VM upload and independent read-back of one
	// closed slot's sealed trees (E6).
	UploadRecord struct {
		Trees    map[string]string `json:"trees"`
		Receipts []custody.Receipt `json:"receipts"`
	}
	DiskWarningRecord struct {
		FreeGiB      float64 `json:"free_gib"`
		WarningFloor float64 `json:"warning_floor_gib"`
		Cleared      bool    `json:"cleared"`
	}
	StopRequestRecord struct {
		RequestSHA256 string `json:"request_sha256"`
		Reason        string `json:"reason"`
		RequestedBy   string `json:"requested_by"`
	}
	StopRecord struct {
		Stop Stop   `json:"stop"`
		All  []Stop `json:"all"`
	}
	// CredentialAuditRecord is the run-start Gate-A credential audit;
	// Rejected maps a family to its refusal (empty: the store was cleared).
	CredentialAuditRecord struct {
		Families []string          `json:"families"`
		Rejected map[string]string `json:"rejected"`
	}
	ResumeRecord struct {
		ResolvedRule     RuleID `json:"resolved_rule"`
		ResolutionPath   string `json:"resolution_path"`
		ResolutionSHA256 string `json:"resolution_sha256"`
		ResolvedBy       string `json:"resolved_by"`
	}
)

// GenState is one slot's ledger-derived state.
type GenState struct {
	Sequence  int64
	Phase     string
	Closed    bool
	Selected  *SelectedRecord
	Planned   *PlannedRecord
	Closing   *ClosedRecord
	Admission *AdmissionRecord
	// SelectedAt is the SLOT_SELECTED entry time (the slot's budget start).
	SelectedAt time.Time
	// GateAStarted: the slot's Gate-A sub-phase began (the slot is consumed).
	GateAStarted bool
	GateA        *GateAVerdictRecord
	// GateABStarted / GateAB (C14-COMPOUND) are member B's Gate-A stage.
	GateABStarted bool
	GateAB        *GateAVerdictRecord
	Quiescence    *QuiescenceRecord
	ExternalDQ    *ExternalDQRecord
	// StageSeal is the D9 episode stage's custody seal (STAGE_SEALED): the
	// slot's episode directory, sealed once before the external DQ and
	// re-verified, never re-sealed, when the slot closes (LW-2).
	StageSeal string
}

// Consumed reports a slot that may never run again: it started its episode
// or its Gate-A sub-phase.
func (g *GenState) Consumed() bool {
	return g.GateAStarted || phaseOrder[g.Phase] >= phaseOrder[PhaseStarted]
}

// legalNext is the legal phase transition table.
func legalNext(from, to string) bool {
	switch to {
	case PhaseGateAStarted:
		return from == PhaseSelected
	case PhaseGateAAdmitted:
		return from == PhaseGateAStarted
	case PhaseGateABStarted:
		return from == PhaseGateAAdmitted
	case PhaseGateABAdmitted:
		return from == PhaseGateABStarted
	case PhasePlanned:
		return from == PhaseSelected || from == PhaseGateAAdmitted || from == PhaseGateABAdmitted
	default:
		return phaseOrder[to] == phaseOrder[from]+1 && from != PhaseGateAStarted && from != PhaseGateAAdmitted &&
			from != PhaseGateABStarted && from != PhaseGateABAdmitted
	}
}

// IsCompound reports a C14-COMPOUND compound slot (from its ledgered
// SLOT_SELECTED record).
func (g *GenState) IsCompound() bool {
	return g != nil && g.Selected != nil && g.Selected.CompoundFamily != ""
}

// legalCompoundNext adds the compound rules to legalNext: only a compound
// slot enters member B's Gate-A phases, and a compound slot plans only
// after member B's Gate-A admitted (never straight after member A's).
func legalCompoundNext(g *GenState, to string) bool {
	compound := g.IsCompound()
	switch {
	case to == PhaseGateABStarted || to == PhaseGateABAdmitted:
		return compound
	case to == PhasePlanned && g.Phase == PhaseGateAAdmitted:
		return !compound
	case to == PhasePlanned && g.Phase == PhaseSelected:
		return !compound
	}

	return true
}

// PatternRow is what the rolling outcome rules read per executed slot.
type PatternRow struct {
	Sequence    int64
	Mode        factory.EpisodeMode
	Family      string
	Class       string
	Fitness     string
	Reasons     []string
	Disposition string
}

// State is the production's ledger-derived state.
type State struct {
	Init           *InitRecord
	Authorizations []AuthorizedRecord
	Epochs         map[int64]EpochSealedRecord
	Gens           map[int64]*GenState
	lastClosed     int64
	Unresolved     *Stop
	// UnresolvedLedgerSeq is the ledger seq of the STOP entry that recorded
	// Unresolved.
	UnresolvedLedgerSeq int64
	// ReplayStop is a stop raised by replay itself (R01: a RESUME whose
	// external resolution document is absent, changed or invalid) that the
	// ledger does not record yet. The production is ABORTED; the controller
	// records it at its next start.
	ReplayStop *Stop
	// CredentialsRejected is the latest run-start credential audit's
	// rejected families (nil or empty: none rejected).
	CredentialsRejected map[string]string
	// Uploaded marks closed D9 slots whose sealed trees were uploaded and
	// independently read back.
	Uploaded map[int64]bool
	// EpochSealedAt is each epoch's EPOCH_SEALED entry time (budget start).
	EpochSealedAt map[int64]time.Time
	Aborted       bool
	AbortStop     *Stop
	Terminated    bool
	TerminalStop  *Stop
	DiskWarned    bool
	Rows          []PatternRow
	EmptyStreak   int
	Stops         []Stop
}

// LastClosed is the last closed sequence.
func (s *State) LastClosed() int64 { return s.lastClosed }

// NextSequence is the next slot to run.
func (s *State) NextSequence() int64 { return s.lastClosed + 1 }

// Gen returns a slot's state.
func (s *State) Gen(seq int64) *GenState { return s.Gens[seq] }

// InFlight is a slot past SELECTED that never closed.
func (s *State) InFlight() *GenState {
	if g := s.Gens[s.NextSequence()]; g != nil && !g.Closed && g.Phase != PhaseNone {
		return g
	}

	return nil
}

// Authorization returns the authorization governing seq (the latest one
// whose first sequence is <= seq).
func (s *State) Authorization(seq int64) (AuthorizedRecord, bool) {
	var out AuthorizedRecord
	ok := false
	for _, a := range s.Authorizations {
		if a.FirstSequence <= seq {
			out, ok = a, true
		}
	}

	return out, ok
}

// DeriveState replays the ledger.
func DeriveState(entries []Entry) (*State, error) {
	st := &State{Epochs: map[int64]EpochSealedRecord{}, Gens: map[int64]*GenState{}, Uploaded: map[int64]bool{}, EpochSealedAt: map[int64]time.Time{}}
	for _, e := range entries {
		if err := st.apply(e); err != nil {
			return nil, err
		}
	}

	return st, nil
}

func (st *State) gen(seq int64) *GenState {
	g := st.Gens[seq]
	if g == nil {
		g = &GenState{Sequence: seq}
		st.Gens[seq] = g
	}

	return g
}

// apply folds one verified entry into the state (the controller applies
// each appended entry, so state never needs a full replay while running).
func (st *State) apply(e Entry) error {
	bad := func(e Entry, format string, args ...any) error {
		return fmt.Errorf("%w: seq %d: %s", ErrLedger, e.Seq, fmt.Sprintf(format, args...))
	}
	gen := st.gen
	{
		switch e.Kind {
		case KindSegmentOpen, KindObservation:
		case KindProductionInit:
			if st.Init != nil {
				return bad(e, "second PRODUCTION_INIT")
			}
			var r InitRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			st.Init = &r
		case KindAuthorized:
			var r AuthorizedRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			st.Authorizations = append(st.Authorizations, r)
		case KindEpochSealed:
			var r EpochSealedRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			if _, dup := st.Epochs[r.Epoch]; dup {
				return bad(e, "epoch %d sealed twice", r.Epoch)
			}
			if r.Epoch > 1 {
				if _, prev := st.Epochs[r.Epoch-1]; !prev {
					return bad(e, "epoch %d sealed before epoch %d", r.Epoch, r.Epoch-1)
				}
			}
			st.Epochs[r.Epoch] = r
			st.EpochSealedAt[r.Epoch] = e.At
		case KindDiskWarning:
			var r DiskWarningRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			st.DiskWarned = !r.Cleared
		case KindCredentialAudit:
			var r CredentialAuditRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			st.CredentialsRejected = r.Rejected
		case KindGateAVerdict, KindGateABVerdict, KindExternalDQ, KindQuiescence, KindStageSealed:
			if e.Sequence != st.lastClosed+1 {
				return bad(e, "%s for P%06d while P%06d is next", e.Kind, e.Sequence, st.lastClosed+1)
			}
			g := gen(e.Sequence)
			if g.Closed || g.Selected == nil {
				return bad(e, "%s for P%06d in phase %q", e.Kind, e.Sequence, g.Phase)
			}
			switch e.Kind {
			case KindGateAVerdict:
				var r GateAVerdictRecord
				if err := e.Decode(&r); err != nil || !g.GateAStarted {
					return bad(e, "GATE_A_VERDICT without GATE_A_STARTED (%v)", err)
				}
				g.GateA = &r
			case KindGateABVerdict:
				var r GateAVerdictRecord
				if err := e.Decode(&r); err != nil || !g.GateABStarted || !g.IsCompound() {
					return bad(e, "GATE_A_B_VERDICT without GATE_A_B_STARTED of a compound slot (%v)", err)
				}
				g.GateAB = &r
			case KindQuiescence:
				var r QuiescenceRecord
				if err := e.Decode(&r); err != nil {
					return bad(e, "%v", err)
				}
				// C10 Q01: only a contract evaluation of the sealed stage,
				// after Gate-A and the stage seal, may establish quiescence.
				if r.Contract != "" && (!g.GateAStarted || g.Quiescence == nil || g.StageSeal == "" || !quiescenceContractOf(g, r.Contract) ||
					(r.Established && r.VerdictSHA256 == "") || r.TolerancesSHA256 == "" || r.Established != (r.Outcome == q01.OutcomePass)) {
					return bad(e, "Q01 evaluation record out of sequence or inconsistent: %+v", r)
				}
				if r.Established && r.Contract == "" {
					return bad(e, "quiescence established without a Q01 contract evaluation")
				}
				g.Quiescence = &r
			case KindExternalDQ:
				var r ExternalDQRecord
				if err := e.Decode(&r); err != nil {
					return bad(e, "%v", err)
				}
				g.ExternalDQ = &r
			case KindStageSealed:
				var r StageSealedRecord
				if err := e.Decode(&r); err != nil || r.ManifestSHA256 == "" || g.StageSeal != "" {
					return bad(e, "STAGE_SEALED without a manifest, or sealed twice (%v)", err)
				}
				g.StageSeal = r.ManifestSHA256
			}
		case KindUploadVerified:
			var r UploadRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			if g := st.Gens[e.Sequence]; g == nil || !g.Closed || st.Uploaded[e.Sequence] {
				return bad(e, "UPLOAD_VERIFIED for P%06d that is not a closed, not yet uploaded slot", e.Sequence)
			}
			st.Uploaded[e.Sequence] = true
		case KindGateARegistryHead:
			// Witness ledgers only; no production state.
		case KindStopRequestHonored:
		case KindStop:
			var r StopRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			s := r.Stop
			st.Stops = append(st.Stops, s)
			if s.Rule == "R01" {
				st.ReplayStop = nil // the replay-detected R01 is now recorded
			}
			switch s.Class {
			case ClassAbort:
				if st.AbortStop == nil {
					st.AbortStop = &s
				}
				st.Aborted = true
			case ClassTerminal:
				st.Terminated, st.TerminalStop = true, &s
			default:
				st.Unresolved, st.UnresolvedLedgerSeq = &s, e.Seq
			}
		case KindResume:
			var r ResumeRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			if st.Unresolved == nil || st.Unresolved.Rule != r.ResolvedRule {
				return bad(e, "RESUME of %s without that unresolved stop", r.ResolvedRule)
			}
			// R01: the hash chain is not a signature. A RESUME clears the
			// stop only while its external resolution document is present,
			// unchanged and resolves exactly this stop.
			campaign := ""
			if st.Init != nil {
				campaign = st.Init.CampaignID
			}
			if _, err := VerifyResolution(r.ResolutionPath, r.ResolutionSHA256, r.ResolvedRule, r.ResolvedBy, st.Unresolved, st.UnresolvedLedgerSeq, campaign); err != nil || st.Init == nil {
				if err == nil {
					err = errors.New("RESUME before PRODUCTION_INIT")
				}
				s := NewStop("R01", st.Unresolved.Sequence, "REPLAY", "ledger seq %d RESUME of %s (%s, sha256 %s): %v", e.Seq, r.ResolvedRule, r.ResolutionPath, r.ResolutionSHA256, err)
				st.Stops = append(st.Stops, s)
				st.ReplayStop = &s
				if st.AbortStop == nil {
					st.AbortStop = &s
				}
				st.Aborted = true
				// The RESUME structurally consumed the open stop (a second
				// RESUME of it is a replay violation, H29); the production is
				// ABORTED by R01 instead of resumed.
				st.Unresolved, st.UnresolvedLedgerSeq = nil, 0

				return nil
			}
			st.Unresolved, st.UnresolvedLedgerSeq = nil, 0
		case KindClosed:
			var r ClosedRecord
			if err := e.Decode(&r); err != nil {
				return bad(e, "%v", err)
			}
			if e.Sequence != st.lastClosed+1 {
				return bad(e, "P%06d closed after P%06d", e.Sequence, st.lastClosed)
			}
			g := gen(e.Sequence)
			if g.Closed {
				return bad(e, "P%06d closed twice", e.Sequence)
			}
			// A7-F3: a slot closes only from the phase its outcome implies.
			if err := legalClose(g, r); err != nil {
				return bad(e, "P%06d %v", e.Sequence, err)
			}
			g.Closed, g.Phase, g.Closing = true, PhaseClosed, &r
			st.lastClosed = e.Sequence
			switch r.Outcome {
			case OutcomeEmpty:
				st.EmptyStreak++
			default:
				st.EmptyStreak = 0
			}
			if r.OutcomeClass == ClassInclude || r.OutcomeClass == ClassReviewContinue || r.OutcomeClass == ClassNotTrainableContinue {
				// C11: the rolling stop rules see the canonical class, so a
				// local-research run stops exactly where the canonical one
				// would (a withheld INCLUDE is not a REVIEW to them).
				class, reasons := r.OutcomeClass, r.Reasons
				if r.LocalResearchWithheld {
					class, reasons = ClassInclude, withoutReason(r.Reasons, LocalResearchWithheld)
				}
				st.Rows = append(st.Rows, PatternRow{Sequence: e.Sequence, Mode: r.EpisodeMode, Family: r.FaultFamily, Class: class,
					Fitness: r.Fitness, Reasons: reasons, Disposition: r.Disposition})
			}
		default:
			phase, ok := kindPhase[e.Kind]
			if !ok {
				return bad(e, "unhandled kind %s", e.Kind)
			}
			if e.Sequence != st.lastClosed+1 {
				return bad(e, "%s for P%06d while P%06d is next", e.Kind, e.Sequence, st.lastClosed+1)
			}
			g := gen(e.Sequence)
			// A fresh PREFLIGHT_OK may follow one recorded before a stop: a
			// resumed slot is re-preflighted, never started on stale facts.
			repeat := phase == PhasePreflightOK && g.Phase == PhasePreflightOK
			if g.Closed || (!repeat && (!legalNext(g.Phase, phase) || !legalCompoundNext(g, phase))) {
				return bad(e, "P%06d %s after %q", e.Sequence, phase, g.Phase)
			}
			g.Phase = phase
			if phase == PhaseGateAStarted {
				g.GateAStarted = true
			}
			if phase == PhaseGateABStarted {
				g.GateABStarted = true
			}
			switch e.Kind {
			case KindSlotSelected:
				var r SelectedRecord
				if err := e.Decode(&r); err != nil {
					return bad(e, "%v", err)
				}
				g.Selected = &r
				g.SelectedAt = e.At
			case KindPlanned:
				var r PlannedRecord
				if err := e.Decode(&r); err != nil {
					return bad(e, "%v", err)
				}
				g.Planned = &r
			case KindAdmission:
				var r AdmissionRecord
				if err := e.Decode(&r); err != nil {
					return bad(e, "%v", err)
				}
				g.Admission = &r
			}
		}
	}

	return nil
}

// legalClose enforces the legal phase sequence of a GENERATION_CLOSED
// (Day 9 A1, A7-F3): ACCEPTED only after POSTFLIGHT_OK with an executed
// outcome class; STOPPED and INTERRUPTED only once the slot STARTED (the
// slot is consumed) and with a known stop rule; EMPTY and
// SKIPPED_NOT_AUTHORIZED only from SELECTED, never executed.
func legalClose(g *GenState, r ClosedRecord) error {
	at := phaseOrder[g.Phase]
	switch r.Outcome {
	case OutcomeAccepted:
		if g.Phase != PhasePostflight {
			return fmt.Errorf("closed %s from phase %q (only after %s)", r.Outcome, g.Phase, PhasePostflight)
		}
		if r.OutcomeClass != ClassInclude && r.OutcomeClass != ClassReviewContinue && r.OutcomeClass != ClassNotTrainableContinue {
			return fmt.Errorf("closed %s with class %q", r.Outcome, r.OutcomeClass)
		}
		// C11: a withheld INCLUDE is recorded REVIEW_CONTINUE with its reason.
		if r.LocalResearchWithheld && (r.OutcomeClass != ClassReviewContinue || len(r.Reasons) == 0 || r.Reasons[len(r.Reasons)-1] != LocalResearchWithheld) {
			return fmt.Errorf("closed %s withheld but class %q / reasons %v", r.Outcome, r.OutcomeClass, r.Reasons)
		}
		// C10 Q01: a gated (fault) episode is INCLUDE only with an
		// established Q01 contract evaluation.
		if g.GateAStarted && (r.OutcomeClass == ClassInclude || r.LocalResearchWithheld) && (g.Quiescence == nil || !g.Quiescence.Established || !quiescenceContractOf(g, g.Quiescence.Contract)) {
			return fmt.Errorf("closed a gated slot %s/%s without an established Q01 contract evaluation (%s, %s or %s)", r.Outcome, r.OutcomeClass, q01.ContractV1, q01.ContractV2, q01.ContractV3)
		}
	case OutcomeGateANotQualified:
		// C14-COMPOUND: member B's NOT_QUALIFIED closes a compound slot
		// from GATE_A_B_STARTED the same way.
		if !g.GateAStarted || (g.Phase != PhaseGateAStarted && !(g.IsCompound() && g.GateABStarted && g.Phase == PhaseGateABStarted)) {
			return fmt.Errorf("closed %s from phase %q (only from %s)", r.Outcome, g.Phase, PhaseGateAStarted)
		}
		if r.OutcomeClass != ClassStoppedOutcome || r.StopRule != "G01" {
			return fmt.Errorf("closed %s with class %q rule %q (only STOPPED/G01)", r.Outcome, r.OutcomeClass, r.StopRule)
		}
	case OutcomeStopped, OutcomeInterrupted:
		if at < phaseOrder[PhaseStarted] && !g.GateAStarted {
			return fmt.Errorf("closed %s from phase %q (a slot that never started is not consumed)", r.Outcome, g.Phase)
		}
		if r.OutcomeClass != ClassStoppedOutcome || !Known(r.StopRule) {
			return fmt.Errorf("closed %s with class %q rule %q", r.Outcome, r.OutcomeClass, r.StopRule)
		}
		if r.Outcome == OutcomeInterrupted && r.StopRule != "H30" {
			return fmt.Errorf("closed %s by %s (only H30)", r.Outcome, r.StopRule)
		}
	case OutcomeEmpty, OutcomeSkippedNotAuth:
		if g.Phase != PhaseSelected || g.Selected == nil {
			return fmt.Errorf("closed %s from phase %q (only from %s)", r.Outcome, g.Phase, PhaseSelected)
		}
		if r.OutcomeClass != ClassNotExecuted {
			return fmt.Errorf("closed %s with class %q", r.Outcome, r.OutcomeClass)
		}
		if (r.Outcome == OutcomeEmpty) != g.Selected.Empty {
			return fmt.Errorf("closed %s but the selected slot has empty=%t", r.Outcome, g.Selected.Empty)
		}
	default:
		return fmt.Errorf("unknown outcome %q", r.Outcome)
	}

	return nil
}
