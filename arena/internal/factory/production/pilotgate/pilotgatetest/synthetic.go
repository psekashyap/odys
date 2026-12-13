// Package pilotgatetest builds SYNTHETIC slot Gate-A receipt envelopes for
// tests of the D9 pilot admission (production/pilotgate, cmd/arena-gate).
//
// Every receipt is issued by the qualification package's own builders
// (actuator.Qualify over provider.Fake, then qualification.Issue) with a
// synthetic build and cluster identity, in the sealed recorded-stage layout
// slotadmission.Admit reads (ported from earlier slot Gate-A test fixtures). None of
// it is live evidence, and an admitted verdict on it is not a Gate-A
// qualification. Only tests import this package.
package pilotgatetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

const (
	synNS  = "arena-d9-synthetic"
	synRef = "target/slot-gatea"
)

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func doc(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

// Envelope returns a SYNTHETIC slot Gate-A receipt envelope that admits
// exactly got at a time shortly after issuedAt, and the canonical
// qualification receipt it embeds (what the receipt store must hold).
func Envelope(got slotadmission.Binding, issuedAt time.Time) (envelope, qualificationReceipt []byte, err error) {
	fam, ok := slotadmission.FamilyFor(got.ActuatorID)
	if !ok {
		return nil, nil, fmt.Errorf("unknown actuator %s", got.ActuatorID)
	}
	att := "gatea-" + sha([]byte(got.ActuatorID+"|"+got.Target.Service+"|"+got.WorldBundleSHA256))
	now := issuedAt.Add(-5 * time.Minute)
	clock := func() time.Time { return now }
	f := provider.NewFake(clock)
	ref := provider.Ref(synRef)
	if err := f.AddTarget(ref, fam.ProviderKind); err != nil {
		return nil, nil, err
	}
	reg := fault.NewRegistry()
	env := actuator.Env{Resolver: f, Now: clock}
	if err := actuator.RegisterAll(reg, env); err != nil {
		return nil, nil, err
	}
	qenv := actuator.QualificationEnv{Registry: reg, Resolver: f, Ref: ref, Now: clock, EpisodeID: att, Params: got.Params,
		Traffic: func(context.Context, actuator.Phase) error {
			f.Exercise(ref, 5)
			now = now.Add(time.Second)
			return nil
		}}
	rep, err := actuator.Qualify(context.Background(), got.ActuatorID, qenv)
	if err != nil || !rep.Passed {
		return nil, nil, fmt.Errorf("%s: synthetic qualification did not pass: %v", got.ActuatorID, err)
	}
	a, ok := rep.Attestation()
	if !ok {
		return nil, nil, fmt.Errorf("%s: no attestation", got.ActuatorID)
	}
	r, err := qualification.Issue(a, got.QualificationBinding(), issuedAt)
	if err != nil {
		return nil, nil, err
	}
	receipt, err := r.Canonical()
	if err != nil {
		return nil, nil, err
	}
	build := map[string]string{"ArenaGateSHA256": got.BuildSHA256, "GeneratorSHA": got.Revision, "KubeContext": got.KubeContext, "ClusterUID": got.ClusterUID}
	identity := map[string]any{"build": build, "world_bundle_sha256": got.WorldBundleSHA256, "regime": "synthetic"}
	inst := string(fault.IdempotencyKeyFor(att, got.ActuatorID))
	docs := map[string][]byte{}
	for p, v := range map[string]any{
		slotadmission.DocResult: map[string]any{"schema": "synthetic", "result": "COMPLETE",
			"guard": map[string]any{"outcome": "EXPERIMENT_EXITED", "cleanup_verified": true}, "namespace_present_after": false},
		slotadmission.DocQualSteps: map[string]any{"schema": "synthetic", "steps": []map[string]any{
			{"name": "WORLD_IDENTITY", "world_bundle_sha256": got.WorldBundleSHA256},
			{"name": "QUALIFY_RETURNED", "exit": 0},
			{"name": "RECEIPT", "sha256": sha(receipt), "result": "QUALIFIED"},
			{"name": "DONE", "exit": 0},
		}},
		slotadmission.DocAttemptBinding: map[string]any{"attempt_id": att, "actuator_instance": inst, "binding": map[string]any{
			"family": got.Family, "actuator_id": got.ActuatorID, "target_identity": identity, "namespace": synNS, "target_ref": synRef,
			"params": got.Params, "attempt_id": att, "actuator_instance": inst}},
		slotadmission.DocTarget: map[string]any{"ref": synRef, "target": map[string]any{"kind": got.Target.Kind, "namespace": synNS,
			"deployment": got.Target.Service, "slot": got.Target.Slot, "container": "arena-node"}, "identity": identity},
	} {
		if docs[p], err = doc(v); err != nil {
			return nil, nil, err
		}
	}
	docs[slotadmission.ReceiptDoc(got.ActuatorID)] = receipt
	var paths []string
	for p := range docs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "%s  ./%s\n", sha(docs[p]), p)
	}
	docs[slotadmission.DocSeal] = []byte(b.String())
	envelope, err = slotadmission.PackSlotReceipt(docs)
	if err != nil {
		return nil, nil, err
	}

	return envelope, receipt, nil
}
