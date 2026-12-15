package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/phonestart"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// resolveGroup tries one text on a pending group. A good one claims the group and launches, so a
// second answer can never start a second agent. ask says whether a bad text gets the question.
func (s *server) resolveGroup(p chatgroups.PendingGroup, text string, ask bool) {
	w, err := workspaces.LoadIn(s.dir, p.Workspace)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
		s.groupNote(p.Group, "Cannot read this project's workspace record, so no agent can start.")
		return
	}
	// A reply is read by the same code as /start, so it launches the same way. The group needs
	// no /start word, so a reply without it reads as if it had one.
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 || (words[0] != "/start" && words[0] != "start") {
		words = append([]string{"/start"}, words...)
	}
	c, tuning, refusal, _ := phonestart.StartChoice(s.dir, w, words)
	if refusal != "" {
		// The refusal is told before the claim, so the user can answer again.
		if ask {
			s.groupNote(p.Group, refusal)
		}
		return
	}
	claimed, ok := s.claimPendingGroup(p.Group, tuning)
	if !ok {
		return
	}
	s.adoptLaunch(claimed, c)
}

// claimPendingGroup marks a group as launching, once. The token is what the started agent must
// show to bind the group.
func (s *server) claimPendingGroup(group string, t harnesskit.LaunchTuning) (chatgroups.PendingGroup, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := chatgroups.LoadPendingGroup(s.dir, group)
	if err != nil || p.Launch != "" {
		return chatgroups.PendingGroup{}, false
	}
	token, err := wsops.NewLaunchToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
		return chatgroups.PendingGroup{}, false
	}
	p.Launch, p.ClaimedAt, p.Native = token, time.Now(), nil
	p.Model, p.Effort = t.Model, t.Effort
	if err := chatgroups.SavePendingGroup(s.dir, p); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
		return chatgroups.PendingGroup{}, false
	}
	return p, true
}

// groupNote says one thing in a group. A failure is only logged: nobody else can be told.
func (s *server) groupNote(group, text string) {
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: text}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: pending group note:", brief.Line(r.Error))
	}
}

// startPendingGroup runs once a group is taken: the description decides, else the question goes.
func (s *server) startPendingGroup(p chatgroups.PendingGroup, topic string) {
	// The user sees at once that walkie took the group. The launch below waits for this rename. A
	// reply or a description can claim the group sooner, and the adoption then fixes the name.
	chatgroups.RenameGroup(s.wa, p.Group, chatgroups.CreatingName)
	if strings.TrimSpace(topic) == "" {
		ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
		defer cancel()
		if d, ok := s.wa.(wsops.GroupDirectory); ok {
			if facts, err := d.GroupFacts(ctx, p.Group); err == nil {
				topic = facts.Topic
			}
		}
	}
	// "ok" as a description would hide a choice nobody made, so a description names both words.
	if strings.EqualFold(strings.TrimSpace(topic), "ok") {
		topic = ""
	}
	s.resolveGroup(p, topic, true)
}

// pendingAnswer handles a message in a pending group, and says so. It never becomes an order.
func (s *server) pendingAnswer(m wire.InMsg) bool {
	s.mu.Lock()
	p, err := chatgroups.LoadPendingGroup(s.dir, m.Chat)
	s.mu.Unlock()
	if err != nil {
		return false
	}
	if p.Dead {
		s.background(func() {
			s.groupNote(p.Group, "This group has no agent. Send /start in another group of this project, or make a new group, to try again.")
		})
		return true
	}
	if p.Launch != "" {
		s.background(func() { s.answerClaimedGroup(p, m.Text) })
		return true
	}
	if m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return true
	}
	s.background(func() { s.resolveGroup(p, m.Text, true) })
	return true
}

// onGroupTopic treats a description set later as an answer. A wrong one stays quiet, since a
// description has other uses and the question already went out.
func (s *server) onGroupTopic(group, topic string, senders []string) {
	if !chatgroups.MadeByUser(s.wa, senders) {
		return
	}
	s.mu.Lock()
	p, err := chatgroups.LoadPendingGroup(s.dir, group)
	s.mu.Unlock()
	if err != nil || p.Dead || p.Launch != "" || strings.EqualFold(strings.TrimSpace(topic), "ok") {
		return
	}
	s.background(func() { s.resolveGroup(p, topic, false) })
}

// answerClaimedGroup tells the user a message found no agent yet, so nothing goes unanswered. A
// claim ends only when no terminal of its launch can be alive: a second agent in the group, or a
// late one making its own group, costs more than a user who has to look at a terminal.
func (s *server) answerClaimedGroup(p chatgroups.PendingGroup, text string) {
	if time.Since(p.ClaimedAt) < chatgroups.PendingGrace {
		s.groupNote(p.Group, "The agent is still starting. Send this again once its intro is pinned.")
		return
	}
	// The group was told its agent has not joined and offered other harnesses, so a reply
	// here is that choice.
	if !p.NotifiedAt.IsZero() && p.Native == nil {
		s.replaceUnbound(p, text)
		return
	}
	// A native launch whose child did not bind in its grace may still have made a conversation in
	// the app, and that child can no longer bind. So the claim ends dead with its evidence kept: a
	// retry here could make a second conversation, and a new group is the clean way to try again.
	if p.Native != nil {
		if s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.Dead = true }) {
			s.groupNote(p.Group, "The "+p.Native.Harness+" app session did not bind in time, so walkie will not start another here. Check the app: it may have asked to trust the folder. Send /start in another group of this project, or make a new group, to try again.")
			return
		}
		s.groupNote(p.Group, "The agent is here now. Send this again.")
		return
	}
	if wsops.LaunchMayLive(s.dir, p) {
		s.groupNote(p.Group, "The agent has not bound yet, and its terminal is still open. Check that terminal.")
		return
	}
	if !s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.Launch, cur.ClaimedAt = "", time.Time{} }) {
		// The agent bound while this ran, so the group works now.
		s.groupNote(p.Group, "The agent is here now. Send this again.")
		return
	}
	if _, err := workspaces.Update(s.dir, p.Workspace, func(cur *workspaces.Workspace) {
		if i := cur.WorkerIndex(p.Launch); i >= 0 {
			cur.DropWorker(i)
		}
	}); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
	}
	w, err := workspaces.LoadIn(s.dir, p.Workspace)
	harnesses, listErr := phonestart.HarnessChoices(s.dir)
	terminals := phonestart.TerminalChoices(s.dir)
	if err != nil || listErr != nil || len(terminals) == 0 {
		s.groupNote(p.Group, "The agent did not show up. Reply with a harness and a terminal to try again.")
		return
	}
	s.groupNote(p.Group, phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), "The agent did not show up. Check its terminal."))
}
