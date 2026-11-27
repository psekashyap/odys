// Package qualsup is the Day 9 qualification supervisor: a testing
// supervisor over a frozen, human-authorized manifest of independent cases.
// It is not the scientific controller and it never decides admission.
//
// Each case is one independent Day 9 root, driven through the existing
// command path (`arena-factory-production d9-gatea|d9-run`) with its own run
// configuration and authorization. The supervisor:
//   - starts each case at most once (CASE_STARTED is ledgered before the
//     process starts; a started case is never started again, so no fault is
//     ever applied twice by the supervisor);
//   - classifies the case from the case root's own ledger (productionrun
//     stop rules and slot closings) and never edits, resolves or resumes
//     that root;
//   - verifies cleanup independently (the host probe's world list), runs
//     bounded, allowlisted, case-scoped cleanup recovery, and quarantines
//     the environment when recovery fails;
//   - completes custody of the case's sealed trees (independent read-back)
//     before advancing;
//   - advances to the next case only when every safety predicate holds,
//     and halts on systemic or unrecoverable conditions.
//
// Everything it does is recorded in its own hash-chained ledger.
package qualsup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
)

// ManifestSchema is the frozen campaign manifest.
const ManifestSchema = "arena.day9.qualification-manifest.v1"

// Case kinds: the d9live scope each case runs under.
const (
	KindGateAOnly = "GATE_A_ONLY"
	KindPilot     = "PILOT"
)

// Recovery actions (the only ones the supervisor can take).
const (
	// ActionWait re-observes, bounded, while the case's own cleanup finishes.
	ActionWait = "WAIT_BOUNDED_FOR_EXISTING_CLEANUP"
	// ActionDestroy runs the pinned `arena-ctl destroy <namespace>` for one
	// namespace the case's own stage configuration names (idempotent).
	ActionDestroy = "ARENA_CTL_DESTROY_CASE_NAMESPACE"
)

// Manifest is the frozen, human-authorized campaign.
type Manifest struct {
	Schema          string `json:"schema"`
	CampaignID      string `json:"campaign_id"`
	ManifestVersion string `json:"manifest_version"`
	Classification  string `json:"classification"`
	// SourceRevision is the frozen candidate commit.
	SourceRevision string `json:"source_revision"`
	// Binaries are the measured executables every case uses.
	Binaries struct {
		ArenaFactoryProduction d9live.FileRef `json:"arena_factory_production"`
		ArenaGate              d9live.FileRef `json:"arena_gate"`
		ArenaCtl               d9live.FileRef `json:"arena_ctl"`
	} `json:"binaries"`
	RuntimeImageDigest string `json:"runtime_image_digest"`
	// DQ restates the adopted external DQ authority (every case's run
	// configuration must name the same; d9live verifies the pins).
	DQ struct {
		Authority      string            `json:"authority"`
		Tools          map[string]string `json:"tools"`
		AdoptionSHA256 string            `json:"adoption_sha256"`
	} `json:"dq"`
	Cluster struct {
		KubeContext string `json:"kube_context"`
		ClusterUID  string `json:"cluster_uid"`
	} `json:"cluster"`
	// Host is the read-only host probe between cases; Kubectl is the
	// kubectl the forensics reads use.
	Host    campaignrun.HostProbeConfig `json:"host"`
	Kubectl string                      `json:"kubectl"`
	// CampaignDir holds the supervisor ledger, case logs and scorecards.
	CampaignDir string     `json:"campaign_dir"`
	Budgets     Budgets    `json:"budgets"`
	Recovery    Recovery   `json:"recovery"`
	GlobalStop  GlobalStop `json:"global_stop"`
	// Custody is where the supervisor completes custody of each case's
	// sealed trees that the case controller did not upload (D9-037).
	Custody d9live.CustodyConfig `json:"custody"`
	// LocalResearch (C11) runs every case in local-research mode: the same
	// block as each case's run configuration; custody is local (not
	// independent) and no case can be canonically admitted.
	LocalResearch *d9live.LocalResearchConfig `json:"local_research,omitempty"`
	// Operator is the named operator of every case process.
	Operator string   `json:"operator"`
	Approval Approval `json:"approval"`
	Cases    []Case   `json:"cases"`
}

// Budgets bound the campaign independently of every case's own budgets.
type Budgets struct {
	// CaseMaxSeconds bounds one case process (then SIGINT, the controller
	// unwinds; the supervisor never kills a world itself).
	CaseMaxSeconds int64 `json:"case_max_seconds"`
	// CaseInterruptGraceSeconds is how long an interrupted case may unwind.
	CaseInterruptGraceSeconds int64 `json:"case_interrupt_grace_seconds"`
	// NotAfter is the campaign's hard end.
	NotAfter time.Time `json:"not_after"`
	// SpendCeilingUSD / HourlyCostUSD bound the campaign wall clock: the
	// VM's cost is the only spend; billing is not observed, so the ceiling
	// is enforced as a wall-clock proxy (ceiling / rate hours).
	SpendCeilingUSD float64 `json:"spend_ceiling_usd"`
	HourlyCostUSD   float64 `json:"hourly_cost_usd"`
	// LiveDiskFloorGiB is checked between cases (the pilot authority's
	// floors still apply inside every case).
	LiveDiskFloorGiB float64 `json:"live_disk_floor_gib"`
}

// Recovery is the case-scoped cleanup recovery allowlist.
type Recovery struct {
	Allowlist          []string `json:"allowlist"`
	WaitSeconds        int64    `json:"wait_seconds"`
	PollSeconds        int64    `json:"poll_seconds"`
	MaxDestroyAttempts int      `json:"max_destroy_attempts"`
}

// GlobalStop is when the campaign halts instead of advancing.
type GlobalStop struct {
	// MaxAborts: a production ABORT is never continued past by default.
	MaxAborts int `json:"max_aborts"`
	// MaxConsecutiveEngineeringFailures halts a run of runner/launcher
	// failures (a systemic engineering problem).
	MaxConsecutiveEngineeringFailures int `json:"max_consecutive_engineering_failures"`
	// MaxConsecutiveAdmissionRefusals halts a run of external DQ refusals
	// (a broken DQ authority makes every case inadmissible).
	MaxConsecutiveAdmissionRefusals int `json:"max_consecutive_admission_refusals"`
}

// Approval is the human authorization of the whole campaign.
type Approval struct {
	ApprovedBy      string    `json:"approved_by"`
	ApprovedAt      time.Time `json:"approved_at"`
	ApproverIsHuman bool      `json:"approver_is_human"`
	// FirstLiveCheckpoint is the human record that the documented first-live
	// checkpoint (runbook steps 1-10) passed; the campaign is an amendment
	// beyond it and refuses without it.
	FirstLiveCheckpoint *d9live.FileRef `json:"first_live_checkpoint"`
	// Amendment is the reviewed, versioned amendment that authorizes
	// automatic progression across cases.
	Amendment *d9live.FileRef `json:"amendment"`
}

// Case is one independently authorized test case.
type Case struct {
	CaseID     string `json:"case_id"`
	Family     string `json:"family"`
	ActuatorID string `json:"actuator_id"`
	WorldGroup string `json:"world_group"`
	Kind       string `json:"kind"`
	// Root is the case's own Day 9 root (must not exist before the case).
	Root          string         `json:"root"`
	Config        d9live.FileRef `json:"config"`
	Authorization d9live.FileRef `json:"authorization"`
	AuthorizedBy  string         `json:"authorized_by"`
}

// MinLiveDiskFloorGiB is the sealed pilot authority's live disk floor
// (D9_MULTISEED_PILOT_V1 pilot_bounds.disk_floor_free_gib).
const MinLiveDiskFloorGiB = 25

// ErrManifest reports a manifest the supervisor refuses.
var ErrManifest = errors.New("qualsup: manifest refused")

var caseIDRE = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{2,47}$`)

// LoadManifest reads and pins the manifest (strict decoding, no trailing
// data) and validates it.
func LoadManifest(path, sha string) (Manifest, []byte, error) {
	var m Manifest
	ref := d9live.FileRef{Path: path, SHA256: sha}
	if err := ref.Verify(); err != nil {
		return m, nil, fmt.Errorf("%w: %v", ErrManifest, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return m, nil, fmt.Errorf("%w: %v", ErrManifest, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, nil, fmt.Errorf("%w: %v", ErrManifest, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return m, nil, fmt.Errorf("%w: trailing data", ErrManifest)
	}

	return m, raw, m.Validate()
}

func absClean(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

// Validate refuses an incomplete or unsafe manifest: every value a case
// would otherwise default is required, and the human approval is complete.
// It does not verify pins on disk (Preflight does).
func (m Manifest) Validate() error {
	var why []string
	bad := func(format string, args ...any) { why = append(why, fmt.Sprintf(format, args...)) }
	if m.Schema != ManifestSchema || !caseIDRE.MatchString(m.CampaignID) || m.ManifestVersion == "" {
		bad("schema/campaign_id/manifest_version %q/%q/%q", m.Schema, m.CampaignID, m.ManifestVersion)
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(m.SourceRevision) {
		bad("source_revision %q is not a commit", m.SourceRevision)
	}
	for n, f := range map[string]d9live.FileRef{"arena_factory_production": m.Binaries.ArenaFactoryProduction, "arena_gate": m.Binaries.ArenaGate, "arena_ctl": m.Binaries.ArenaCtl} {
		if !absClean(f.Path) || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(f.SHA256) {
			bad("binaries.%s must be an absolute path and a sha256", n)
		}
	}
	if !strings.HasPrefix(m.RuntimeImageDigest, "sha256:") {
		bad("runtime_image_digest %q", m.RuntimeImageDigest)
	}
	if (m.DQ.Authority != d9live.DQAuthorityV4 && m.DQ.Authority != d9live.DQAuthorityV4C) || len(m.DQ.Tools) != 3 || m.DQ.AdoptionSHA256 == "" {
		bad("dq must restate the adopted %s (or C14-COMPOUND %s) authority, its 3 tool pins and the adoption sha256", d9live.DQAuthorityV4, d9live.DQAuthorityV4C)
	}
	if m.Cluster.KubeContext == "" || m.Cluster.ClusterUID == "" || m.Host.KubeContext != m.Cluster.KubeContext || m.Host.WorldNamespaceRE == "" {
		bad("cluster context/uid and the host probe's context and world namespace regex are required and must agree")
	}
	if _, err := regexp.Compile(m.Host.WorldNamespaceRE); err != nil {
		bad("host.world_namespace_regex: %v", err)
	}
	if !absClean(m.Kubectl) {
		bad("kubectl must be an absolute clean path")
	}
	if !absClean(m.CampaignDir) {
		bad("campaign_dir must be an absolute clean path")
	}
	b := m.Budgets
	if b.CaseMaxSeconds <= 0 || b.CaseInterruptGraceSeconds <= 0 || b.NotAfter.IsZero() || b.SpendCeilingUSD <= 0 || b.HourlyCostUSD <= 0 {
		bad("budgets: case_max_seconds, case_interrupt_grace_seconds, not_after, spend_ceiling_usd and hourly_cost_usd are required")
	}
	// R5-F7: the supervisor's between-case floor is never below the pilot
	// authority's live floor.
	if b.LiveDiskFloorGiB < MinLiveDiskFloorGiB {
		bad("budgets.live_disk_floor_gib %.1f is below the pilot authority's live floor %.0f GiB", b.LiveDiskFloorGiB, MinLiveDiskFloorGiB)
	}
	r := m.Recovery
	allowed := map[string]bool{ActionWait: true, ActionDestroy: true}
	for _, a := range r.Allowlist {
		if !allowed[a] {
			bad("recovery.allowlist: %q is not a supervisor action", a)
		}
	}
	if r.WaitSeconds <= 0 || r.PollSeconds <= 0 || r.PollSeconds > r.WaitSeconds || r.MaxDestroyAttempts < 0 || r.MaxDestroyAttempts > 2 {
		bad("recovery: wait_seconds > 0, 0 < poll_seconds <= wait_seconds, 0 <= max_destroy_attempts <= 2")
	}
	g := m.GlobalStop
	if g.MaxAborts != 0 || g.MaxConsecutiveEngineeringFailures < 1 || g.MaxConsecutiveAdmissionRefusals < 1 {
		bad("global_stop: max_aborts must be 0 (an ABORT halts the campaign); the consecutive-failure bounds must be >= 1")
	}
	if m.Custody.UploadPrefix == "" || m.Custody.EvaluatorPrivatePrefix == "" || strings.HasPrefix(m.Custody.EvaluatorPrivatePrefix, m.Custody.UploadPrefix) ||
		strings.HasPrefix(m.Custody.UploadPrefix, m.Custody.EvaluatorPrivatePrefix) || (m.LocalResearch == nil && m.Custody.TimeoutSeconds <= 0) {
		bad("custody: disjoint training/evaluator prefixes (and, for custody commands, a timeout) are required")
	}
	if l := m.LocalResearch; l != nil {
		if err := d9live.ValidateLocalResearch(*l); err != nil {
			bad("%v", err)
		}
		if m.Custody.Uploader.Principal != "" || m.Custody.Reader.Principal != "" || m.Custody.Uploader.Binary != (d9live.FileRef{}) ||
			m.Custody.Reader.Binary != (d9live.FileRef{}) || len(m.Custody.Uploader.Args) > 0 || len(m.Custody.Reader.Args) > 0 {
			bad("local_research replaces the custody commands: custody.uploader and custody.reader must be empty")
		}
	} else if m.Custody.Uploader.Principal == "" || m.Custody.Uploader.Principal == m.Custody.Reader.Principal ||
		strings.HasPrefix(m.Custody.Uploader.Principal, productionrun.LocalPrincipalPrefix) || strings.HasPrefix(m.Custody.Reader.Principal, productionrun.LocalPrincipalPrefix) {
		bad("custody: distinct, non-local-research uploader and reader principals are required")
	}
	if strings.TrimSpace(m.Operator) == "" {
		bad("no operator")
	}
	a := m.Approval
	if strings.TrimSpace(a.ApprovedBy) == "" || !a.ApproverIsHuman || a.ApprovedAt.IsZero() || a.FirstLiveCheckpoint == nil || a.Amendment == nil {
		bad("approval: a named human approver, the time, the first-live checkpoint record and the progression amendment are required")
	}
	if len(m.Cases) == 0 {
		bad("no cases")
	}
	seen, roots := map[string]bool{}, map[string]bool{}
	for _, c := range m.Cases {
		if !caseIDRE.MatchString(c.CaseID) || seen[c.CaseID] {
			bad("case id %q is malformed or repeated", c.CaseID)
		}
		seen[c.CaseID] = true
		if c.Kind != KindGateAOnly && c.Kind != KindPilot {
			bad("case %s kind %q", c.CaseID, c.Kind)
		}
		if !absClean(c.Root) || roots[c.Root] || strings.HasPrefix(c.Root, m.CampaignDir+"/") || c.Root == m.CampaignDir {
			bad("case %s root %q must be absolute, unique and outside the campaign dir", c.CaseID, c.Root)
		}
		roots[c.Root] = true
		for n, f := range map[string]d9live.FileRef{"config": c.Config, "authorization": c.Authorization} {
			if !absClean(f.Path) || len(f.SHA256) != 64 {
				bad("case %s %s must be a pinned absolute path", c.CaseID, n)
			}
		}
		if strings.TrimSpace(c.AuthorizedBy) == "" || c.Family == "" || c.WorldGroup == "" {
			bad("case %s needs family, world group and the authorizing human", c.CaseID)
		}
	}
	if len(why) > 0 {
		sort.Strings(why)

		return fmt.Errorf("%w: %s", ErrManifest, strings.Join(why, "; "))
	}

	return nil
}

// Deadline is the campaign's effective end: the earlier of not_after and
// the spend ceiling's wall-clock proxy from the campaign start.
func (m Manifest) Deadline(start time.Time) time.Time {
	end := m.Budgets.NotAfter
	spend := start.Add(time.Duration(m.Budgets.SpendCeilingUSD / m.Budgets.HourlyCostUSD * float64(time.Hour)))
	if spend.Before(end) {
		end = spend
	}

	return end
}
