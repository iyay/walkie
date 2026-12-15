package harnessrt

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// SessionGroupIcon is one session group the sweep may paint: its folder, number and group.
type SessionGroupIcon struct {
	N     int
	Dir   string
	Group string
}

// PaintableSessions lists the sessions whose group walkie made and still owns. A dispatcher's
// group is the Announcement, which walkie never made. A parked or left group is no longer in
// state/groups, so its dim W stays.
func PaintableSessions(dir string) []SessionGroupIcon {
	set, _, err := clienv.GroupsIn(dir)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, "sessions"))
	if err != nil {
		return nil
	}
	var out []SessionGroupIcon
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		d := statedir.SessionDir(dir, n)
		group := strings.TrimSpace(statedir.SessionFile(d, "group"))
		if group == "" || !set[group] || statedir.IsDispatcherRole(d) {
			continue
		}
		out = append(out, SessionGroupIcon{N: n, Dir: d, Group: group})
	}
	return out
}
