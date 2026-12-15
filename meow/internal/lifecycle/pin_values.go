package lifecycle

import (
	"fmt"
	"path/filepath"

	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
)

// SaveModelAndRunsIn keeps the pin's Model and Runs in values on disk. A /new pins again
// later from the daemon, which cannot see the model or walk this process tree. A file that
// cannot be written only makes that pin say unknown, so it comes back as a note, not an error.
func SaveModelAndRunsIn(n int, d string, ident harnessrt.Identity, model string) (shown, where string, notes []string) {
	shown = ResolveModel(model, ident)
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

// ResolveModel picks the pin's Model value: the flag, else the model the OpenCode session runs
// on, else unknown. A model that cannot be read never stops a start.
func ResolveModel(flag string, ident harnessrt.Identity) string {
	if flag != "" {
		return flag
	}
	if ident.Name == "OpenCode" && ident.ID != "" {
		if model, err := harnesskit.OpenCodeModelFor(ident.ID); err == nil && model != "" {
			return model
		}
	}
	return "unknown"
}
