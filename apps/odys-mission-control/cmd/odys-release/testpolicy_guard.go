//go:build odys_testpolicy

package main

// This file makes the build fail on purpose. The release tool is never
// compiled with the odys_testpolicy tag, which would link the TEST
// verification policy (internal/release/testpolicy.go) into it: the tool
// verifies with release.Production() only, exactly as the servers do.
// TestProductionBinariesExcludeTestPolicy (internal/boundary_test.go)
// proves the build fails.
var _ = serversAreNeverBuiltWithTheTestPolicyTag
