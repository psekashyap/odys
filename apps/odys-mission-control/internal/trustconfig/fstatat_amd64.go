//go:build linux

package trustconfig

import "syscall"

const sysFstatat = syscall.SYS_NEWFSTATAT
