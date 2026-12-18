package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/lifecycle"
	"walkie/internal/outbound"
	"walkie/internal/push"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// heldNote answers an exit or close word that only open orders hold: the agent is idle, but k
// orders it answered were never closed. It says how to end the session anyway.
func heldNote(word string, k int) string {
	return word + ": " + ordersOpen(k) + " still open, so the session is kept. Send /" + word + " again within 2 minutes to end it anyway."
}

// unseenNote answers an exit or close word that k open orders hold while walkie cannot see
// whether the agent is idle, so a second word cannot end the session either. why says what
// keeps walkie from seeing it.
func unseenNote(word string, k int, why string) string {
	return word + ": " + ordersOpen(k) + " still open, and walkie cannot see whether the agent is idle (" + why + "). Send /" + word + " again once the agent closed its orders."
}

// ordersOpen counts k orders for a note: "1 order is" or "2 orders are".
func ordersOpen(k int) string {
	if k > 1 {
		return strconv.Itoa(k) + " orders are"
	}
	return "1 order is"
}

// sessionExitNow is the clock the held exit reads. A var, so a test can move it.
var sessionExitNow = time.Now

// takeHeldExit reports whether session n holds a first word equal to word, younger than the
// window, and takes it either way: a second word uses it up, and any other word or a refusal
// means the next one starts a new pair.
func (s *server) takeHeldExit(n int, word string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.heldExits[n]
	delete(s.heldExits, n)
	return ok && h.Word == word && sessionExitNow().Sub(h.At) <= exitConfirmWindow
}

// holdExit records a first word that open orders held in session n.
func (s *server) holdExit(n int, word string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.heldExits == nil {
		s.heldExits = map[int]lifecycle.HeldExit{}
	}
	s.heldExits[n] = lifecycle.HeldExit{Word: word, At: sessionExitNow()}
}

// catchExit takes an exit or close word, and says so. In a session group it closes the session;
// exit also ends the agent where walkie can, close always leaves it running. In the
// Announcement stop pauses the dispatcher, close is refused and two exits remove the workspace.
// Anywhere else it is not the daemon's.
func (s *server) catchExit(m wire.InMsg, st delivery.SessionState) bool {
	word := whatsapp.Word(m)
	if word != "exit" && word != "close" && word != "stop" {
		return false
	}
	s.mu.Lock()
	echo, announcement, n := lifecycle.WordPlace(st, m)
	// A group waiting on its /start choice is answered by that choice, further down.
	_, pendErr := chatgroups.LoadPendingGroup(s.dir, m.Chat)
	s.mu.Unlock()
	// A session claims the group, or two workspaces do, but the router refuses it. Such a
	// group stays silent, so walkie never speaks for a session of another workspace.
	held := st.Group[m.Chat] != 0 || st.Refused[m.Chat]
	switch {
	case echo:
		return false
	case announcement && word == "close":
		// A dispatcher closed from here would sit idle in its pane with no group to reach it.
		s.background(func() { s.groupNote(m.Chat, announcementClose) })
		return true
	case announcement && word == "stop":
		// The Announcement is the dispatcher's own group, so stop pauses the dispatcher there.
		return s.stopFromGroup(st.Announcement[m.Chat], m)
	case announcement:
		// Exit there removes the whole workspace, after a second exit confirms it.
		n := st.Announcement[m.Chat]
		s.background(func() { s.exitFromAnnouncement(n, m.Chat) })
		return true
	case n != 0 && word == "stop":
		return s.stopFromGroup(n, m)
	case n != 0:
		s.background(func() { s.exitSession(n, m.Chat, word) })
		return true
	case pendErr == nil || held:
		return false
	case workspaceNamesGroup(s.dir, m.Chat):
		// No session holds this group, so the word would vanish. walkie answers only in a group
		// a workspace record names, so it never writes into the user's other groups.
		s.background(func() { s.groupNote(m.Chat, noSessionNote(word)) })
		return true
	}
	return false
}

// noSessionNote answers a word sent in a workspace group that no session holds.
func noSessionNote(word string) string {
	return word + ": no session runs in this group. Type /walkie in its tab to start one or take one back."
}

// workspaceNamesGroup says whether a workspace record lists chat as one of its groups. A record
// nobody can read names nothing, so a doubt means no answer.
func workspaceNamesGroup(state, chat string) bool {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		if w, err := workspaces.LoadIn(state, id); err == nil && slices.Contains(w.Groups, chat) {
			return true
		}
	}
	return false
}

// announcementClose refuses close in the Announcement and names the two words that do work.
const announcementClose = "close does not work here. Send /stop to pause the dispatcher, or /exit to remove this workspace."

// stopFromGroup takes a stop word for session n. While the agent works, stop most likely asks
// the agent itself to stop, so it goes on as an order.
func (s *server) stopFromGroup(n int, m wire.InMsg) bool {
	if queue.SessionBusy(s.dir, &s.orders, s.q, n) {
		return false
	}
	s.background(func() { s.pauseFromGroup(n, m) })
	return true
}

// pauseFromGroup pauses session n the way walkie stop does, so /resume in the group wakes it.
// A turn still running on screen means the stop was meant for the agent, so it is passed on.
func (s *server) pauseFromGroup(n int, m wire.InMsg) {
	if _, busy := lifecycle.PlanExit(statedir.SessionDir(s.dir, n)); busy != "" {
		s.passOn(m)
		return
	}
	var out bytes.Buffer
	if lifecycle.PauseSession(&clienv.Env{Dir: s.dir, Out: &out, Err: &out}, n) == "" {
		s.groupNote(m.Chat, fmt.Sprintf("stop: session #%d is gone.", n))
		return
	}
	s.groupNote(m.Chat, clienv.GroupNameFor(&(&cli{Env: clienv.Env{Dir: s.dir}}).Env, n, "")+" paused. Send /resume here to continue.")
}

// passOn hands a word the daemon did not use to the agent as a normal order, the way onMessage
// would have.
func (s *server) passOn(m wire.InMsg) {
	m.Kind = "message"
	s.mu.Lock()
	st := delivery.ReadSessions(s.dir, time.Now())
	delivery.AppendInbox(s.dir, m)
	_, _, lost, paused := s.enqueueOrders(st, m)
	s.mu.Unlock()
	if lost {
		s.tellNotQueued(m.Chat)
	}
	if paused {
		s.tellPaused(m.Chat)
	}
}

// exitSession closes session n from its group. For exit it then ends the harness where walkie
// can prove it is safe; close never ends it. A refusal changes nothing, and a failed close never
// ends the harness.
func (s *server) exitSession(n int, group, word string) {
	// A word that comes while this session is closing is dropped. The closing line of the
	// first word is its answer, and a held first word stays held.
	if !s.exits.Begin(n) {
		return
	}
	defer s.exits.End(n)
	// The word was caught a moment ago. An exit that ended since then took the group away
	// from session n, and the number may be a new session's now, so nothing here is closed.
	s.mu.Lock()
	st := delivery.ReadSessions(s.dir, time.Now())
	s.mu.Unlock()
	if st.Group[group] != n {
		return
	}
	d := statedir.SessionDir(s.dir, n)
	second := s.takeHeldExit(n, word)
	if s.q.Busy(s.dir, n) {
		s.groupNote(group, lifecycle.BusyNote(word))
		return
	}
	plan, busy := lifecycle.PlanExit(d)
	if busy != "" {
		s.groupNote(group, lifecycle.ScreenNote(word, busy))
		return
	}
	// Orders the agent answered but never closed hold the session. Only when its screen shows
	// it idle may a second word end it anyway; walkie cannot see an agent it cannot read.
	if open := s.orders.Open(s.dir, n); len(open) > 0 {
		switch {
		case !plan.Idle:
			s.groupNote(group, unseenNote(word, len(open), plan.Why))
			return
		case !second:
			s.holdExit(n, word)
			s.groupNote(group, heldNote(word, len(open)))
			return
		}
		// The orders end with ✅, as walkie settle ends them, so no 💭 stays on the phone.
		s.closeOrders(n, "✅", open)
	}
	// Answered work still waiting for its turn end ends with the session, so it gets its ✅ now.
	s.closeHeld(n, "✅")
	if word == "close" {
		// close asks to keep the agent, so even a harness walkie could end stays up.
		plan.End, plan.Why = false, ""
	}
	// With a bound Announcement the close parks the group, so the outcome goes to the
	// Announcement. With no Announcement to tell, the group is left but its chat is kept, and
	// the closing line is written there first.
	announcement := s.exitAnnouncement(d)
	keep := announcement == ""
	// The close removes the session folder, so the name is read while it is still there.
	tell := &cli{Env: clienv.Env{Dir: s.dir, Err: os.Stderr}}
	name := clienv.GroupNameFor(&tell.Env, n, "")
	// With no Announcement the group is left in the close, so a push is the only way to say the
	// agent still runs after all. It is made ready now, while the push setting, title and link
	// of the session can still be read.
	var pushReq *wire.PushRequest
	if keep && plan.End {
		pushReq = outbound.BuildPush(&tell.Env, outbound.SendOptions{N: n, Ask: true, Note: name + " closed"}, d)
	}
	if keep {
		s.groupNote(group, fmt.Sprintf("Closing session #%d. Resume with: %s\n%s\nThis chat stays; delete it when you like.", n, plan.Resume, plan.Before()))
	}
	var out bytes.Buffer
	c := &cli{Env: clienv.Env{Dir: s.dir, Out: &out, Err: &out, KeepChat: keep}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*daemonapi.RequestTimeout)
	defer cancel()
	if code := wsops.EndSession(&c.Env, ctx, n, clienv.ParkGroup); code != 0 {
		s.groupNote(group, word+": the session did not close: "+brief.Line(lifecycle.LastPrinted(out.String()))+" Its agent keeps running.")
		return
	}
	outcome := plan.Finish()
	if keep {
		fmt.Fprintf(os.Stderr, "walkie: exit of session #%d: %s\n", n, outcome)
		// The closing line said walkie ends the agent. When that did not happen, the user must hear it.
		if pushReq != nil && outcome != plan.Ended() {
			outbound.PushOrSay(&tell.Env, push.NtfyTo(pushReq.URL, pushReq.Token, s.dir, pushReq.Title, name+" closed. "+outcome, pushReq.Click, pushReq.High))
		}
		return
	}
	s.groupNote(announcement, fmt.Sprintf("%s closed. Resume with: %s\n%s", name, plan.Resume, outcome))
}

// exitAnnouncement is the Announcement that hears the outcome of an exit: the bound one of the
// session's workspace, or "" when there is none walkie may send to.
func (s *server) exitAnnouncement(d string) string {
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if wsID == "" {
		return ""
	}
	w, err := workspaces.LoadIn(s.dir, wsID)
	if err != nil || w.Announcement == "" {
		return ""
	}
	s.mu.Lock()
	st := delivery.ReadSessions(s.dir, time.Now())
	s.mu.Unlock()
	if st.Announcement[w.Announcement] == 0 {
		return ""
	}
	return w.Announcement
}
