//go:build linux

package platform

// NativeHelperName is empty on purpose: Linux never runs Apple tooling, so a machine without
// an explicitly configured transcriber says it cannot read a voice note.
func NativeHelperName() string { return "" }
