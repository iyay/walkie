// Package workspaces holds the workspace record: one project the daemon serves, its workers
// and the terminal container that holds them.
package workspaces

import (
	"slices"
	"time"
)

// Workspace is one project the daemon serves: an id that never changes, the project root,
// and the name its chat shows. The id comes from the folder, so no title or branch decides it.
// The community side records how far provisioning got, so a restart continues instead of
// creating a second community.
type Workspace struct {
	ID           string `json:"id"`
	Root         string `json:"root"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Community    string `json:"community,omitempty"`
	Announcement string `json:"announcement,omitempty"`
	// WorkerAfter is the unix second, rounded up, when this workspace may create its next
	// worker group. It is stamped when a new or repaired community reaches a verified
	// Announcement. 0 means no delay is owed.
	WorkerAfter int64    `json:"worker_after,omitempty"`
	Stage       string   `json:"stage,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	// GroupsMade is when each group in Groups was made, in unix seconds. A start that died
	// before it saved its group leaves one nobody names, and the time tells it apart from a
	// start still running. A group made before this field existed has no time.
	GroupsMade map[string]int64 `json:"groups_made,omitempty"`
	Detail     string           `json:"detail,omitempty"`
	// Removing is set once `workspace remove` has begun. It is the only thing that lets the
	// daemon leave the Announcement; without it that leave is refused.
	Removing bool `json:"removing,omitempty"`
	// Dispatcher and Backend are the choices the first initialization records: which harness
	// coordinates and which terminal container would hold its agents. The launch itself is a
	// later plan, so this release only records them.
	Dispatcher string `json:"dispatcher,omitempty"`
	Backend    string `json:"backend,omitempty"`
	// DispatcherSession is the one session that may act in the Announcement channel, 0 when
	// no session is bound to it yet.
	DispatcherSession int `json:"dispatcher_session,omitempty"`
	// AnnouncementPin is the dispatcher session the Announcement last tried to pin, so a
	// dispatcher that binds again does not post its line twice. 0 means none yet.
	AnnouncementPin int `json:"announcementPin,omitempty"`
	// AnnouncementPinID is the message the Announcement pinned for that dispatcher, so the next
	// dispatcher can take it down and the Announcement keeps one dispatcher pin.
	AnnouncementPinID string `json:"announcement_pin_id,omitempty"`
	// LimitNoticeName and LimitNoticeUntil are the last group name the Announcement was told
	// about, and the end of the limit block it was told in. A second refusal of the same name
	// in the same block stays quiet, so the phone gets one notice, not one per try.
	LimitNoticeName  string    `json:"limit_notice_name,omitempty"`
	LimitNoticeUntil time.Time `json:"limit_notice_until,omitempty"`
	// The launch side: what the terminal started for this workspace, so a restart continues
	// from there instead of starting a second agent.
	DispatcherTerminal string `json:"dispatcher_terminal,omitempty"`
	DispatcherPID      int    `json:"dispatcher_pid,omitempty"`
	// DispatcherStart pins the launched process down with its start time, so a stop never acts
	// on a later process that got the same pid.
	DispatcherStart int64 `json:"dispatcher_start,omitempty"`
	// DispatcherStage is the dispatcher's launch progress: uncertain, started, registered,
	// detached, chosen or stopped.
	DispatcherStage string `json:"dispatcher_stage,omitempty"`
	// DispatcherLaunched is when the last dispatcher launch began, in Unix seconds. The wait
	// for that launch counts only a session that started near it, never an older one.
	DispatcherLaunched int64 `json:"dispatcher_launched,omitempty"`
	// DispatcherPlace is the container the dispatcher actually started in. A later launch
	// may change the workspace's destination, and this agent stays where it is, so its own
	// Ready, stop and resume checks use this instead. Empty means an older record that never
	// saved one; then the workspace's record is the fallback.
	DispatcherPlace TerminalPlace `json:"dispatcher_place,omitempty"`
	// Workers are every worker a launch started, one entry each. A dispatcher may split a task
	// over several, so no worker ever blocks another.
	Workers []WorkerEntry `json:"workers,omitempty"`
	// The old single-worker fields. A record an older build wrote is moved into Workers when it
	// is read, and the next save leaves these empty, so they are never written again.
	OldWorkerPID      int    `json:"worker_pid,omitempty"`
	OldWorkerStart    int64  `json:"worker_start,omitempty"`
	OldWorkerTerminal string `json:"worker_terminal,omitempty"`
	OldWorkerSession  int    `json:"worker_session,omitempty"`
	OldWorkerStage    string `json:"worker_stage,omitempty"`
	// LaunchStage is the one key builds before this one wrote for both roles. It is read once,
	// mapped onto the two above, and never written again.
	LaunchStage string `json:"launch_stage,omitempty"`
}

// WorkerEntry is one launched worker. Launch is the token the launch handed the agent in
// WALKIE_LAUNCH, so the worker's own registration finds its entry even before it has a session.
type WorkerEntry struct {
	Launch   string `json:"launch"`
	Session  int    `json:"session,omitempty"`
	Terminal string `json:"terminal,omitempty"`
	// Stage is uncertain, started or registered.
	Stage   string `json:"stage,omitempty"`
	Harness string `json:"harness,omitempty"`
	PID     int    `json:"pid,omitempty"`
	Start   int64  `json:"start,omitempty"`
	// Backend is the terminal this worker started in, when it is not the workspace's own. Empty
	// means the workspace's, which is what every older record holds.
	Backend string `json:"backend,omitempty"`
	// Place is the container this worker actually started in. A later launch may change the
	// workspace's destination, and this agent stays where it is, so its own Ready, stop and
	// resume checks use this instead. Empty means an older record that never saved one; then
	// the workspace's record is the fallback.
	Place TerminalPlace `json:"place,omitempty"`
}

// ForgetDispatcherBinding cannot clear a newer owner's pin.
func (w *Workspace) ForgetDispatcherBinding(n int) {
	if w.DispatcherSession != n {
		return
	}
	w.DispatcherSession = 0
	if w.AnnouncementPin == n {
		w.AnnouncementPin = 0
	}
}

// WorkerIndex is the place of the worker with this launch token, or -1.
func (w *Workspace) WorkerIndex(launch string) int {
	return slices.IndexFunc(w.Workers, func(e WorkerEntry) bool { return e.Launch == launch })
}

// WorkerOf is the place of the worker a session registered as, or -1.
func (w *Workspace) WorkerOf(n int) int {
	if n <= 0 {
		return -1
	}
	return slices.IndexFunc(w.Workers, func(e WorkerEntry) bool { return e.Session == n })
}

// DropWorker removes one worker entry; a new slice, so a caller's copy stays as it was.
func (w *Workspace) DropWorker(i int) {
	w.Workers = slices.Delete(slices.Clone(w.Workers), i, i+1)
}

// TerminalPlace is one workspace's recorded container.
type TerminalPlace struct {
	Workspace string `json:"workspace"`
	// Root is the project folder the container was made for, so a restart places agents where
	// the user works instead of in the daemon's own folder.
	Root      string `json:"root,omitempty"`
	Backend   string `json:"backend"`
	Container string `json:"container"`
	// Socket is the server this container lives on: the Rex server address, or the socket of
	// the tmux server. The daemon runs with no REX_SERVER and no $TMUX of its own.
	Socket string `json:"socket,omitempty"`
	// Program is the full path of rex. It sits in the app's own folder, off the daemon's PATH.
	Program string    `json:"program,omitempty"`
	Created time.Time `json:"created"`
}

// ForgetCommunity empties every field that belongs to the community, so the next start
// provisions a new one from scratch.
func (w *Workspace) ForgetCommunity() {
	w.Community = ""
	w.Announcement = ""
	w.AnnouncementPin = 0
	w.Stage = ""
	w.WorkerAfter = 0
	w.Detail = ""
}
