package workspaces

import (
	"maps"
	"slices"

	"walkie/internal/platform"
)

// ClearCommunity drops the ids of a community WhatsApp no longer has, so provisioning makes a
// new one instead of keeping a dead record.
func ClearCommunity(dir string, id string) (Workspace, error) {
	return Update(dir, id, func(cur *Workspace) { cur.ForgetCommunity() })
}

// AddWorkspaceGroup records one owned worker group on the workspace.
func AddWorkspaceGroup(dir string, id, group string) error {
	_, err := Update(dir, id, func(w *Workspace) {
		if !slices.Contains(w.Groups, group) {
			w.Groups = append(w.Groups, group)
		}
		// The time lets a later sweep tell a start that died from one still running. A group
		// recorded again keeps its first time.
		if _, ok := w.GroupsMade[group]; !ok {
			made := maps.Clone(w.GroupsMade)
			if made == nil {
				made = map[string]int64{}
			}
			made[group] = platform.LeaseNow().Unix()
			w.GroupsMade = made
		}
	})
	return err
}
