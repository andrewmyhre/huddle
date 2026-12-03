//go:build linux

package server

import "syscall"

// lowerChildPriority makes the render child the lowest-priority process the
// kernel will run, so a hostile file cannot starve the API of its CPU. An
// error is ignored: the deadline is the bound, niceness only helps.
func lowerChildPriority() { _ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 19) }
