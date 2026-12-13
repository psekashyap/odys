// Package slotadmission is the slot admission predicate: a per-slot,
// world-bound Gate-A admission check.
//
// An earlier production slot was admitted on one pinned receipt per actuator
// (productionrun checkReceipt). This replaces that with a Gate-A stage run on
// the slot's own world and target, whose sealed evidence must be bound to
// exactly (build, revision, clean tree, kube context, cluster UID, world
// bundle, actuator, family, target, params) before the fault episode starts.
//
// The predicate is a Go port of c3_gate_qualified.py, an external script not
// part of this repository
// (sha256 9193d6ab504ee7288985101dd791f48765be7c8cbec759458ff3be7f84cb8853),
// with its frozen candidate constants replaced by the caller's Binding
// and with the world-bundle and internal-consistency checks that script
// did not make. The embedded qualification receipt is validated by the
// existing canonical validator (qualification.ValidateReceipt and
// qualification.AdmitEpisodeReceipt), so a compact
// "projection" of a receipt is never a credential.
//
// Everything here is pure: Admit reads only its arguments. The one side
// effect, running a live Gate-A stage, sits behind the Qualifier interface,
// and no live implementation exists in this package. A green unit test of
// this package is not a live Gate-A qualification.
//
// The package never imports productionrun (which imports it) and never returns
// a productionrun.Stop: verdicts carry the reserved rule IDs G01, G02, G03.
package slotadmission
