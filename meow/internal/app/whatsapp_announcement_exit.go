package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/lifecycle"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// exitConfirmWindow is how long a first /exit in the Announcement waits for the second one.
const exitConfirmWindow = 2 * time.Minute

// announcementExitNow is the clock the confirm window reads. A var, so a test can move it.
var announcementExitNow = time.Now

// exitKey is one Announcement on one daemon. The server is part of the key, so a daemon that
// starts again has no confirm left from the one before.
type exitKey struct {
	s    *server
	chat string
}

// announcementExitState holds the confirms waiting for a second /exit and the removals that
// run now. It lives in memory only, on purpose: removing a workspace must never follow from a
// confirm the user gave before a restart.
type announcementExitState struct {
	mu      sync.Mutex
	pending map[exitKey]time.Time
	running map[exitKey]bool
}

var announcementExits = &announcementExitState{pending: map[exitKey]time.Time{}, running: map[exitKey]bool{}}

// start marks a run of chat's exit as going on. false means one already runs.
func (a *announcementExitState) start(s *server, chat string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := exitKey{s, chat}
	if a.running[k] {
		return false
	}
	a.running[k] = true
	return true
}

// finish ends the run start began.
func (a *announcementExitState) finish(s *server, chat string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.running, exitKey{s, chat})
}

// confirm reports whether chat holds a confirm younger than the window, and takes it either
// way: a second /exit uses it up, and an old one is gone.
func (a *announcementExitState) confirm(s *server, chat string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := exitKey{s, chat}
	at, ok := a.pending[k]
	delete(a.pending, k)
	return ok && announcementExitNow().Sub(at) <= exitConfirmWindow
}

// ask records a first /exit in chat.
func (a *announcementExitState) ask(s *server, chat string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending[exitKey{s, chat}] = announcementExitNow()
}

// drop forgets chat's confirm, so a refused /exit never counts as the first of a pair.
func (a *announcementExitState) drop(s *server, chat string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.pending, exitKey{s, chat})
}

// exitFromAnnouncement takes an exit word in the Announcement of dispatcher session n. Every
// exit is checked first. A first one only asks for a second; a second within the window
// removes the workspace the way walkie workspace remove --yes does from the dispatcher's shell.
func (s *server) exitFromAnnouncement(n int, chat string) {
	if !announcementExits.start(s, chat) {
		s.groupNote(chat, "exit: the removal is already running.")
		return
	}
	defer announcementExits.finish(s, chat)
	ws, why := announcementOwner(s.dir, n, chat)
	if why != "" {
		announcementExits.drop(s, chat)
		s.groupNote(chat, "exit: the workspace was not removed: "+why)
		return
	}
	plan, refusal := lifecycle.AnnouncementExitCheck(s.dir, &s.orders, s.q, n, ws)
	if refusal != "" {
		announcementExits.drop(s, chat)
		s.groupNote(chat, refusal)
		return
	}
	if !announcementExits.confirm(s, chat) {
		announcementExits.ask(s, chat)
		s.groupNote(chat, fmt.Sprintf("Send /exit again within 2 minutes to remove workspace %s: every group here and this community go away.", ws.Name))
		return
	}
	s.groupNote(chat, "Removing workspace "+ws.Name+"...")
	var out, errs bytes.Buffer
	c := &cli{Env: clienv.Env{Dir: s.dir, Out: &out, Err: &errs}}
	ctx, cancel := context.WithTimeout(context.Background(), 4*daemonapi.RequestTimeout)
	defer cancel()
	// The dispatcher is the caller, so it closes last and its Announcement is read until the
	// Announcement is left.
	if wsops.RemoveWorkspace(&c.Env, ctx, ws, wsops.BoundSessions(&c.Env, ws.ID), n) != 0 {
		why := brief.Line(lifecycle.LastPrinted(errs.String()))
		fmt.Fprintf(os.Stderr, "walkie: exit of workspace %s from its Announcement: %s\n", ws.ID, why)
		// Once the Announcement is left, walkie may not write there any more.
		if !strings.Contains(out.String(), "left the Announcement") {
			s.groupNote(chat, "exit: the workspace was not removed: "+why)
		}
		return
	}
	fmt.Fprintf(os.Stderr, "walkie: workspace %s removed from its Announcement. %s\n", ws.ID, plan.Finish())
}

// announcementOwner is the one workspace record whose Announcement is chat and whose dispatcher
// is session n, or why there is none. The removal acts on that record and closes session n, so
// both must name the same workspace: two records for one chat could remove one workspace and
// end the other one's dispatcher.
func announcementOwner(state string, n int, chat string) (workspaces.Workspace, string) {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if err != nil && !os.IsNotExist(err) {
		return workspaces.Workspace{}, brief.Line(err.Error())
	}
	var owners []workspaces.Workspace
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		w, err := workspaces.LoadIn(state, id)
		if err != nil {
			// A record that cannot be read might name this chat too, so nothing is removed.
			return workspaces.Workspace{}, brief.Line(err.Error())
		}
		if w.Announcement == chat {
			owners = append(owners, w)
		}
	}
	switch {
	case len(owners) == 0:
		return workspaces.Workspace{}, "this Announcement has no workspace on record"
	case len(owners) > 1:
		return workspaces.Workspace{}, "more than one workspace record names this Announcement."
	case owners[0].DispatcherSession != n:
		return workspaces.Workspace{}, fmt.Sprintf("the dispatcher on record is not session #%d.", n)
	}
	return owners[0], ""
}
