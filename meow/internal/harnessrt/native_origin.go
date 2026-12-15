package harnessrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// RegisterNativeOrigin records app as this workspace's app for harness, with session n as the
// session that runs in it. An existing record for another app is only replaced when replace says
// the user asked for it; otherwise it stays, and note says how to switch. Session n always keeps
// its own snapshot of the app it started in, so a later switch never moves it.
func RegisterNativeOrigin(state, wsID, harness string, app NativeApp, n int, harnessID string, replace bool) (NativeRegistration, string, error) {
	if err := CheckNativeNames(wsID, harness); err != nil {
		return NativeRegistration{}, "", err
	}
	path := NativeRegistrationPath(state, wsID, harness)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return NativeRegistration{}, "", err
	}
	unlock, err := statedir.LockPathCtx(context.Background(), path+".lock", "the native app record")
	if err != nil {
		return NativeRegistration{}, "", err
	}
	defer unlock()
	// The first app a session started in is its own, and no later start moves it.
	if _, err := SessionNativeApp(statedir.SessionDir(state, n)); errors.Is(err, os.ErrNotExist) {
		if err := SaveSessionNativeApp(statedir.SessionDir(state, n), app); err != nil {
			return NativeRegistration{}, "", err
		}
	}
	cur, err := LoadNativeRegistration(state, wsID, harness)
	switch {
	case err == nil && cur.App != app && !replace:
		note := fmt.Sprintf("workspace %s keeps %s for %s; run walkie start --replace-app from %s to use it instead", wsID, cur.App.Path, harness, app.Path)
		return cur, note, nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		// A broken record is never written over on a guess.
		return NativeRegistration{}, "", err
	}
	st, statErr := os.Stat(app.Path)
	reg := NativeRegistration{
		Workspace: wsID, Harness: harness, App: app, Session: n, HarnessID: harnessID,
		Installed: statErr == nil && st.IsDir(), Registered: time.Now().UTC(),
	}
	// A newer source in the same app keeps what that app already proved.
	if err == nil && cur.App == app {
		reg.Ready = cur.Ready
	}
	data, err := json.Marshal(reg)
	if err != nil {
		return NativeRegistration{}, "", err
	}
	return reg, "", ownership.WriteBinding(path, string(data)+"\n")
}

func SaveSessionNativeApp(d string, app NativeApp) error {
	data, err := json.Marshal(app)
	if err != nil {
		return err
	}
	return ownership.WriteBinding(filepath.Join(d, "native-app"), string(data)+"\n")
}

// NoteNativeOrigin registers the app a start runs inside, for a session in a workspace. A start
// outside an app changes nothing, and a record that fails only prints a warning: the session
// works without it.
func NoteNativeOrigin(c *clienv.Env, n int, ident Identity, replace bool) {
	d := c.SessionDir(n)
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if wsID == "" || ident.ID == "" {
		return
	}
	app, ok := DetectNativeApp(ident.Name)
	if !ok {
		return
	}
	_, note, err := RegisterNativeOrigin(c.Dir, wsID, ident.Name, app, n, ident.ID, replace)
	if err != nil {
		fmt.Fprintf(c.Err, "warning: session #%d: cannot record this %s app: %v\n", n, ident.Name, err)
		return
	}
	if note != "" {
		fmt.Fprintln(c.Err, note)
	}
}

// ParseNativeClaim reads <group>/<token>, refusing any other shape.
func ParseNativeClaim(claim string) (string, string, error) {
	group, launch, ok := strings.Cut(claim, "/")
	if !ok || !whatsapp.GroupIDPattern.MatchString(group) || !workspaces.LaunchTokenShape.MatchString(launch) {
		return "", "", errors.New("--launch needs <group>/<token> from the launch item")
	}
	return group, launch, nil
}
