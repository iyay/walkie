package upkeep

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/platform"
	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/wiring"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// The doctor checks around the sessions: group creation, the phone push, the hooks, the
// workspace and the outbox. Each reads what its own command reads and changes nothing.

// doctorHealthTimeout bounds the one look at the push server.
const doctorHealthTimeout = 5 * time.Second

// DoctorGroupCreation asks the guard what walkie group-create status asks.
func DoctorGroupCreation(c *clienv.Env, r *DoctorReport) {
	resp, err := c.Ask(wire.Request{Cmd: "groupcreate", Text: "status"})
	if err != nil {
		r.Line("unknown", "group creation", "the daemon does not answer")
		return
	}
	if outbound.LinkIsDown(resp) {
		r.Line("unknown", "group creation", "WhatsApp is not linked to this account; see the daemon line")
		return
	}
	if !resp.OK {
		r.Line("unknown", "group creation", "the daemon did not say: "+brief.Line(resp.Error))
		return
	}
	blocked, until := chatgroups.CreationBlocked(resp)
	if blocked {
		r.Line("fix", "group creation", "cooling down until "+until+"; wait until then, nothing to run")
	}
	if resp.ID != "" {
		r.Line("fix", "group creation", "an attempt is unresolved; run walkie group-create status")
	}
	// A broken count refuses every create, so creation is not free while it lasts.
	broken := resp.Parts["count_unreadable"]
	if broken != "" {
		r.Line("fix", "group creation", "the create count cannot be read: "+broken)
	}
	if !blocked && resp.ID == "" && broken == "" {
		r.Line("ok", "group creation", "free")
	}
}

// DoctorPush looks at the push server. Without --push it only asks the server's health page,
// so nothing reaches the topic; with it, it sends the test push walkie server sends. The lines
// never name the server, since its address can be private.
func DoctorPush(c *clienv.Env, r *DoctorReport, testPush bool) {
	topic := push.NtfyTopic(c.Dir)
	if topic == "" {
		r.Line("ok", "push", "off")
		return
	}
	server := strings.TrimRight(push.NtfyURL(c.Dir), "/")
	token := push.NtfyToken(c.Dir, server)
	var code int
	var err error
	if testPush {
		code, err = outbound.ProbeNtfy(server, topic, token)
	} else {
		code, err = pushHealth(server, token)
	}
	switch {
	case err != nil:
		r.Line("fix", "push", "the push server does not answer; check the network and the address set with walkie server")
	case code != http.StatusOK:
		r.Line("unknown", "push", "the push server answered http "+strconv.Itoa(code))
	case testPush:
		r.Line("ok", "push", "a test push was sent")
	default:
		r.Line("ok", "push", "the push server answers")
	}
}

// pushHealth asks the push server's health page, which posts nothing.
func pushHealth(server, token string) (int, error) {
	req, err := http.NewRequest(http.MethodGet, server+"/v1/health", nil)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: doctorHealthTimeout}).Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// DoctorHooks reads the Claude Code hooks the way walkie install does.
func DoctorHooks(r *DoctorReport) {
	home, err := os.UserHomeDir()
	if err != nil {
		r.Line("unknown", "hooks", "the home folder cannot be found")
		return
	}
	missing := 0
	for _, gap := range wiring.MissingWiring(home, []string{"Claude Code"}) {
		if gap.Reason != "" {
			r.Line("unknown", "hooks", "the Claude Code settings cannot be read")
			return
		}
		missing += len(gap.Rows)
	}
	if missing > 0 {
		r.Line("fix", "hooks", Plural(missing, "Claude Code hook")+" not wired; run walkie install")
		return
	}
	r.Line("ok", "hooks", "every Claude Code hook is wired")
}

// DoctorWorkspace checks the workspace of session n, or of this folder with no number. It
// loads the record the way walkie workspace status does, and never writes it.
func DoctorWorkspace(c *clienv.Env, r *DoctorReport, n int) {
	doctorDuplicateWorkspaces(c, r)
	doctorRecordedGroups(c, r)
	id := ""
	if n != 0 {
		id = strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), workspaces.File))
	} else if cwd, err := os.Getwd(); err == nil {
		if found, err := workspaces.For(cwd); err == nil {
			id = found.ID
		}
	}
	if id == "" {
		r.Line("ok", "workspace", "none")
		return
	}
	w, err := workspaces.LoadIn(c.Dir, id)
	if os.IsNotExist(err) {
		r.Line("ok", "workspace", "none")
		return
	}
	if err != nil {
		r.Line("unknown", "workspace", "the workspace record cannot be read")
		return
	}
	switch {
	case w.Dispatcher == statedir.NoDispatcher:
		r.Line("ok", "workspace", "no dispatcher, as chosen")
	case w.DispatcherSession == 0 && w.DispatcherTerminal == "":
		r.Line("fix", "workspace", "no dispatcher runs; run walkie workspace status")
	default:
		r.dispatcherLine(w)
	}
	for _, e := range w.Workers {
		if wsops.WorkerGone(e) {
			r.Line("fix", "workspace", "the worker "+e.Launch+" is gone; run walkie workspace status")
		}
	}
}

// doctorDuplicateWorkspaces finds records that a start today gives one id, read the way the
// daemon's merge reads them. The daemon merges them when it connects, so a restart fixes it.
func doctorDuplicateWorkspaces(c *clienv.Env, r *DoctorReport) {
	entries, err := wsops.ReadMergeEntries(c.Dir, wsops.SessionsByWorkspace(c.Dir))
	if err != nil {
		r.Line("unknown", "duplicate workspaces", "the workspace records cannot be read")
		return
	}
	byKey := map[string][]string{}
	for _, e := range entries {
		byKey[e.Key] = append(byKey[e.Key], e.W.ID)
	}
	keys := slices.Sorted(maps.Keys(byKey))
	found := false
	for _, key := range keys {
		ids := byKey[key]
		if len(ids) < 2 {
			continue
		}
		found = true
		slices.Sort(ids)
		r.Line("fix", "duplicate workspaces", strings.Join(ids, " and ")+" are one folder; the daemon merges them at its next connect"+restartNow())
	}
	if !found {
		r.Line("ok", "duplicate workspaces", "none")
	}
}

// restartNow names a restart of the login agent, which makes the daemon connect again. It is
// never walkie daemon off: that writes the off mark, and every session's watcher stays down.
// Start at login is opt-in, and with no agent file the restart command fails, so then it names
// nothing. It only looks for the file, the same way walkie daemon on does, and starts nothing.
func restartNow() string {
	agent, err := LoginFile(LoginPlanFor())
	if err != nil || !statedir.FileExists(agent) {
		return ""
	}
	return "; to do it now run " + strings.Join(platform.RestartCommand(), " ")
}

// doctorRecordedGroups asks the daemon which recorded groups WhatsApp no longer has. Only the
// daemon can read the joined list, and it says when it does not trust that list.
func doctorRecordedGroups(c *clienv.Env, r *DoctorReport) {
	resp, err := c.Ask(wire.Request{Cmd: "joinedgroups"})
	switch {
	case err != nil:
		r.Line("unknown", "recorded groups", "the daemon does not answer")
		return
	case outbound.LinkIsDown(resp):
		r.Line("unknown", "recorded groups", "WhatsApp is not linked to this account; see the daemon line")
		return
	case !resp.OK:
		// The daemon's error can hold a home path, so the line keeps to a short reason.
		r.Line("unknown", "recorded groups", "the daemon could not answer")
		return
	case resp.Status != "trusted":
		r.Line("unknown", "recorded groups", resp.Parts["reason"])
		return
	}
	missing := strings.Fields(resp.Parts["missing"])
	held := ""
	if holders := goneHolders(c, missing); len(holders) > 0 {
		held = ", held by " + strings.Join(holders, " and ")
	}
	switch len(missing) {
	case 0:
		r.Line("ok", "recorded groups", "all still on WhatsApp")
	case 1:
		r.Line("fix", "recorded groups", "1 is gone from WhatsApp"+held+"; the daemon drops its records at its next connect"+restartNow())
	default:
		r.Line("fix", "recorded groups", fmt.Sprintf("%d are gone from WhatsApp%s; the daemon drops their records at its next connect%s", len(missing), held, restartNow()))
	}
}

// goneHolders names who holds each gone group: the session number for a session group, the
// workspace id for a community, an Announcement or a group no session holds. Group ids are
// never printed. A gone group that only the parked list holds gets no name, and neither does
// any group when the saved state cannot be read.
func goneHolders(c *clienv.Env, missing []string) []string {
	scan, err := chatgroups.ReadGoneScan(c.Dir)
	if err != nil {
		return nil
	}
	var sessions []int
	var spaces []string
	for _, id := range missing {
		bySession := false
		for n, group := range scan.Sessions {
			if group == id {
				bySession = true
				if !slices.Contains(sessions, n) {
					sessions = append(sessions, n)
				}
			}
		}
		for _, w := range scan.Records {
			holds := w.Community == id || w.Announcement == id || (!bySession && slices.Contains(w.Groups, id))
			if holds && !slices.Contains(spaces, w.ID) {
				spaces = append(spaces, w.ID)
			}
		}
	}
	slices.Sort(sessions)
	slices.Sort(spaces)
	var out []string
	for _, n := range sessions {
		out = append(out, "#"+strconv.Itoa(n))
	}
	return append(out, spaces...)
}

// DoctorOutbox counts the waiting and failed sends of each group, or of session n's group. It
// uses the counting readers, which move nothing, so an unreadable file stays where it is.
func DoctorOutbox(c *clienv.Env, r *DoctorReport, n int) {
	o := delivery.NewOutbox(c.Dir)
	var groups []string
	if n != 0 {
		if g := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "group")); g != "" {
			groups = []string{g}
		}
	} else {
		entries, err := os.ReadDir(o.Root)
		if err != nil && !os.IsNotExist(err) {
			r.Line("unknown", "outbox", "the outbox folder cannot be read")
			return
		}
		for _, e := range entries {
			if e.IsDir() && delivery.OutboxGroupID.MatchString(e.Name()) {
				groups = append(groups, e.Name())
			}
		}
	}
	owners := groupSessions(c)
	// A group that could not be read counts as seen, so no line calls the outbox empty.
	any := false
	for _, g := range groups {
		waiting := o.Count(g)
		dir, err := o.GroupDir(g)
		if err != nil {
			continue
		}
		failed, err := delivery.ItemFiles(filepath.Join(dir, delivery.FailedDir))
		if err != nil {
			r.Line("unknown", "outbox", "a group's failed folder cannot be read")
			any = true
			continue
		}
		if waiting == 0 && len(failed) == 0 {
			continue
		}
		any = true
		check := "outbox of a group with no session"
		if s, ok := owners[g]; ok {
			check = fmt.Sprintf("session #%d outbox", s)
		}
		text := fmt.Sprintf("%d waiting", waiting)
		if len(failed) == 0 {
			r.Line("ok", check, text)
			continue
		}
		r.Line("fix", check, fmt.Sprintf("%s, %d failed; the texts are in the outbox folder of the state folder, under that session's group; send again by hand what still matters", text, len(failed)))
	}
	if !any {
		r.Line("ok", "outbox", "nothing waiting")
	}
}

// groupSessions maps each session's group to its number, so a line names the session and
// never the group id.
func groupSessions(c *clienv.Env) map[string]int {
	out := map[string]int{}
	for n := 1; n <= statedir.MaxSession; n++ {
		if g := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "group")); g != "" {
			out[g] = n
		}
	}
	return out
}
