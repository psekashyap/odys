// Package crashmatrix holds the Day-5 CP7 deterministic crash/interleaving
// test matrix. It has no production code: every file except this one is a
// test.
//
// The matrix drives the already-landed Day-5 system (fault.Controller over
// the controlstate.FSStore journal, the F1-F6 and IMPLEMENTED_UNVERIFIED
// actuators over provider.Fake targets, episodestore.LocalStore finalization
// and RunEnvelope records) through three test-only models:
//
//   - a crash-consistent disk: every fsseam operation is mirrored into a
//     model that knows which directory entries and file contents are durable
//     (made so only by SyncDir and File.Sync). PowerLoss rebuilds the real
//     directory from the durable image alone.
//   - a crash plan per process: every externally visible effect (mutating
//     filesystem operation, provider Apply/Revert) is numbered; the plan kills
//     the process immediately before effect k, after which the process can
//     neither read nor change anything.
//   - a provider world whose targets can be replaced (a target process
//     restart loses every target-local mutation and key memory).
//
// A restart is always a brand-new Store, Registry, actuator set, Resolver and
// Controller (or LocalStore) over the same disk and world.
package crashmatrix
