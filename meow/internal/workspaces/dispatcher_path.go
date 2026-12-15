package workspaces

import "path/filepath"

// DispatcherPath is where the wizard saves its dispatcher answer, beside the layout file. A
// start reads it to decide whether it makes a workspace.
func DispatcherPath(dir string) string { return filepath.Join(dir, "dispatcher") }
