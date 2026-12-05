package providers

// DataStatedLive is the data state a live record STATES (the live observer's
// odys-live-v1 records, brainplane/liveobs.go, the governed operations of
// odys.live-operation.v1, odysrec/liveops.go, and the evaluator's scorecards,
// evalplane/scorecards.go). It is input only: those loaders compare a record's
// stated data_state with it, and a record that states anything else is
// refused. This server cannot verify that anything ran live, so an accepted
// record is served LIVE_NOT_VERIFIED at most, never in this state.
// TestLiveStateOnlyFromLiveProducers allows this one declaration and no other use than those
// comparisons.
const DataStatedLive = "LIVE"
