package release

// PolicyForTests is the TEST-environment policy. It exists only in this
// package's test binary (export_test.go is never compiled into a program),
// so no server can construct it: Production is the only policy available
// at run time.
var PolicyForTests = Policy{environment: EnvTest}
