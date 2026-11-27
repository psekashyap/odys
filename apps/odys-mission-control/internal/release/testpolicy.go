//go:build odys_testpolicy

package release

// TestOnlyPolicy is the TEST-environment policy for tests in other packages
// (the deployment-configuration verifier). It is compiled only with the
// odys_testpolicy build tag, which only the gate's dedicated `go test`
// step passes: no program (server, exporter, tool) is ever built with it,
// so it does not exist at run time. TestNoRuntimeBypass enforces both.
func TestOnlyPolicy() Policy { return Policy{environment: EnvTest} }
