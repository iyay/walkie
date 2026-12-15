package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/lifecycle"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// parseAttach reads an attach reply: the word attach, then one target. It says whether the
// text is an attach at all, and gives the target as typed, lower case.
func parseAttach(text string) (bool, string) {
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) == 0 || fields[0] != "attach" {
		return false, ""
	}
	if len(fields) != 2 {
		return true, ""
	}
	return true, fields[1]
}

// attachAnswer takes an attach reply in a phone group that waits for an agent. It moves the
// named session into this group when every check passes, and otherwise says why in the group
// and changes nothing. Any other text is left to the harness choice.
func (s *server) attachAnswer(m wire.InMsg) bool {
	parsed, target := parseAttach(m.Text)
	if !parsed {
		return false
	}
	s.mu.Lock()
	p, err := chatgroups.LoadPendingGroup(s.dir, m.Chat)
	s.mu.Unlock()
	if err != nil {
		// A group a session moved into still takes attach until its dress is done.
		n, old, ok := chatgroups.MovedUndressed(s.dir, m.Chat)
		if !ok {
			return false
		}
		d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
		s.background(func() { s.attachDress(n, d, m.Chat, old) })
		return true
	}
	if why := s.attachRefusal(p, target); why != "" {
		s.background(func() { s.groupNote(p.Group, why) })
		return true
	}
	n := chatgroups.AttachTarget(s.dir, target)
	d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
	s.background(func() {
		old, err := s.attachMove(n, d, p.Group)
		if err != nil {
			s.groupNote(p.Group, "attach: walkie could not move session #"+strconv.Itoa(n)+": "+brief.Line(err.Error()))
			return
		}
		s.attachDress(n, d, p.Group, old)
	})
	return true
}

// attachRefusal gives the reason an attach cannot go ahead, or "" when it can.
func (s *server) attachRefusal(p chatgroups.PendingGroup, target string) string {
	if target == "" {
		return "To move a session here, reply attach and its number or word, like: attach #4"
	}
	n := chatgroups.AttachTarget(s.dir, target)
	if n == 0 {
		return fmt.Sprintf("attach: no session is called %s.", target)
	}
	switch {
	case p.Dead:
		return "This group has no agent. Send /start in another group of this project, or make a new group, to try again."
	case p.Launch != "":
		return "An agent is already starting for this group, so attach is not possible here."
	}
	// The owner check can look at processes, so it runs before s.mu is taken.
	if lifecycle.Dead(&clienv.Env{Dir: s.dir}, n) {
		return fmt.Sprintf("Session #%d is not running, so it cannot move here.", n)
	}
	d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
	s.mu.Lock()
	defer s.mu.Unlock()
	old := strings.TrimSpace(statedir.SessionFile(d, "group"))
	// A dispatcher reads the Announcement, and a session with no group has nothing to move from.
	if old == "" || strings.TrimSpace(statedir.SessionFile(d, statedir.RoleFile)) == "dispatcher" || chatgroups.WorkspaceAnnouncement(s.dir, old) {
		return fmt.Sprintf("Session #%d cannot move: only a worker or plain session with its own group can.", n)
	}
	if ws := strings.TrimSpace(statedir.SessionFile(d, workspaces.File)); ws == "" || ws != p.Workspace {
		return fmt.Sprintf("Session #%d is not in this group's workspace, so it cannot move here.", n)
	}
	if queue.SessionBusy(s.dir, &s.orders, s.q, n) {
		return fmt.Sprintf("Session #%d is busy with an order. Send attach again when it is done.", n)
	}
	if h, err := s.q.ReadHold(s.dir, old); err != nil || h.Active {
		return fmt.Sprintf("Session #%d has a hold waiting in its group. Release it, then send attach again.", n)
	}
	if s.out.Count(old) > 0 {
		return fmt.Sprintf("Session #%d still has messages waiting to be sent in its group. Send attach again in a minute.", n)
	}
	return ""
}

func saveMovedGroup(dir, group string, g chatgroups.MovedGroup) error {
	path, err := chatgroups.MovedGroupPath(dir, group)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(g)
	return statedir.WriteFile(path, string(data)+"\n")
}

// attachMove binds session n to group to, in an order a crash can survive: the session files
// first, then the record of the old group, and the waiting phone group last. Until that last
// step the group still waits, so a second attach finds it and goes on.
func (s *server) attachMove(n int, d, to string) (old string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old = strings.TrimSpace(statedir.SessionFile(d, "group"))
	if old != to {
		if err := statedir.WriteFile(filepath.Join(d, "group"), to+"\n"); err != nil {
			return "", err
		}
		if err := statedir.WriteFile(filepath.Join(d, "moved-from"), old+"\n"); err != nil {
			return "", err
		}
		// The old pin and link belong to the old group. The pin text is kept for /new.
		os.Remove(filepath.Join(d, "status-id"))
		os.Remove(filepath.Join(d, "link"))
		if err := saveMovedGroup(s.dir, old, chatgroups.MovedGroup{To: to, Session: n}); err != nil {
			return "", err
		}
	} else {
		old = strings.TrimSpace(statedir.SessionFile(d, "moved-from"))
	}
	if err := chatgroups.DropPendingGroup(s.dir, to); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return old, nil
}

// attachDress gives the new group the session's name, icon and intro pin, tells the old group
// once, and names the pane and harness. Each step that works is marked in the record; a failed
// step leaves its mark off and posts one note, so a second attach finishes it.
func (s *server) attachDress(n int, d, to, old string) {
	// Two attaches close together must not both rename and pin.
	if !s.dresses.Begin(n) {
		return
	}
	defer s.dresses.End(n)
	ctx, cancel := context.WithTimeout(context.Background(), 2*daemonapi.RequestTimeout)
	defer cancel()
	rec, err := chatgroups.LoadMovedGroup(s.dir, old)
	if err != nil {
		s.groupNote(to, "Moved #"+strconv.Itoa(n)+" here, but walkie cannot read its record: "+brief.Line(err.Error()))
		return
	}
	name := clienv.GroupNameFor(&(&cli{Env: clienv.Env{Dir: s.dir}}).Env, n, "")
	var failed []string
	if !rec.Renamed {
		if err := s.wa.Rename(ctx, to, name); err != nil {
			failed = append(failed, "the name ("+brief.Line(err.Error())+")")
		} else {
			rec.Renamed = true
		}
	}
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if r := s.handle(wire.Request{Cmd: "groupphoto", To: to, Parts: map[string]string{"harness": harness}}); !r.OK {
		fmt.Fprintf(os.Stderr, "walkie: attach: the group of session #%d kept its icon: %s\n", n, brief.Line(r.Error))
	}
	// The group may hold years of chat. It is cleared on the account's phone first, the way
	// /new clears, and the intro pin goes up after the clear, so the pin is pinned again.
	if !rec.Cleared {
		os.Remove(filepath.Join(d, "status-id"))
		if s.clearAndPin(n, d) {
			rec.Cleared, rec.Pinned = true, true
		} else {
			failed = append(failed, "the clear")
		}
	}
	if r := s.handle(wire.Request{Cmd: "invitelink", To: to}); r.OK && r.ID != "" {
		statedir.WriteFile(filepath.Join(d, "link"), r.ID+"\n")
	}
	if !rec.Told {
		if r := s.handle(wire.Request{Cmd: "send", To: old, Text: fmt.Sprintf("Session #%d moved to the group %q. Reply there.", n, name)}); r.OK {
			rec.Told = true
		} else {
			failed = append(failed, "the note in the old group ("+brief.Line(r.Error)+")")
		}
	}
	// The old group may have been answered while the dress ran, so the record is read again and
	// only the dress marks are set on it.
	s.mu.Lock()
	if now, loadErr := chatgroups.LoadMovedGroup(s.dir, old); loadErr == nil {
		now.Renamed, now.Pinned, now.Told = now.Renamed || rec.Renamed, now.Pinned || rec.Pinned, now.Told || rec.Told
		now.Cleared = now.Cleared || rec.Cleared
		rec = now
	}
	rec.Dressed = rec.Renamed && rec.Cleared && rec.Pinned && rec.Told
	err = saveMovedGroup(s.dir, old, rec)
	s.mu.Unlock()
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: attach: cannot save the moved record of session #%d: %v\n", n, err)
	}
	if len(failed) > 0 {
		s.groupNote(to, fmt.Sprintf("Moved #%d here, but %s did not work. Send attach #%d again to finish.", n, strings.Join(failed, " and "), n))
	}
	s.nameNow(n, d, false)
}
