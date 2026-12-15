package chatgroups

import (
	"os"
	"path/filepath"
	"strings"

	"go.mau.fi/whatsmeow/types/events"

	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// GroupLeftOrDeleted says whether a group change means this account is no longer in the group:
// the group was deleted, or the linked account itself left or was removed.
func GroupLeftOrDeleted(v *events.GroupInfo, user, lid string) bool {
	if v.Delete != nil {
		return true
	}
	for _, j := range v.Leave {
		id := j.ToNonAD().String()
		if id != "" && (id == user || id == lid) {
			return true
		}
	}
	return false
}

// GoneScan is every group id the saved state names, read before anything is dropped.
type GoneScan struct {
	Records  []workspaces.Workspace
	Sessions map[int]string // session number to its group
	Parked   []workspaces.ParkedGroup
}

func (g GoneScan) Named() []string {
	var out []string
	for _, w := range g.Records {
		out = append(out, w.Community, w.Announcement)
		out = append(out, w.Groups...)
	}
	for _, group := range g.Sessions {
		out = append(out, group)
	}
	for _, p := range g.Parked {
		out = append(out, p.ID)
	}
	return out
}

// ReadGoneScan reads the records, the session groups and the parked list. Any record or list
// that cannot be read is an error, since a drop must know everything it could touch.
func ReadGoneScan(state string) (GoneScan, error) {
	scan := GoneScan{Sessions: map[int]string{}}
	files, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if err != nil && !os.IsNotExist(err) {
		return scan, err
	}
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok {
			continue
		}
		w, err := workspaces.LoadIn(state, id)
		if err != nil {
			return scan, err
		}
		scan.Records = append(scan.Records, w)
	}
	dirs, _ := os.ReadDir(filepath.Join(state, "sessions"))
	for _, d := range dirs {
		n, ok := statedir.ParseSession(d.Name())
		if !ok || !d.IsDir() {
			continue
		}
		if group := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), "group")); group != "" {
			scan.Sessions[n] = group
		}
	}
	if scan.Parked, err = parking.LoadParked(state); err != nil {
		return scan, err
	}
	return scan, nil
}
