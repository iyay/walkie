package harnessrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"walkie/internal/harnesskit"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// nativeHarnessKey is the short word a registration file is named with.
var nativeHarnessKey = map[string]string{"Codex": "codex", "Claude Code": "claude"}

// NativeApp is one installed app: its bundle id and the bundle folder it runs from.
type NativeApp struct {
	BundleID string `json:"bundle_id"`
	Path     string `json:"path"`
}

// NativeRegistration is the app a workspace uses for one harness, and the session that started
// in it. Installed says the bundle was found; Ready says a launch there was proved to work, which
// mocked tests alone never set.
type NativeRegistration struct {
	Workspace  string    `json:"workspace"`
	Harness    string    `json:"harness"`
	App        NativeApp `json:"app"`
	Session    int       `json:"session"`
	HarnessID  string    `json:"harness_id"`
	Installed  bool      `json:"installed"`
	Ready      bool      `json:"ready"`
	Registered time.Time `json:"registered"`
}

// AppBundleID reads the bundle id of an app folder. A var, so a test never runs plutil.
var AppBundleID = func(bundle string) (string, error) {
	out, err := exec.Command("plutil", "-extract", "CFBundleIdentifier", "raw", "-o", "-", filepath.Join(bundle, "Contents", "Info.plist")).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// appFolders are the only places an app may come from. An app copied anywhere else could carry
// any bundle id, so it proves nothing.
func appFolders() []string {
	folders := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil {
		folders = append(folders, filepath.Join(home, "Applications"))
	}
	return folders
}

// bundleOf is the app folder an executable runs from, when it sits right inside one of the app
// folders, like /Applications/ChatGPT.app/Contents/MacOS/ChatGPT.
func bundleOf(exe string) (string, bool) {
	i := strings.Index(exe, ".app/Contents/")
	if i < 0 {
		return "", false
	}
	bundle := exe[:i+len(".app")]
	for _, folder := range appFolders() {
		if filepath.Dir(bundle) == folder {
			return bundle, true
		}
	}
	return "", false
}

// DetectNativeApp walks up this process's parents to the app the harness runs inside. Only an
// app in an app folder whose own bundle id is the harness's app counts. The environment is never
// read: an app sets variables its children can copy anywhere.
func DetectNativeApp(harness string) (NativeApp, bool) {
	want, ok := harnesskit.NativeAppIDs[harness]
	if !ok {
		return NativeApp{}, false
	}
	tree := ownership.Tree()
	seen := map[int]bool{}
	for pid, depth := os.Getpid(), 0; depth < 64 && pid > 1 && !seen[pid]; depth++ {
		seen[pid] = true
		ppid, command, ok := tree.Look(pid)
		if !ok {
			break
		}
		if bundle, ok := bundleOf(command); ok {
			id, err := AppBundleID(bundle)
			if err == nil && id == want {
				return NativeApp{BundleID: id, Path: bundle}, true
			}
		}
		pid = ppid
	}
	return NativeApp{}, false
}

// NativeRegistrationPath is the file one workspace keeps for one harness's app.
func NativeRegistrationPath(state, wsID, harness string) string {
	return filepath.Join(state, "native", wsID+"."+nativeHarnessKey[harness]+".json")
}

// CheckNativeNames refuses a workspace or harness that could name a path outside the folder.
func CheckNativeNames(wsID, harness string) error {
	if !workspaces.IDPattern.MatchString(wsID) {
		return fmt.Errorf("bad workspace id %q", wsID)
	}
	if _, ok := nativeHarnessKey[harness]; !ok {
		return fmt.Errorf("walkie has no native app for %q", harness)
	}
	return nil
}

// LoadNativeRegistration reads one workspace's app for one harness. A file that cannot be read is
// an error, so a broken record never selects an app.
func LoadNativeRegistration(state, wsID, harness string) (NativeRegistration, error) {
	if err := CheckNativeNames(wsID, harness); err != nil {
		return NativeRegistration{}, err
	}
	data, err := os.ReadFile(NativeRegistrationPath(state, wsID, harness))
	if err != nil {
		return NativeRegistration{}, err
	}
	var reg NativeRegistration
	if err := json.Unmarshal(data, &reg); err != nil || reg.Workspace != wsID || reg.Harness != harness {
		return NativeRegistration{}, fmt.Errorf("%s is not readable", NativeRegistrationPath(state, wsID, harness))
	}
	return reg, nil
}

// SessionNativeApp is the app session d started in, from its own snapshot.
func SessionNativeApp(d string) (NativeApp, error) {
	data, err := os.ReadFile(filepath.Join(d, "native-app"))
	if err != nil {
		return NativeApp{}, err
	}
	var app NativeApp
	if err := json.Unmarshal(data, &app); err != nil {
		return NativeApp{}, fmt.Errorf("%s is not readable", filepath.Join(d, "native-app"))
	}
	return app, nil
}

// MarkNativeReady records that a child really bound in this workspace's app for harness, the
// one proof that the app's launch works end to end.
func MarkNativeReady(state, wsID, harness string) error {
	path := NativeRegistrationPath(state, wsID, harness)
	unlock, err := statedir.LockPathCtx(context.Background(), path+".lock", "the native app record")
	if err != nil {
		return err
	}
	defer unlock()
	reg, err := LoadNativeRegistration(state, wsID, harness)
	if err != nil || reg.Ready {
		return err
	}
	reg.Ready = true
	data, err := json.Marshal(reg)
	if err != nil {
		return err
	}
	return ownership.WriteBinding(path, string(data)+"\n")
}

// KindLaunch marks the item that asks a native source session to start the group's child. It is
// neither the user nor a peer, so its text grants nothing by itself.
const KindLaunch = "LAUNCH"

// NativeLaunch is what a claim records about its native launch.
type NativeLaunch struct {
	Harness  string    `json:"harness"`
	App      NativeApp `json:"app"`
	Source   int       `json:"source"`
	SourceID string    `json:"source_id"`
	Stage    string    `json:"stage"`
	// Evidence is what the app proved it made, like a thread id, kept so a retry never makes a
	// second conversation on a guess.
	Evidence string `json:"evidence,omitempty"`
}

// CodexBootstrapTimeout bounds the whole app-server talk, first turn included.
var CodexBootstrapTimeout = 2 * time.Minute

// SavedNativeApp is the app session d ran in, when it saved one. A snapshot that cannot be read
// is an error, so the session is never moved to a terminal on a guess.
func SavedNativeApp(d string) (NativeApp, bool, error) {
	app, err := SessionNativeApp(d)
	if errors.Is(err, os.ErrNotExist) {
		return NativeApp{}, false, nil
	}
	if err != nil {
		return NativeApp{}, false, err
	}
	if strings.TrimSpace(app.Path) == "" {
		return NativeApp{}, false, errors.New("its saved app has no path")
	}
	return app, true, nil
}
