//go:build darwin

package platform

// NativeHelperName is the packaged Speech helper this release ships. It is built from
// meow/helpers/walkie-transcribe.swift when the release is made, never on the user's machine.
func NativeHelperName() string { return "walkie-transcribe" }
