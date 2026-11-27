//go:build linux

package main

import "syscall"

// oNoatime keeps the handoff reads from updating access times: the executor
// reads only when a fault's effect was established, so an atime change
// would tell a same-user ODYS process when that happened (rule I).
const oNoatime = syscall.O_NOATIME
