package d9live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// ObserveKubeSystemUID reads the cluster's kube-system namespace UID with
// an explicit context (one read-only kubectl get).
func ObserveKubeSystemUID(ctx context.Context, kubectlPath, kubeContext string) (string, error) {
	res, err := kubectl.ExecRunner{Binary: kubectlPath, ContextName: kubeContext, RequireExplicitContext: true}.
		Run(ctx, "get", "ns", "kube-system", "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(res.Stdout)), nil
}

// LastGateAStage returns the slot, evidence directory and binding of the
// root's last GATE_A_STARTED record (read from the verified ledger).
func LastGateAStage(root string) (int64, string, slotgatea.Binding, error) {
	seq, r, err := lastGateAStarted(root)

	return seq, r.EvidenceDir, r.Binding, err
}

func lastGateAStarted(root string) (int64, productionrun.GateAStartedRecord, error) {
	_, l, err := productionrun.Status(root, productionrun.ModeLive)
	if err != nil {
		return 0, productionrun.GateAStartedRecord{}, err
	}
	var seq int64
	var last productionrun.GateAStartedRecord
	for _, e := range l.Entries() {
		if e.Kind != productionrun.KindGateAStarted {
			continue
		}
		var r productionrun.GateAStartedRecord
		if err := json.Unmarshal(e.Record, &r); err != nil {
			return 0, last, err
		}
		seq, last = e.Sequence, r
	}
	if last.EvidenceDir == "" {
		return 0, last, errors.New("the ledger records no Gate-A stage")
	}

	return seq, last, nil
}

// ValidateFirstGateStage is first-live runbook step 8 (R1-F12): the dq_v4
// validator (re-measured: unchanged since Build) on the sealed Gate-A stage, its report written outside
// the stage under root/validation. The report's path and sha256 are what a
// later pilot run configuration names as dq.first_stage_validation.
// The expected actuator is the ledgered binding's (R3-F7), never a file the
// stage process wrote.
func (b *Built) ValidateFirstGateStage(ctx context.Context, run externaldq.ProcessRunner, seq int64, stageDir, actuator string) (GateValidation, error) {
	pin, err := os.ReadFile(SealPinPath(stageDir))
	if err != nil {
		return GateValidation{}, fmt.Errorf("the Gate-A stage %s was not sealed: %v", stageDir, err)
	}
	if err := verifyDQTools(b.DQ, b.Config.DQ.ToolDir); err != nil {
		return GateValidation{}, err
	}
	out := filepath.Join(b.Config.Root, "validation", production.ProductionID(seq)+"-gate-a-dq-v4.json")
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return GateValidation{}, err
	}
	if actuator == "" || strings.TrimSpace(string(pin)) == "" {
		return GateValidation{}, errors.New("the Gate-A stage names no actuator or seal pin")
	}
	x := externaldq.Expectation{SourceRevision: b.Config.Runtime.GeneratorSHA, GateSHA256: b.Report.Binaries.ArenaGateSHA256,
		ImageDigest: b.Config.Runtime.ArenaImageDigest, ClusterUID: b.Config.Environment.ClusterUID}
	argv := GateValidationArgv(b.Config.DQ.Python, b.DQ, b.Config.DQ.ToolDir, stageDir, SealPinPath(stageDir), actuator, out, x)

	return ValidateGateStage(ctx, run, argv, out)
}
