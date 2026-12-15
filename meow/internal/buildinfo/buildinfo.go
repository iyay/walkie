// Package buildinfo holds the values a release build sets with -ldflags -X. They sit in one
// small package so release/build.sh names one place, and so every other package can read them
// from its first line of code on.
package buildinfo

// Version is the walkie release, set from the build with
// -ldflags "-X walkie/internal/buildinfo.Version=...".
var Version = "dev"

// TelemetryEndpoint is set only in release builds, with
// -X walkie/internal/buildinfo.TelemetryEndpoint=<url>.
// A build without it counts, stores and sends nothing.
var TelemetryEndpoint string

// A beta release is built with these two values (see release/build.sh), so a tester can send
// feedback without any setup. A build with either one empty has no built-in feedback.
var FeedbackEndpoint, FeedbackToken string
