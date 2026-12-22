package lifecycle

import (
	"fmt"
	"path/filepath"
	"strings"

	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
)

// SaveModelAndRunsIn keeps the pin's Model and Runs in values on disk. A /new pins again
// later from the daemon, which cannot see the model or walk this process tree. A file that
// cannot be written only makes that pin say unknown, so it comes back as a note, not an error.
func SaveModelAndRunsIn(n int, d string, ident harnessrt.Identity, model string) (shown, where string, notes []string) {
	shown = ResolveModel(d, model, ident)
	if err := statedir.WriteFile(filepath.Join(d, "model"), shown+"\n"); err != nil {
		notes = append(notes, fmt.Sprintf("session #%d: model not saved: %v\n", n, err))
	}
	// The pane is on disk by now, but the app file is written only after the group exists, and
	// only for a workspace session. So the start asks the app itself; a start outside an app
	// keeps what the pane says.
	where = launcher.RunsIn(d)
	if app, ok := harnessrt.DetectNativeApp(ident.Name); ok {
		if name, known := launcher.NativeAppNames[app.BundleID]; known {
			where = name
		}
	}
	if err := statedir.WriteFile(filepath.Join(d, "runs-in"), where+"\n"); err != nil {
		notes = append(notes, fmt.Sprintf("session #%d: runs-in not saved: %v\n", n, err))
	}
	return shown, where, notes
}

// ResolveModel picks the model text session folder d keeps: the flag, else the model the OpenCode
// session runs on, else unknown. An agent can be wrong about its own effort, so the effort in the
// flag gives way to the one its harness has on record, or to none. A model or an effort that
// cannot be read never stops a start.
func ResolveModel(d, flag string, ident harnessrt.Identity) string {
	if flag != "" {
		codexHome := strings.TrimSpace(statedir.SessionFile(d, "codex-home"))
		return harnesskit.WithEffort(flag, harnesskit.RunningEffort(ident.Name, ident.ID, codexHome))
	}
	if ident.Name == "OpenCode" && ident.ID != "" {
		if model, err := harnesskit.OpenCodeModelFor(ident.ID); err == nil && model != "" {
			return model
		}
	}
	return "unknown"
}
