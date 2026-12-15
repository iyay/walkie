package app

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// A workspace remembers, per harness, the desktop app a Walkie start ran inside, so a group made
// on the phone can ask for a new conversation in that same app. The app is read from the
// process tree and the app's own bundle, never from a name or a path someone typed.

// nativeAppFor is the app a launch for harness in this workspace may use, with its source session
// proved to run that same conversation now. owner says whether a session's harness runs.
func nativeAppFor(state, wsID, harness string, owner func(n int) harnessrt.OwnerLive) (harnessrt.NativeRegistration, error) {
	reg, err := harnessrt.LoadNativeRegistration(state, wsID, harness)
	if errors.Is(err, os.ErrNotExist) {
		return harnessrt.NativeRegistration{}, fmt.Errorf("workspace %s has no %s app yet; start walkie once inside that app", wsID, harness)
	}
	if err != nil {
		return harnessrt.NativeRegistration{}, err
	}
	d := statedir.SessionDir(state, reg.Session)
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != harness || strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != reg.HarnessID ||
		strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != wsID {
		return harnessrt.NativeRegistration{}, fmt.Errorf("session #%d no longer runs the registered %s conversation; start walkie inside the app again", reg.Session, harness)
	}
	switch owner(reg.Session) {
	case harnessrt.OwnerGone:
		return harnessrt.NativeRegistration{}, fmt.Errorf("session #%d, the %s app's source, is not running", reg.Session, harness)
	case harnessrt.OwnerUnknown:
		return harnessrt.NativeRegistration{}, fmt.Errorf("walkie cannot tell whether session #%d, the %s app's source, still runs", reg.Session, harness)
	}
	return reg, nil
}
