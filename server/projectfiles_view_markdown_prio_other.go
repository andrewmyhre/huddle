//go:build !linux

package server

// lowerChildPriority is a no-op off Linux; the deadline is the bound.
func lowerChildPriority() {}
