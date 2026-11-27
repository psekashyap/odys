package campaignrun

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
)

// Generation phases, in their only legal order.
const (
	PhaseNone        = ""
	PhaseSelected    = "SELECTED"
	PhasePlanned     = "PLANNED"
	PhasePreflightOK = "PREFLIGHT_OK"
	PhaseStarted     = "STARTED"
	PhaseReturned    = "EPISODE_RETURNED"
	PhaseArchive     = "ARCHIVE_VERIFIED"
	PhaseCleanup     = "CLEANUP_VERIFIED"
	PhaseAdmission   = "ADMISSION_RECORDED"
	PhaseDQ          = "DQ_VERIFIED"
	PhasePostflight  = "POSTFLIGHT_OK"
	PhaseClosed      = "CLOSED"
)

var phaseOrder = map[string]int{
	PhaseNone: 0, PhaseSelected: 1, PhasePlanned: 2, PhasePreflightOK: 3, PhaseStarted: 4, PhaseReturned: 5,
	PhaseArchive: 6, PhaseCleanup: 7, PhaseAdmission: 8, PhaseDQ: 9, PhasePostflight: 10, PhaseClosed: 11,
}

var kindPhase = map[string]string{
	KindSelected: PhaseSelected, KindPlanned: PhasePlanned, KindPreflightOK: PhasePreflightOK, KindStart: PhaseStarted,
	KindEpisodeReturned: PhaseReturned, KindArchiveVerified: PhaseArchive, KindCleanupVerified: PhaseCleanup,
	KindAdmission: PhaseAdmission, KindDQVerified: PhaseDQ, KindPostflightOK: PhasePostflight,
}

// Generation outcomes.
const (
	OutcomeAccepted = "ACCEPTED"
	OutcomeStopped  = "STOPPED"
	OutcomeSkipped  = "SKIPPED"
)

// Ledger record payloads.
type (
	// InitRecord opens a campaign ledger.
	InitRecord struct {
		CampaignID      string            `json:"campaign_id"`
		AuthoritySHA256 string            `json:"campaign_authority_sha256"`
		PreviewSHA256   string            `json:"selection_preview_sha256"`
		SelectorVersion string            `json:"selector_version"`
		ProtectedRoots  map[string]string `json:"protected_roots_tree_sha256"`
	}
	// AuthorizedRecord records a validated human authorization.
	AuthorizedRecord struct {
		Block                  string   `json:"block"`
		FirstGeneration        int64    `json:"first_generation"`
		LastGeneration         int64    `json:"last_generation"`
		AuthorizationSHA256    string   `json:"authorization_sha256"`
		AuthorizedBy           string   `json:"authorized_by"`
		HighProfileDecision    string   `json:"high_profile_decision"`
		PilotReviewRef         string   `json:"pilot_review_ref,omitempty"`
		ExtensionJustification []string `json:"extension_justification,omitempty"`
	}
	// SelectedRecord records a verified freeze.
	SelectedRecord struct {
		FreezePath            string         `json:"freeze_path"`
		FreezeSHA256          string         `json:"freeze_sha256"`
		CandidateID           string         `json:"candidate_id"`
		EpisodeID             string         `json:"episode_id"`
		Seed                  int64          `json:"seed"`
		Regime                string         `json:"regime"`
		LoadProfile           string         `json:"load_profile"`
		CandidateCount        int            `json:"candidate_count"`
		EligibleCount         int            `json:"eligible_count"`
		NovelEligibleCount    int            `json:"novel_eligible_count"`
		DrawRank              int            `json:"draw_rank"`
		NoveltyScore          float64        `json:"novelty_score"`
		NearestDuplicateScore float64        `json:"nearest_duplicate_score"`
		NearestWorld          string         `json:"nearest_world"`
		NearestWorldSource    string         `json:"nearest_world_source"`
		NormalizedFingerprint string         `json:"normalized_topology_fingerprint"`
		RejectedReasons       map[string]int `json:"rejected_reasons"`
	}
	// PlannedRecord records the write-once plan files.
	PlannedRecord struct {
		RunDir        string `json:"run_dir"`
		DQSidecarRoot string `json:"dq_sidecar_root"`
		PlanSHA256    string `json:"plan_sha256"`
		TargetsSHA256 string `json:"targets_sha256"`
		ContextSHA256 string `json:"context_sha256"`
	}
	// StartRecord records the one start of a generation's episode.
	StartRecord struct {
		EpisodeID string `json:"episode_id"`
	}
	// ReturnedRecord records the runner's return.
	ReturnedRecord struct {
		RunnerError     string  `json:"runner_error,omitempty"`
		DurationSeconds float64 `json:"duration_seconds"`
	}
	// ArchiveRecord records a verified archive.
	ArchiveRecord struct {
		ArchiveSHA256 string `json:"archive_sha256"`
		Size          int64  `json:"size"`
		Members       int    `json:"members"`
	}
	// CleanupRecord records verified cleanup.
	CleanupRecord struct {
		NamespaceGoneSeconds float64 `json:"namespace_gone_seconds"`
	}
	// AdmissionRecord pins the scientific verdict and manifest digest.
	AdmissionRecord struct {
		ManifestSHA256 string   `json:"manifest_sha256"`
		Disposition    string   `json:"disposition"`
		Reasons        []string `json:"reasons"`
	}
	// DQRecord records the verified sidecar.
	DQRecord struct {
		SidecarSHA256 string     `json:"sidecar_sha256"`
		Fitness       string     `json:"dataset_fitness"`
		Reasons       []string   `json:"fitness_reasons"`
		Telemetry     RowMetrics `json:"telemetry"`
	}
	// ClosedRecord closes a generation.
	ClosedRecord struct {
		Outcome              string `json:"outcome"`
		OutcomeClass         string `json:"outcome_class"`
		StopRule             RuleID `json:"stop_rule,omitempty"`
		ScorecardRowSHA256   string `json:"scorecard_row_sha256,omitempty"`
		GenerationSumsSHA256 string `json:"generation_sha256sums_sha256,omitempty"`
	}
	// ResumeRecord records a human resolution of a non-ABORT stop.
	ResumeRecord struct {
		ResolvedRule     RuleID `json:"resolved_rule"`
		ResolutionPath   string `json:"resolution_path"`
		ResolutionSHA256 string `json:"resolution_sha256"`
		ResolvedBy       string `json:"resolved_by"`
	}
)

// GenState is one generation's ledger-derived state.
type GenState struct {
	Generation int64
	Phase      string
	Closed     bool
	Outcome    string
	StopRule   RuleID
	Fitness    string
	Selected   *SelectedRecord
	Planned    *PlannedRecord
	Admission  *AdmissionRecord
	DQ         *DQRecord
	Returned   *ReturnedRecord
	Archive    *ArchiveRecord
	ClosedRec  *ClosedRecord
	Started    bool
}

// State is the campaign state derived from the ledger alone.
type State struct {
	Init             *InitRecord
	Authorized       map[string]AuthorizedRecord
	Gens             map[int64]*GenState
	Unresolved       *Stop
	Aborted          bool
	AbortStop        *Stop
	Stops            []Stop
	BlocksComplete   map[string]bool
	CampaignComplete bool
	episodes         map[string]int64
	lastClosed       int64
}

// Gen is generation g's state (nil if never touched).
func (s *State) Gen(g int64) *GenState { return s.Gens[g] }

// LastClosed is the highest closed generation (0 if none).
func (s *State) LastClosed() int64 { return s.lastClosed }

// NextGeneration is the only generation that may be worked on next.
func (s *State) NextGeneration() int64 { return s.lastClosed + 1 }

// InFlight is a generation that started (cluster contact) and did not
// close: an interrupted controller (H30).
func (s *State) InFlight() *GenState {
	if g := s.Gens[s.NextGeneration()]; g != nil && g.Started && !g.Closed {
		return g
	}

	return nil
}

// AuthorizedFor is the recorded authorization covering g.
func (s *State) AuthorizedFor(g int64) (AuthorizedRecord, bool) {
	for _, a := range s.Authorized {
		if g >= a.FirstGeneration && g <= a.LastGeneration {
			return a, true
		}
	}

	return AuthorizedRecord{}, false
}

// DeriveState replays the ledger. Any record out of the legal order (a
// skipped or repeated generation, a phase out of order, a second START, a
// repeated episode, a resume of an ABORT) is H29.
func DeriveState(c campaign.SelectorConfigV2, entries []Entry) (*State, error) {
	st := &State{Authorized: map[string]AuthorizedRecord{}, Gens: map[int64]*GenState{}, BlocksComplete: map[string]bool{}, episodes: map[string]int64{}}
	bad := func(e Entry, format string, args ...any) error {
		return NewStop(H29, e.Generation, "LEDGER", "seq %d %s: %s", e.Seq, e.Kind, fmt.Sprintf(format, args...))
	}
	for _, e := range entries {
		if st.Init == nil && e.Kind != KindCampaignInit {
			return nil, bad(e, "the first record must be %s", KindCampaignInit)
		}
		switch e.Kind {
		case KindCampaignInit:
			if st.Init != nil {
				return nil, bad(e, "second campaign init")
			}
			var r InitRecord
			if err := e.Decode(&r); err != nil || r.CampaignID != c.CampaignID {
				return nil, bad(e, "init for another campaign or undecodable (%v)", err)
			}
			st.Init = &r
		case KindAuthorized:
			var r AuthorizedRecord
			if err := e.Decode(&r); err != nil {
				return nil, bad(e, "%v", err)
			}
			if _, dup := st.Authorized[r.Block]; dup {
				return nil, bad(e, "block %s authorized twice", r.Block)
			}
			if st.Aborted {
				return nil, bad(e, "authorization after ABORT")
			}
			st.Authorized[r.Block] = r
		case KindStop:
			var r Stop
			if err := e.Decode(&r); err != nil {
				return nil, bad(e, "%v", err)
			}
			st.Stops = append(st.Stops, r)
			if r.Class == ClassAbort {
				rr := r
				st.Aborted, st.AbortStop = true, &rr
			}
			if r.Class != ClassTerminal {
				rr := r
				st.Unresolved = &rr
			}
			// A stop after cluster contact consumes the generation's slot.
			if gs := st.Gens[r.Generation]; gs != nil && gs.Started && !gs.Closed {
				gs.Closed, gs.Outcome, gs.StopRule, gs.Phase = true, OutcomeStopped, r.Rule, PhaseClosed
				st.lastClosed = r.Generation
			}
			// An empty selection (H05) is a deterministic property of the
			// sealed inputs: re-selecting can never change it, so the slot
			// is consumed without execution.
			if r.Rule == H05 && r.Generation == st.NextGeneration() && st.Gens[r.Generation] == nil {
				st.Gens[r.Generation] = &GenState{Generation: r.Generation, Closed: true, Outcome: OutcomeStopped, StopRule: H05, Phase: PhaseClosed}
				st.lastClosed = r.Generation
			}
		case KindResume:
			var r ResumeRecord
			if err := e.Decode(&r); err != nil {
				return nil, bad(e, "%v", err)
			}
			if st.Aborted {
				return nil, bad(e, "a CAMPAIGN_ABORT is never resumed")
			}
			if st.Unresolved == nil || st.Unresolved.Rule != r.ResolvedRule || r.ResolutionSHA256 == "" || r.ResolvedBy == "" {
				return nil, bad(e, "resume does not resolve the open stop")
			}
			st.Unresolved = nil
		case KindBlockComplete:
			var r AuthorizedRecord
			if err := e.Decode(&r); err != nil {
				return nil, bad(e, "%v", err)
			}
			st.BlocksComplete[r.Block] = true
		case KindCampaignComplete:
			st.CampaignComplete = true
		case KindObservation:
			gs := st.Gens[e.Generation]
			if gs == nil || !gs.Started || gs.Closed {
				return nil, bad(e, "observation outside a running generation")
			}
		case KindSkipped, KindClosed:
			gs := st.Gens[e.Generation]
			if gs == nil || gs.Closed {
				return nil, bad(e, "close of a generation that is not open")
			}
			var r ClosedRecord
			if err := e.Decode(&r); err != nil {
				return nil, bad(e, "%v", err)
			}
			if e.Kind == KindSkipped && (gs.Phase != PhaseSelected || r.Outcome != OutcomeSkipped) {
				return nil, bad(e, "only a selected, never-started generation can be skipped")
			}
			if e.Kind == KindClosed && (gs.Phase != PhasePostflight || (r.Outcome != OutcomeAccepted && r.Outcome != OutcomeStopped)) {
				return nil, bad(e, "close before POSTFLIGHT_OK (phase %s) or outcome %q", gs.Phase, r.Outcome)
			}
			gs.Closed, gs.Outcome, gs.StopRule, gs.Phase, gs.ClosedRec = true, r.Outcome, r.StopRule, PhaseClosed, &r
			st.lastClosed = e.Generation
		default:
			phase, ok := kindPhase[e.Kind]
			if !ok {
				return nil, bad(e, "unhandled kind")
			}
			if st.Aborted {
				return nil, bad(e, "generation record after ABORT")
			}
			g := e.Generation
			if g != st.NextGeneration() {
				return nil, bad(e, "G%d recorded while G%d is the next generation (no skip, no rerun)", g, st.NextGeneration())
			}
			gs := st.Gens[g]
			if gs == nil {
				if e.Kind != KindSelected {
					return nil, bad(e, "G%d must start with %s", g, KindSelected)
				}
				if _, ok := st.AuthorizedFor(g); !ok {
					return nil, bad(e, "G%d is not covered by a recorded authorization", g)
				}
				gs = &GenState{Generation: g}
				st.Gens[g] = gs
			}
			prev := phaseOrder[gs.Phase]
			next := phaseOrder[phase]
			// PREFLIGHT_OK may repeat before START (idempotent recheck).
			if !(next == prev+1 || (phase == PhasePreflightOK && gs.Phase == PhasePreflightOK)) {
				return nil, bad(e, "G%d phase %s after %s", g, phase, gs.Phase)
			}
			if st.Unresolved != nil && phase == PhaseStarted {
				return nil, bad(e, "G%d started with an unresolved stop", g)
			}
			gs.Phase = phase
			switch e.Kind {
			case KindSelected:
				var r SelectedRecord
				if err := e.Decode(&r); err != nil {
					return nil, bad(e, "%v", err)
				}
				gs.Selected = &r
			case KindPlanned:
				var r PlannedRecord
				if err := e.Decode(&r); err != nil {
					return nil, bad(e, "%v", err)
				}
				gs.Planned = &r
			case KindStart:
				var r StartRecord
				if err := e.Decode(&r); err != nil || gs.Selected == nil || r.EpisodeID != gs.Selected.EpisodeID {
					return nil, bad(e, "start of an episode that is not the selection (%v)", err)
				}
				if prior, dup := st.episodes[r.EpisodeID]; dup {
					return nil, bad(e, "episode %s already executed at G%d", r.EpisodeID, prior)
				}
				st.episodes[r.EpisodeID] = g
				gs.Started = true
			case KindEpisodeReturned:
				var r ReturnedRecord
				_ = e.Decode(&r)
				gs.Returned = &r
			case KindArchiveVerified:
				var r ArchiveRecord
				_ = e.Decode(&r)
				gs.Archive = &r
			case KindAdmission:
				var r AdmissionRecord
				if err := e.Decode(&r); err != nil {
					return nil, bad(e, "%v", err)
				}
				gs.Admission = &r
			case KindDQVerified:
				var r DQRecord
				if err := e.Decode(&r); err != nil {
					return nil, bad(e, "%v", err)
				}
				gs.DQ, gs.Fitness = &r, r.Fitness
			}
		}
	}

	return st, nil
}
