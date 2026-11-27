package qualsup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// ExecFunc runs one process; cancelling ctx interrupts it (SIGINT) and
// kills it only after grace (liveworld.RunArenaGateProcess, the sanctioned
// stack).
type ExecFunc func(ctx context.Context, binary string, args, env []string, out io.Writer, grace time.Duration) error

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ec interface{ ExitCode() int }
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}

	return -1
}

// ProcessCaseRunner runs a case as `arena-factory-production d9-gatea|d9-run`
// of the measured binary, with the case's own pinned configuration and
// authorization, as the named operator.
type ProcessCaseRunner struct {
	Binary   d9live.FileRef
	Operator string
	Grace    time.Duration
	Exec     ExecFunc
}

// Argv is the case process's argument vector.
func (r ProcessCaseRunner) Argv(c Case) []string {
	sub := "d9-run"
	if c.Kind == KindGateAOnly {
		sub = "d9-gatea"
	}

	return []string{sub, "-config", c.Config.Path, "-config-sha", c.Config.SHA256, "-authorization", c.Authorization.Path,
		"-authorization-sha", c.Authorization.SHA256, "-authorized-by", c.AuthorizedBy, "-live", "-i-am-the-operator", r.Operator}
}

// Run verifies the binary pin and runs the case once.
func (r ProcessCaseRunner) Run(ctx context.Context, c Case, log io.Writer) (int, error) {
	if err := r.Binary.Verify(); err != nil {
		return -1, err
	}
	ex := r.Exec
	if ex == nil {
		ex = liveworld.RunArenaGateProcess
	}
	err := ex(ctx, r.Binary.Path, r.Argv(c), nil, log, r.Grace)

	return exitCode(err), err
}

// HostObserver is the read-only host probe (campaignrun.HostProbe).
type HostObserver struct{ Probe *campaignrun.HostProbe }

// Observe is one observation.
func (h HostObserver) Observe(ctx context.Context) campaignrun.Observation {
	return h.Probe.Observe(ctx, "QUALIFICATION", campaignrun.FloorsPreflight, nil, true)
}

// ArenaCtlRecoverer runs the pinned `arena-ctl destroy <namespace>`.
type ArenaCtlRecoverer struct {
	ArenaCtl    d9live.FileRef
	KubeContext string
	Grace       time.Duration
	Exec        ExecFunc
}

// Destroy destroys exactly one namespace (the supervisor only passes a
// namespace its case's own stage configuration names).
func (a ArenaCtlRecoverer) Destroy(ctx context.Context, namespace string, log io.Writer) error {
	if err := a.ArenaCtl.Verify(); err != nil {
		return err
	}
	ex := a.Exec
	if ex == nil {
		ex = liveworld.RunArenaGateProcess
	}

	return ex(ctx, a.ArenaCtl.Path, []string{"destroy", namespace}, []string{"ARENA_KUBECTL_CONTEXT=" + a.KubeContext}, log, a.Grace)
}

// CommandCustodian is custody.UploadSealed over the pinned custody
// commands (the d9live uploader and the distinct reader principal).
type CommandCustodian struct {
	Up custody.Uploader
	Rd custody.Reader
}

// Upload uploads one sealed tree and reads it back.
func (c CommandCustodian) Upload(ctx context.Context, dir, sha, prefix string) custody.UploadVerdict {
	if c.Up == nil || c.Rd == nil {
		return custody.UploadVerdict{RuleID: custody.RuleReadbackFailed, Reasons: []string{"no custody uploader or reader"}}
	}

	return custody.UploadSealed(ctx, c.Up, c.Rd, dir, sha, prefix)
}

// NewLive wires the production seams from a validated manifest.
func NewLive(m Manifest, run externaldq.ProcessRunner) (*Supervisor, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	timeout := time.Duration(m.Custody.TimeoutSeconds) * time.Second
	grace := time.Duration(m.Budgets.CaseInterruptGraceSeconds) * time.Second
	s := &Supervisor{M: m,
		Runner:    ProcessCaseRunner{Binary: m.Binaries.ArenaFactoryProduction, Operator: m.Operator, Grace: grace},
		Inspector: StatusInspector{},
		Observer:  HostObserver{Probe: &campaignrun.HostProbe{Cfg: m.Host}},
		Forensics: KubeForensics{Kubectl: m.Kubectl, Context: m.Cluster.KubeContext},
		Recoverer: ArenaCtlRecoverer{ArenaCtl: m.Binaries.ArenaCtl, KubeContext: m.Cluster.KubeContext, Grace: grace},
		Custodian: CommandCustodian{Up: d9live.CommandUploader{Spec: m.Custody.Uploader, Timeout: timeout, Run: run},
			Rd: d9live.CommandReader{Spec: m.Custody.Reader, Timeout: timeout, Run: run, MaxBytes: 1 << 30}},
	}
	if l := m.LocalResearch; l != nil {
		roots := append([]string{}, m.Host.ProtectedRoots...)
		for _, c := range m.Cases {
			roots = append(roots, c.Root)
		}
		if err := d9live.CheckLocalCustody(*l, m.CampaignDir, roots); err != nil {
			return nil, fmt.Errorf("qualsup: %w", err)
		}
		s.Custodian = CommandCustodian{Up: d9live.LocalUploader{Root: l.CustodyRoot}, Rd: d9live.LocalReader{Root: l.CustodyRoot}}
	}

	return s, nil
}

// Preflight verifies every pin a campaign depends on (binaries, case
// configurations, pilot authorities and authorizations, the approval
// records), that no case that has not started yet has a root (started: the
// cases the campaign ledger records as started, whose roots exist by
// design: R5-F1), that every case's pilot authority is bound to the
// manifest's cluster, and that no two cases can re-derive one seed
// (B-AUTH-1): two cases never name the same pilot authority, and two
// authorities of one campaign (or overlapping seed domains) are allowed
// only as distinct cases of one revision-3 case partition. It runs nothing.
func Preflight(m Manifest, started map[string]bool) []string {
	var bad []string
	check := func(name string, f d9live.FileRef) {
		if err := f.Verify(); err != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", name, err))
		}
	}
	check("binaries.arena_factory_production", m.Binaries.ArenaFactoryProduction)
	check("binaries.arena_gate", m.Binaries.ArenaGate)
	check("binaries.arena_ctl", m.Binaries.ArenaCtl)
	if a := m.Approval.FirstLiveCheckpoint; a != nil {
		check("approval.first_live_checkpoint", *a)
	}
	if a := m.Approval.Amendment; a != nil {
		check("approval.amendment", *a)
	}
	var authorities []caseAuthority
	for _, c := range m.Cases {
		check(c.CaseID+".config", c.Config)
		check(c.CaseID+".authorization", c.Authorization)
		// The case's run configuration must name the case's own root.
		if raw, err := os.ReadFile(c.Config.Path); err == nil {
			var rc struct {
				Root          string                      `json:"root"`
				Pilot         d9live.FileRef              `json:"pilot_authority"`
				LocalResearch *d9live.LocalResearchConfig `json:"local_research"`
			}
			if json.Unmarshal(raw, &rc) != nil || rc.Root != c.Root {
				bad = append(bad, fmt.Sprintf("%s: the run configuration's root %q is not the case root %q", c.CaseID, rc.Root, c.Root))
			}
			// C11: one mode per campaign; a case never runs canonical inside a
			// local-research campaign or the reverse.
			if (rc.LocalResearch == nil) != (m.LocalResearch == nil) || (rc.LocalResearch != nil && *rc.LocalResearch != *m.LocalResearch) {
				bad = append(bad, fmt.Sprintf("%s: the run configuration's local_research block is not the manifest's", c.CaseID))
			}
			ca := caseAuthority{caseID: c.CaseID, root: c.Root, sha: rc.Pilot.SHA256}
			if p, err := loadCaseAuthority(rc.Pilot); err != nil {
				bad = append(bad, fmt.Sprintf("%s: pilot_authority: %v", c.CaseID, err))
			} else {
				coh := p.Authority.Cohort
				if coh.KubeSystemUID != m.Cluster.ClusterUID || coh.KubeContext != m.Cluster.KubeContext {
					bad = append(bad, fmt.Sprintf("%s: pilot_authority: cohort %s/%s is not the campaign cluster %s/%s", c.CaseID, coh.KubeContext, coh.KubeSystemUID,
						m.Cluster.KubeContext, m.Cluster.ClusterUID))
				}
				ca.a = &p.Authority
			}
			authorities = append(authorities, ca)
		}
		if _, err := os.Lstat(c.Root); err == nil && !started[c.CaseID] {
			bad = append(bad, fmt.Sprintf("%s: case root %s already exists before the case", c.CaseID, c.Root))
		}
	}

	return append(bad, sharedAuthorities(authorities)...)
}

// caseAuthority is one case's pilot authority pin and, when it verified
// and decoded, the authority.
type caseAuthority struct {
	caseID, root, sha string
	a                 *production.PilotAuthority
}

// loadCaseAuthority verifies a case's pilot authority pin and decodes it
// (production.DecodePilot: every authority invariant).
func loadCaseAuthority(ref d9live.FileRef) (production.PilotSealed, error) {
	if err := ref.Verify(); err != nil {
		return production.PilotSealed{}, err
	}
	raw, err := os.ReadFile(ref.Path)
	if err != nil {
		return production.PilotSealed{}, err
	}
	if s := sha256.Sum256(raw); hex.EncodeToString(s[:]) != ref.SHA256 {
		return production.PilotSealed{}, fmt.Errorf("%s changed after its pin was verified", ref.Path)
	}

	return production.DecodePilot(raw, production.EmbeddedNovelty)
}

// sharedAuthorities is the B-AUTH-1 rule over every pair of cases: one
// pilot authority re-derives the same seeds in every root, and so do two
// authorities of one campaign unless they are distinct cases of one
// revision-3 case partition (same seed domain and case count, distinct
// case index and id, distinct roots), whose seeds lie in disjoint
// sub-domains. Everything else is refused.
func sharedAuthorities(cs []caseAuthority) []string {
	var bad []string
	for i := range cs {
		for j := i + 1; j < len(cs); j++ {
			x, y := cs[i], cs[j]
			if x.sha == y.sha {
				bad = append(bad, fmt.Sprintf("B-AUTH-1: %s and %s name the same pilot authority %s (one sealed authority re-derives the same seeds in every root)", x.caseID, y.caseID, x.sha))

				continue
			}
			if x.a == nil || y.a == nil {
				continue // refused above: its authority did not verify or decode
			}
			if why := partitionConflict(x, y); why != "" {
				bad = append(bad, fmt.Sprintf("B-AUTH-1: %s and %s: %s", x.caseID, y.caseID, why))
			}
		}
	}

	return bad
}

func partitionConflict(x, y caseAuthority) string {
	a, b := x.a, y.a
	da, db := a.SeedDomain, b.SeedDomain
	overlap := da.Start < db.Start+db.Size && db.Start < da.Start+da.Size
	if a.CampaignID != b.CampaignID && !overlap {
		return ""
	}
	pa, pb := a.CasePartition, b.CasePartition
	rev3 := production.PilotAuthorityRevisionCasePartitioned
	// C14-COMPOUND: revision 4 keeps the revision-3 case partition and seed
	// rule (one selector), so a revision-3 first stage and a revision-4
	// compound case are disjoint exactly as two revision-3 cases are.
	cased := func(r int) bool { return r == rev3 || r == production.PilotAuthorityRevisionCompound }
	switch {
	case !cased(a.AuthorityRevision) || !cased(b.AuthorityRevision) || pa == nil || pb == nil:
		return fmt.Sprintf("authorities of campaign %s (revisions %d and %d) are not both revision-%d case partitioned: they re-derive the same seeds in every root",
			a.CampaignID, a.AuthorityRevision, b.AuthorityRevision, rev3)
	case da.Start != db.Start || da.Size != db.Size:
		return fmt.Sprintf("case partitions of different seed domains [%d,+%d) and [%d,+%d) may overlap", da.Start, da.Size, db.Start, db.Size)
	case pa.CaseCount != pb.CaseCount:
		return fmt.Sprintf("case counts %d and %d differ (sub-domains may overlap)", pa.CaseCount, pb.CaseCount)
	case pa.CaseIndex == pb.CaseIndex:
		return fmt.Sprintf("both are case index %d of %d (the same sub-domain)", pa.CaseIndex, pa.CaseCount)
	case pa.CaseID == pb.CaseID:
		return fmt.Sprintf("both are case %q", pa.CaseID)
	case x.root == y.root:
		return fmt.Sprintf("both run in root %s", x.root)
	}

	return ""
}
