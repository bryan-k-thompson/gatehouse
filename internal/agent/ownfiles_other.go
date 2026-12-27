//go:build !linux

package agent

// OwnFiles is only needed where there is a fence.
func OwnFiles(string) error { return nil }
