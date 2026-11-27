// Package targetedcanary reads only immutable targeted-canary authority
// inputs. Selection remains in the pure production selector; this package
// has no live-world, model, detector, DQ or episode-outcome inputs.
package targetedcanary

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

type Inputs struct {
	Authority production.TargetedCanaryAuthority
	SHA256    string
	Sealed    production.Sealed
	Params    production.SealedParametersFile
	Schedules []production.Schedule
}

type SourceAuthority struct {
	Schema               string                 `json:"schema"`
	GeneratorSHA         string                 `json:"generator_sha"`
	SourceManifestSHA256 string                 `json:"source_manifest_sha256"`
	Build                production.CanaryBuild `json:"build"`
}

func ReadPinned(ref production.ArtifactRef) ([]byte, error) {
	raw, err := os.ReadFile(ref.Path)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(raw)
	if hex.EncodeToString(h[:]) != ref.SHA256 {
		return nil, fmt.Errorf("canary: artifact hash mismatch: %s", ref.Path)
	}
	return raw, nil
}

func Load(path, pin string) (Inputs, error) {
	var in Inputs
	raw, err := ReadPinned(production.ArtifactRef{Path: path, SHA256: pin})
	if err != nil {
		return in, err
	}
	in.Authority, err = production.DecodeTargetedCanaryAuthority(raw, pin)
	if err != nil {
		return in, err
	}
	in.SHA256 = pin
	in.Sealed, err = production.Load()
	if err != nil {
		return in, err
	}
	a := in.Authority
	raw, err = ReadPinned(a.SealedParameters)
	if err != nil {
		return in, err
	}
	in.Params, err = production.DecodeSealedParameters(raw, in.Sealed)
	if err != nil {
		return in, err
	}
	for _, ref := range a.Recipes {
		raw, err := ReadPinned(ref)
		if err != nil {
			return in, err
		}
		sc, err := production.DecodeSchedule(raw, ref.SHA256)
		if err != nil {
			return in, err
		}
		in.Schedules = append(in.Schedules, sc)
	}
	if err := a.Validate(in.Sealed, in.Params, in.Schedules); err != nil {
		return in, err
	}
	refs := []production.ArtifactRef{a.SourceAuthority, a.SourceManifest, a.Build.ArenaGate, a.Build.ArenaCtl, a.Build.ArenaFactoryProduction, a.Build.ArenaFactoryCanary}
	for _, ref := range a.Receipts {
		refs = append(refs, ref)
	}
	for _, ref := range a.QualificationReceipts {
		refs = append(refs, ref)
	}
	for _, ref := range refs {
		if _, err := ReadPinned(ref); err != nil {
			return in, err
		}
	}
	raw, err = ReadPinned(a.SourceAuthority)
	if err != nil {
		return in, err
	}
	if err := ValidateSourceAuthority(raw, a); err != nil {
		return in, err
	}
	for id, canonical := range a.QualificationReceipts {
		raw, err := ReadPinned(canonical)
		if err != nil {
			return in, err
		}
		if err := ValidateReceiptProjection(raw, a.Receipts[id].SHA256); err != nil {
			return in, err
		}
	}
	return in, nil
}

// ValidateReceiptProjection preserves two raw-byte pins. The compact
// projection is Gate A's pre-existing envelope encoding; the canonical
// artifact's own hash and qualification.Store validation remain mandatory.
func ValidateReceiptProjection(canonical []byte, wantProjectionSHA string) error {
	var compact bytes.Buffer
	if err := json.Compact(&compact, canonical); err != nil {
		return err
	}
	h := sha256.Sum256(compact.Bytes())
	if hex.EncodeToString(h[:]) != wantProjectionSHA {
		return fmt.Errorf("canary: original qualification receipt does not project to the sealed Gate-A receipt")
	}
	return nil
}

func VerifyEpisodeReceiptStore(dir string, refs map[string]production.ArtifactRef) error {
	if len(refs) != 4 {
		return fmt.Errorf("canary: exactly four canonical qualification receipts required")
	}
	for id, ref := range refs {
		if _, err := ReadPinned(production.ArtifactRef{Path: filepath.Join(dir, id+".json"), SHA256: ref.SHA256}); err != nil {
			return err
		}
	}
	return nil
}

func ValidateSourceAuthority(raw []byte, a production.TargetedCanaryAuthority) error {
	var source SourceAuthority
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&source); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("canary: trailing source authority data")
	}
	if source.Schema != "d7a.targeted-canary-source-authority.v1" || source.GeneratorSHA != a.Build.GeneratorSHA || source.SourceManifestSHA256 != a.SourceManifest.SHA256 || !reflect.DeepEqual(source.Build, a.Build) {
		return fmt.Errorf("canary: source authority does not bind the executing components")
	}
	return nil
}

// VerifyConsumer deliberately keeps the Gate-A same-binary contract. A new
// canary authority cannot turn an old-build receipt into qualification of a
// different executable. Failure happens before a world is started.
func (in Inputs) VerifyConsumer(build qualification.BuildIdentity) error {
	a := in.Authority
	if build.VCSModified || build.ExecutableSHA256 != a.Build.ArenaGate.SHA256 || build.VCSRevision != a.Build.GeneratorSHA || build.GoVersion != a.Build.GoVersion {
		return fmt.Errorf("canary: executing build does not match authority")
	}
	p := in.Params.Params
	if p.ArenaGateSHA256 != build.ExecutableSHA256 || p.GeneratorSHA != build.VCSRevision {
		return fmt.Errorf("CANARY_QUALIFICATION_BUILD_MISMATCH: Gate-A executable=%s revision=%s; executing executable=%s revision=%s; same-binary qualification required", p.ArenaGateSHA256, p.GeneratorSHA, build.ExecutableSHA256, build.VCSRevision)
	}
	if len(a.QualificationReceipts) != 4 {
		return fmt.Errorf("canary: exactly four original canonical qualification receipts required")
	}
	for id, ref := range a.QualificationReceipts {
		if filepath.Base(ref.Path) != id+".json" {
			return fmt.Errorf("canary: receipt path does not name actuator %s", id)
		}
		store, err := qualification.OpenStore(filepath.Dir(ref.Path), nil)
		if err != nil {
			return err
		}
		loaded, err := store.Load(qualification.Binding{Build: build, Environment: qualification.EnvironmentIdentity{KubeContext: p.KubeContext, ClusterUID: p.ClusterUID}})
		if err != nil {
			return err
		}
		ids := loaded.QualifiedIDs()
		found := false
		for _, loadedID := range ids {
			found = found || loadedID == id
		}
		if len(loaded.Rejected) != 0 || !found {
			return fmt.Errorf("canary: current-build receipts did not revalidate: qualified=%d rejected=%v", len(ids), loaded.Rejected)
		}
	}
	return nil
}
