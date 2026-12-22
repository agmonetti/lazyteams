//go:build !windows

package ui

// shiftHeld is only needed on Windows; elsewhere the terminal reports it.
func shiftHeld() bool { return false }
