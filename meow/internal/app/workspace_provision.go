package app

import (
	"context"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/installer"
	"walkie/internal/parking"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// Provisioning a workspace is creating its community, finding the Announcement subgroup
// WhatsApp makes for it, and hanging worker groups under it. Each step is an external call
// the account pays for, so the record says how far it got before the next one starts: a
// restart or a second caller continues from there instead of creating a duplicate.

// workspaceCommunityName is the subject a workspace's community gets.
func workspaceCommunityName(w workspaces.Workspace) string { return w.Name }

// provisionWorkspace advances one workspace to its verified Announcement channel and says
// where it stands. It never creates a community the record already has, and the account-wide
// creation guard decides whether a create may start at all.
func (s *server) provisionWorkspace(ctx context.Context, r wire.Request, set map[string]bool) daemonapi.Response {
	w, err := workspaces.LoadIn(s.dir, r.To)
	if err != nil {
		return daemonapi.Fail("no such workspace: " + brief.Line(err.Error()))
	}
	// The caller's folder must be the one on record: a claimed name or id alone never
	// provisions, so a forged root cannot join a session to another workspace.
	if root := strings.TrimSpace(r.Parts["root"]); root != "" {
		canon, err := workspaces.CanonicalDir(root)
		if err != nil || canon != w.Root {
			return daemonapi.Fail("workspace " + w.ID + " is at " + w.Root + ", not " + brief.Line(root))
		}
	}
	// A community deleted on the phone is stale on the record: it is cleared and made again
	// instead of being reported as this workspace's channel.
	if w.Community != "" {
		gone, why := wsops.CommunityGone(ctx, s.wa, w.Community)
		if why != nil {
			return daemonapi.Fail("workspace " + w.ID + ": cannot check community " + w.Community + ": " + brief.Line(why.Error()))
		}
		if gone {
			if w, err = workspaces.ClearCommunity(s.dir, w.ID); err != nil {
				return daemonapi.Fail("workspace " + w.ID + ": the dead community could not be cleared: " + brief.Line(err.Error()))
			}
		}
	}
	if w.Stage == wsops.StageAnnouncement && w.Community != "" && w.Announcement != "" {
		return workspaceAnswer(w)
	}
	if w.Community == "" {
		created := s.createGroup(ctx, wire.Request{
			Cmd:   "mkcommunity",
			Name:  workspaceCommunityName(w),
			Parts: map[string]string{"workspace": w.ID},
		}, set, "", "", true)
		if created.ID == "" {
			// No group came back: the guard's own line says why, and nothing may retry.
			return created
		}
		if created.Error != "" {
			// The community exists but is not on record. The guard keeps the attempt open, so
			// no second create starts until a person resolves it.
			return daemonapi.Fail("workspace " + w.ID + ": " + created.Error)
		}
		w, err = workspaces.LoadIn(s.dir, w.ID)
		if err != nil {
			return daemonapi.Fail("workspace " + w.ID + ": " + brief.Line(err.Error()))
		}
	}
	announcement, err := wsops.FindAnnouncement(ctx, s.wa, w.Community)
	if err != nil {
		w.Detail = brief.Line(err.Error())
		detail := w.Detail
		if _, saveErr := workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) { cur.Detail = detail }); saveErr != nil {
			return daemonapi.Fail("workspace " + w.ID + ": " + w.Detail + "; the record could not be saved: " + brief.Line(saveErr.Error()))
		}
		return daemonapi.Fail("workspace " + w.ID + ": " + w.Detail)
	}
	stale := 0
	w, err = workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) {
		if cur.Announcement != announcement {
			cur.AnnouncementPin = 0
			stale = cur.DispatcherSession
		}
		cur.Announcement = announcement
		cur.Stage = wsops.StageAnnouncement
		// A community that just got its Announcement waits a moment before any worker group
		// is made under it, because WhatsApp rate-limits that create. The stored second rounds
		// up, so the wait never comes out shorter than the delay.
		stamp := provisionNow().Add(workerGroupDelay)
		cur.WorkerAfter = stamp.Unix()
		if stamp.Nanosecond() > 0 {
			cur.WorkerAfter++
		}
		cur.Detail = ""
	})
	if err != nil {
		return daemonapi.Fail("Announcement " + announcement + " found but not recorded: " + brief.Line(err.Error()))
	}
	// The dispatcher's saved link opens the old Announcement. Its next bind, or the next
	// WhatsApp connect, saves the new one.
	if stale != 0 {
		dropLink(s.dir, stale)
	}
	return workspaceAnswer(w)
}

// workspaceAnswer is what a provisioning request reports: the ids and the stage, never the
// root path.
func workspaceAnswer(w workspaces.Workspace) daemonapi.Response {
	return daemonapi.Response{OK: true, ID: w.Community, Parts: map[string]string{
		"announcement": w.Announcement,
		"stage":        w.Stage,
	}}
}

// workerGroupDelay spaces a new community from the worker group made under it, because
// WhatsApp rate-limits group creation on the linked-device surface.
const workerGroupDelay = 30 * time.Second

// provisionNow is the clock provisioning stamps with. A test replaces it so no test waits.
var provisionNow = time.Now

// simpleCommunity is the community this daemon keeps in the Simple layout, made again when
// WhatsApp no longer has the saved one. Setup names it Walkie, so a repair keeps that name.
func (s *server) simpleCommunity(ctx context.Context, set map[string]bool, saved string) (string, daemonapi.Response) {
	if saved == "" {
		return "", daemonapi.Response{OK: true}
	}
	gone, why := wsops.CommunityGone(ctx, s.wa, saved)
	if why != nil {
		return "", daemonapi.Fail("cannot check community " + saved + ": " + brief.Line(why.Error()))
	}
	if !gone {
		return saved, daemonapi.Response{OK: true}
	}
	made := s.createGroup(ctx, wire.Request{Cmd: "mkcommunity", Name: installer.CommunityName}, set, saved, saved, true)
	if !made.OK || made.ID == "" {
		return "", made
	}
	return made.ID, daemonapi.Response{OK: true}
}

// replaceCommunity drops a community WhatsApp no longer has and provisions a new one, so a
// caller never creates a group under a dead parent.
func (s *server) replaceCommunity(ctx context.Context, id string, set map[string]bool) (workspaces.Workspace, daemonapi.Response) {
	if _, err := workspaces.ClearCommunity(s.dir, id); err != nil {
		return workspaces.Workspace{}, daemonapi.Fail("workspace " + id + ": the dead community could not be cleared: " + brief.Line(err.Error()))
	}
	if resp := s.provisionWorkspace(ctx, wire.Request{To: id}, set); !resp.OK {
		return workspaces.Workspace{}, resp
	}
	w, err := workspaces.LoadIn(s.dir, id)
	if err != nil {
		return workspaces.Workspace{}, daemonapi.Fail("workspace " + id + ": " + brief.Line(err.Error()))
	}
	return w, daemonapi.Response{OK: true}
}

// workspaceGroup creates one worker group under a workspace's community and records it as
// that workspace's. The parent is checked before the group is owned, so a group that landed
// somewhere else is never routed as this workspace's channel. A community that just got its
// Announcement waits out its deadline first, with s.mu let go so other requests still answer.
func (s *server) workspaceGroup(ctx context.Context, r wire.Request, set map[string]bool, community string) daemonapi.Response {
	w, resp := s.workspaceReadyForGroup(ctx, r, set, community)
	if !resp.OK {
		return resp
	}
	// A free parked group saves a create, and it needs no wait: the wait only spaces creates.
	if parking.ParkedWaiting(s.dir) {
		return daemonapi.Response{After: func() daemonapi.Response { return s.groupFromParked(ctx, r, w.ID) }}
	}
	// The deadline on the record holds every caller: a later start, another process and a
	// daemon restart all read the same value.
	if w.WorkerAfter > 0 {
		if wait := time.Unix(w.WorkerAfter, 0).Sub(wsops.WorkerNow()); wait > 0 {
			return daemonapi.Response{After: func() daemonapi.Response { return s.workspaceGroupAfterWait(ctx, r, w, wait) }}
		}
	}
	return s.makeWorkspaceGroup(ctx, r, set, w, community)
}

// workspaceReadyForGroup loads the workspace and makes its community one a group can be made
// under. A community the phone deleted is replaced here, which arms its own worker deadline.
func (s *server) workspaceReadyForGroup(ctx context.Context, r wire.Request, set map[string]bool, community string) (workspaces.Workspace, daemonapi.Response) {
	w, err := workspaces.LoadIn(s.dir, r.To)
	if err != nil {
		return workspaces.Workspace{}, daemonapi.Fail("no such workspace: " + brief.Line(err.Error()))
	}
	if w.Community == "" {
		return workspaces.Workspace{}, daemonapi.Fail("workspace " + w.ID + " has no community yet")
	}
	// A community the phone deleted is not a parent any group can be made under: WhatsApp
	// answers 404 and the whole start fails. Make a new one before the create.
	gone, err := wsops.CommunityGone(ctx, s.wa, w.Community)
	if err != nil {
		return workspaces.Workspace{}, daemonapi.Fail("workspace " + w.ID + ": cannot check community " + w.Community + ": " + brief.Line(err.Error()))
	}
	if gone {
		return s.replaceCommunity(ctx, w.ID, set)
	}
	return w, daemonapi.Response{OK: true}
}

// workspaceGroupAfterWait sleeps out a worker deadline with s.mu let go, then reads the facts
// again before the one create. A removal, a replaced community, a gone community or a guard
// that started refusing must not be bypassed by a request that waited.
func (s *server) workspaceGroupAfterWait(ctx context.Context, r wire.Request, before workspaces.Workspace, wait time.Duration) daemonapi.Response {
	if !wsops.SleepWorkerWait(ctx, wait) {
		return daemonapi.Fail(chatgroups.RequestEndedBeforeCall)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		return daemonapi.Fail("NOT SENT: cannot read state/groups: " + err.Error())
	}
	cur, err := workspaces.LoadIn(s.dir, r.To)
	if err != nil {
		return daemonapi.Fail("no such workspace: " + brief.Line(err.Error()))
	}
	if cur.Removing {
		return daemonapi.Fail("workspace " + cur.ID + " is being removed")
	}
	if cur.Community != before.Community {
		// A repair replaced the community while this request waited, so the new community's
		// own deadline applies and this request does not create early.
		return daemonapi.Fail("workspace " + cur.ID + ": its community changed while this request waited; run the start again")
	}
	if cur.Community == "" {
		return daemonapi.Fail("workspace " + cur.ID + " has no community yet")
	}
	gone, err := wsops.CommunityGone(ctx, s.wa, cur.Community)
	if err != nil {
		return daemonapi.Fail("workspace " + cur.ID + ": cannot check community " + cur.Community + ": " + brief.Line(err.Error()))
	}
	if gone {
		return daemonapi.Fail("workspace " + cur.ID + ": community " + cur.Community + " is gone; run walkie workspace init")
	}
	if cur.WorkerAfter > 0 && wsops.WorkerNow().Before(time.Unix(cur.WorkerAfter, 0)) {
		return daemonapi.Fail("workspace " + cur.ID + ": a new community still waits for its worker group; run the start again")
	}
	return s.makeWorkspaceGroup(ctx, r, set, cur, community)
}

// makeWorkspaceGroup is the one worker create, its record, and the end of the attempt.
func (s *server) makeWorkspaceGroup(ctx context.Context, r wire.Request, set map[string]bool, w workspaces.Workspace, community string) daemonapi.Response {
	created := s.createGroup(ctx, wire.Request{
		Cmd:   "mkgroup",
		Name:  r.Name,
		Parts: map[string]string{"workspace": w.ID},
	}, set, w.Community, community, false)
	if created.ID == "" {
		s.noticeLimitRefusal(w, r.Name, created.Error)
		return created
	}
	if created.Error != "" {
		// The group exists but is not in the owned set, so it is not this workspace's yet.
		// Nothing is recorded and the attempt stays open, exactly as when it cannot be saved.
		return daemonapi.Fail("workspace " + w.ID + ": " + created.Error)
	}
	if err := wsops.RecordWorkspaceGroup(ctx, s.wa, s.dir, w, created.ID); err != nil {
		// The group exists but is not this workspace's. It goes out of the owned set, so no
		// route and no send ever treats it as a channel of this workspace.
		delete(set, created.ID)
		if saveErr := clienv.SaveGroups(s.dir, set, community); saveErr != nil {
			return daemonapi.Fail("group " + created.ID + " is not this workspace's: " + brief.Line(err.Error()) + "; the owned set could not be saved: " + brief.Line(saveErr.Error()))
		}
		workspaces.AddOrphanGroup(s.dir, created.ID)
		return daemonapi.Fail("group " + created.ID + " is not under workspace " + w.ID + ": " + brief.Line(err.Error()))
	}
	// This daemon made the group and owns it, so the account-wide attempt ends here; a session
	// group waits for its caller, which confirms after saving the session's own group file.
	if created.Attempt != "" {
		if err := chatgroups.NewCreationStore(s.dir, s.phone).Finish(created.Attempt); err != nil {
			return daemonapi.Fail("group " + created.ID + " is recorded, but the creation attempt stayed open: " + brief.Line(err.Error()))
		}
	}
	return created
}
