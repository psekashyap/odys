//go:build !linux

package main

// oNoatime is Linux only; elsewhere mount the handoff directory noatime.
const oNoatime = 0
