package wsops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"walkie/internal/releases"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// mergeReason names the backup folder this migration writes.
const mergeReason = "merge"

// mergeEntry is one saved record with what the merge needs to rank it.
type mergeEntry struct {
	W        workspaces.Workspace
	Key      string // the id a start gives this folder today
	root     string // the folder as the disk spells it
	made     time.Time
	sessions bool
}

// MergeWorkspaces moves every record to the id a start gives its folder today, so a record an
// older build saved under another spelling of the folder is found again. Records that land on
// one id become one: the one whose community is still joined wins, else the one with sessions,
// else the newest. A joined list that is not trusted skips the community rule only. Every file
// it changes or removes is backed up first. A second run finds nothing to do.
func MergeWorkspaces(state string, joined map[string]string) {
	bound := SessionsByWorkspace(state)
	entries, err := ReadMergeEntries(state, bound)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: workspace merge skipped:", err)
		return
	}
	var named []string
	groups := map[string][]mergeEntry{}
	for _, e := range entries {
		named = append(named, e.W.Community, e.W.Announcement)
		named = append(named, e.W.Groups...)
		groups[e.Key] = append(groups[e.Key], e)
	}
	trusted, why := whatsapp.JoinedListTrusted(joined, nil, named)
	keys := make([]string, 0, len(groups))
	ranks := false
	for key, group := range groups {
		keys = append(keys, key)
		ranks = ranks || len(group) > 1
	}
	// The community rule only matters where two records compete, so only then is its skip told.
	if !trusted && ranks {
		fmt.Fprintln(os.Stderr, "walkie: workspace merge skips the joined-community rule:", why)
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := groups[key]
		if len(group) == 1 && group[0].W.ID == key {
			continue
		}
		if err := mergeGroup(state, key, group, trusted, joined, bound); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: workspace merge into %s failed: %v\n", key, err)
		}
	}
}

// ReadMergeEntries reads every record. One that cannot be read stops the whole merge, since it
// may be a copy of a folder the merge would then miss. A record whose folder is gone keeps its
// id: the folder cannot say which id it has today.
func ReadMergeEntries(state string, bound map[string][]string) ([]mergeEntry, error) {
	files, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []mergeEntry
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok {
			continue
		}
		w, err := workspaces.LoadIn(state, id)
		if err != nil {
			return nil, err
		}
		info, err := f.Info()
		if err != nil {
			return nil, err
		}
		now, err := workspaces.For(w.Root)
		if err != nil {
			fmt.Fprintf(os.Stderr, "walkie: workspace merge leaves %s as it is: %v\n", id, err)
			continue
		}
		// A Git folder that reads as a plain one means git failed to answer, not that the folder
		// changed. Moving the record then would lose it once git works again.
		if now.Kind != w.Kind {
			fmt.Fprintf(os.Stderr, "walkie: workspace merge leaves %s as it is: it was saved as %q and now reads as %q\n", id, w.Kind, now.Kind)
			continue
		}
		out = append(out, mergeEntry{W: w, Key: now.ID, root: now.Root, made: info.ModTime(), sessions: len(bound[id]) > 0})
	}
	return out, nil
}

// SessionsByWorkspace maps each workspace id to the workspace files of the sessions bound to it.
func SessionsByWorkspace(state string) map[string][]string {
	out := map[string][]string{}
	dirs, err := os.ReadDir(filepath.Join(state, "sessions"))
	if err != nil {
		return out
	}
	for _, d := range dirs {
		n, err := strconv.Atoi(d.Name())
		if err != nil || !d.IsDir() {
			continue
		}
		path := filepath.Join(statedir.SessionDir(state, n), workspaces.File)
		if id := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), workspaces.File)); id != "" {
			out[id] = append(out[id], path)
		}
	}
	return out
}

// pickWinner orders the group best first: joined community, then sessions, then newest. The id
// breaks a tie, so every run picks the same one.
func pickWinner(group []mergeEntry, trusted bool, joined map[string]string) []mergeEntry {
	ranked := slices.Clone(group)
	joinedOf := func(e mergeEntry) bool {
		_, ok := joined[e.W.Community]
		return trusted && e.W.Community != "" && ok
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if joinedOf(a) != joinedOf(b) {
			return joinedOf(a)
		}
		if a.sessions != b.sessions {
			return a.sessions
		}
		if !a.made.Equal(b.made) {
			return a.made.After(b.made)
		}
		return a.W.ID < b.W.ID
	})
	return ranked
}

// mergedRecord is the winner under the new id, with the groups and workers of the others added
// and their community kept only where the winner has none.
func mergedRecord(key string, ranked []mergeEntry) workspaces.Workspace {
	w := ranked[0].W
	w.ID, w.Root = key, ranked[0].root
	w.Groups = slices.Clone(w.Groups)
	w.Workers = slices.Clone(w.Workers)
	made := map[string]int64{}
	for _, e := range ranked {
		for g, at := range e.W.GroupsMade {
			if _, ok := made[g]; !ok {
				made[g] = at
			}
		}
	}
	if len(made) > 0 {
		w.GroupsMade = made
	}
	for _, e := range ranked[1:] {
		for _, g := range e.W.Groups {
			if !slices.Contains(w.Groups, g) {
				w.Groups = append(w.Groups, g)
			}
		}
		for _, wk := range e.W.Workers {
			if !slices.ContainsFunc(w.Workers, func(have workspaces.WorkerEntry) bool { return have.Launch == wk.Launch }) {
				w.Workers = append(w.Workers, wk)
			}
		}
		if w.Community == "" && e.W.Community != "" {
			w.Community, w.Announcement = e.W.Community, e.W.Announcement
		}
	}
	return w
}

// SideFiles are the other files one workspace id owns: its terminal place, its Rex
// destination and its community icon.
func SideFiles(state, id string) []string {
	place, _ := terminals.PlacePathIn(state, id)
	space, _ := terminals.RexSpacePath(state, id)
	return []string{place, space, whatsapp.CommunityIconPath(state, id)}
}

// mergeGroup merges the records of one folder into key under their record locks. It backs up
// every file it will touch, writes the new files, rebinds the sessions, and only then removes
// the old files, so a crash part way leaves the old record or the new one in place.
func mergeGroup(state, key string, group []mergeEntry, trusted bool, joined map[string]string, bound map[string][]string) error {
	ids := []string{key}
	for _, e := range group {
		if !slices.Contains(ids, e.W.ID) {
			ids = append(ids, e.W.ID)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		unlock, err := workspaces.LockFile(state, id, ".lock")
		if err != nil {
			return err
		}
		defer unlock()
	}
	// Read each record again under its lock, so a write that landed since is not lost.
	for i := range group {
		w, err := workspaces.LoadIn(state, group[i].W.ID)
		if err != nil {
			return err
		}
		group[i].W = w
	}
	ranked := pickWinner(group, trusted, joined)
	merged := mergedRecord(key, ranked)
	var touched, rebind, old []string
	for _, id := range ids {
		path, _ := workspaces.PathIn(state, id)
		touched = append(touched, path)
		touched = append(touched, SideFiles(state, id)...)
		if id != key {
			rebind = append(rebind, bound[id]...)
			old = append(old, id)
		}
	}
	refs := workspaceRefs(state, key, ranked[0].W.ID, old)
	for _, r := range refs {
		touched = append(touched, r.from, r.to)
	}
	backup, err := releases.BackupFiles(state, mergeReason, append(slices.Clone(touched), rebind...))
	if err != nil {
		return err
	}
	if err := writeMerged(state, key, ranked[0].W.ID, merged, rebind); err != nil {
		return err
	}
	if err := moveRefs(refs, key); err != nil {
		return err
	}
	for _, id := range ids {
		if id == key {
			continue
		}
		path, _ := workspaces.PathIn(state, id)
		for _, old := range append([]string{path}, SideFiles(state, id)...) {
			if err := os.Remove(old); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	fmt.Fprintf(os.Stderr, "walkie: workspace records %v are now %s; the old files are in %s\n", ids, key, backup)
	return nil
}

// writeMerged saves the merged record, gives key the winner's own side files, and points the
// sessions of the old ids at key.
func writeMerged(state, key, winner string, merged workspaces.Workspace, rebind []string) error {
	if err := workspaces.SaveIn(state, merged); err != nil {
		return err
	}
	if winner != key {
		from, to := SideFiles(state, winner), SideFiles(state, key)
		for i := range from {
			if err := moveSideFile(from[i], to[i], key); err != nil {
				return err
			}
		}
	}
	for _, path := range rebind {
		if err := statedir.WriteFile(path, key+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// moveSideFile writes the winner's side file under the new id, with the id it names changed to
// match. When the winner has none, a file left at the new id belongs to a loser and goes.
func moveSideFile(from, to, key string) error {
	data, err := os.ReadFile(from)
	if os.IsNotExist(err) {
		if err := os.Remove(to); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("%s is unreadable: %w", from, err)
	}
	if _, ok := fields["workspace"]; ok {
		fields["workspace"], _ = json.Marshal(key)
		if data, err = json.Marshal(fields); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	return statedir.WriteFile(to, string(data))
}

// refMove is one saved file beside the record that names a workspace id. It is rewritten to
// name the new id and saved at to; an empty to means the file goes.
type refMove struct{ from, to string }

// workspaceRefs lists the saved files that name one of the old ids: an open group create, a
// phone group waiting for its agent, and the native app records. Only the winner's native
// records move; the others describe an app choice the merged record does not keep.
func workspaceRefs(state, key, winner string, old []string) []refMove {
	var out []refMove
	for _, dir := range []string{"group-create", "pending-groups"} {
		files, _ := filepath.Glob(filepath.Join(state, dir, "*.json"))
		for _, f := range files {
			if named := workspaceNamedIn(f); named != "" && slices.Contains(old, named) {
				out = append(out, refMove{from: f, to: f})
			}
		}
	}
	for _, id := range old {
		files, _ := filepath.Glob(filepath.Join(state, "native", id+".*.json"))
		for _, f := range files {
			move := refMove{from: f}
			if id == winner {
				move.to = filepath.Join(state, "native", key+strings.TrimPrefix(filepath.Base(f), id))
			}
			out = append(out, move)
		}
	}
	return out
}

// workspaceNamedIn is the workspace id a saved file names, empty when it names none or cannot
// be read. A list, such as the made-groups file, names none.
func workspaceNamedIn(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var rec struct {
		Workspace string `json:"workspace"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return ""
	}
	return rec.Workspace
}

// moveRefs writes each file under its new id and removes the old one. A native record that
// moves is written under its own lock, the one every native app writer takes. The other files
// have no lock of their own and are rewritten whole in place.
func moveRefs(refs []refMove, key string) error {
	for _, r := range refs {
		switch {
		case r.to == r.from:
			if err := moveSideFile(r.from, r.to, key); err != nil {
				return err
			}
		case r.to != "":
			unlock, err := statedir.LockPathCtx(context.Background(), r.to+".lock", "the native app record")
			if err != nil {
				return err
			}
			err = moveSideFile(r.from, r.to, key)
			unlock()
			if err != nil {
				return err
			}
		}
		if r.to != r.from {
			if err := os.Remove(r.from); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}
