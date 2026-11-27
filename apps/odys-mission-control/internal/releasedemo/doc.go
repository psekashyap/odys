// Package releasedemo holds the end-to-end demonstration of the offline
// release workflow with disposable TEST authority. It has no production
// code: its only test builds cmd/odys-release and drives it as an operator
// would, then verifies the result under the TEST policy, which exists only
// in tagged test builds. Nothing here is production authority.
package releasedemo
