package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/lifecycle"
	"walkie/internal/parking"
	"walkie/internal/phonestart"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// catchStart reads /start in a session group of a workspace or in an Announcement a dispatcher
// holds, and says so. A message starting with the bare word start is the command only when it is
// that one word, or when the rest are launch words and one of them is a harness or a terminal, so
// "start the build" and "start opus" stay orders for the agent. A forward, media or a
// swipe-reply is never the command, the same as every other daemon word.
func (s *server) catchStart(m wire.InMsg, st delivery.SessionState) bool {
	words, sure, ok := startWords(m)
	if !ok {
		return false
	}
	s.mu.Lock()
	echo, announcement, n := lifecycle.WordPlace(st, m)
	s.mu.Unlock()
	if echo {
		return false
	}
	w, ok := phonestart.StartWorkspace(s.dir, m.Chat, announcement, n)
	if !ok {
		return false
	}
	c, tuning, refusal, owed := phonestart.StartChoice(s.dir, w, words)
	if refusal != "" {
		if sure || owed {
			s.background(func() { s.groupNote(m.Chat, refusal) })
		}
		return sure || owed
	}
	s.background(func() { s.startFromChat(m.Chat, w, c, tuning) })
	return true
}

// startWords reads the words of a message that may be /start, lower case. sure says the
// message is the command whatever its words are: a /start, or the single word start. ok is
// false for a message that is not the command at all.
func startWords(m wire.InMsg) (words []string, sure, ok bool) {
	if m.Forwarded || m.Image != nil || m.Voice != nil || m.Attachment != nil || m.Quoted != "" {
		return nil, false, false
	}
	words = strings.Fields(strings.ToLower(m.Text))
	if len(words) == 0 || (words[0] != "/start" && words[0] != "start") {
		return nil, false, false
	}
	// A bare start with more words is an order unless every word fits, so it never answers.
	sure = words[0] == "/start" || len(words) == 1
	// A model or an effort alone reads like an order, as in "start opus" or "start high", so a
	// bare start also needs a harness or a terminal word.
	if !sure && !slices.ContainsFunc(words[1:], func(w string) bool { _, ok := harnesskit.HarnessWords[w]; return ok || harnesskit.IsTerminalWord(w) }) {
		return nil, false, false
	}
	return words, sure, true
}

// startFromChat takes a group the way every start does, a parked one before a create, then
// hands it to the launch a phone-made group gets. The chat hears a refusal at once and the
// session name when the agent binds (adoptGroup).
func (s *server) startFromChat(chat string, w workspaces.Workspace, c phonestart.GroupChoice, t harnesskit.LaunchTuning) {
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	got := s.handleCtx(ctx, wire.Request{Cmd: "workspacegroup", To: w.ID, Name: chatgroups.CreatingName})
	say := func(text string) { s.groupNote(chat, text) }
	if !got.OK || got.ID == "" {
		say("No new session: " + brief.Line(got.Error))
		return
	}
	s.launchFromChat(ctx, chat, w, c, t, got.ID, got.Status == "taken", say)
}

// launchFromChat is the second half of a /start: a pending record holds the group until its
// agent binds, and the launch starts. taken says the group came from the parked list, so a
// failure gives it back. say is how the chat where /start was typed hears a failure.
func (s *server) launchFromChat(ctx context.Context, chat string, w workspaces.Workspace, c phonestart.GroupChoice, t harnesskit.LaunchTuning, group string, taken bool, say func(string)) {
	s.mu.Lock()
	err := chatgroups.SavePendingGroup(s.dir, chatgroups.PendingGroup{Group: group, Workspace: w.ID, From: chat})
	s.mu.Unlock()
	if err != nil {
		if taken {
			// No record holds the group, so it goes back to wait for the next start.
			if back := s.giveBack(ctx, group); back != nil {
				fmt.Fprintf(os.Stderr, "walkie: start: group %s stays claimed: %v\n", group, back)
			}
		}
		say("No new session: group " + group + " could not be recorded: " + brief.Line(err.Error()))
		return
	}
	if taken {
		// The pending record holds the group from here, the way it holds a phone group.
		if err := parking.DropClaim(s.dir, group); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: start: the claim of %s stayed: %v\n", group, err)
		}
	}
	claimed, ok := s.claimPendingGroup(group, t)
	if !ok {
		say("No new session: the launch for group " + group + " could not be claimed.")
		return
	}
	s.adoptLaunch(claimed, c)
}

// catchParkedStart reads /start typed in a parked group, which every other path drops. Only
// the account owner's message counts, read by the same rule as /start in a session group. A
// claimed group is about to become a session, so it is left alone.
func (s *server) catchParkedStart(m wire.InMsg) bool {
	if m.Other {
		return false
	}
	// The unarchive note ends with the shared launch message, which asks for /start, and a
	// person may swipe to reply to it. No agent reads this group, so the quote is set aside and
	// the words alone decide.
	plain := m
	plain.Quoted = ""
	words, sure, ok := startWords(plain)
	if !ok {
		return false
	}
	s.mu.Lock()
	ours := s.ours()
	s.mu.Unlock()
	if !ours {
		return false
	}
	if parked, err := parking.HasParked(s.dir, m.Chat); err != nil || !parked {
		return false
	}
	s.background(func() { s.startInParked(m.Chat, words, sure) })
	return true
}

// startInParked starts a session in the parked group the /start was typed in. Every check runs
// while the group is still parked, so a refusal can still reach it and it stays parked with no
// claim. Only then is it claimed and readied the way a take readies a group.
func (s *server) startInParked(chat string, words []string, sure bool) {
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	say := func(text string) { s.answerParkedStart(ctx, chat, text) }
	s.parkMu.Lock()
	w, c, t, refusal, ok := phonestart.ParkedStartChoice(ctx, s.wa, s.dir, chat, words, sure)
	if !ok {
		if refusal != "" {
			s.sayParked(ctx, chat, refusal)
		}
		s.parkMu.Unlock()
		return
	}
	if _, err := wsops.ClaimParkedByID(s.dir, chat, parking.ClaimClock()); err != nil {
		if errors.Is(err, parking.ErrParkedHeld) {
			s.sayParked(ctx, chat, parkedStartHeld)
		} else if !errors.Is(err, parking.ErrParkedClaimed) {
			s.sayParked(ctx, chat, "No new session: "+brief.Line(err.Error()))
		}
		s.parkMu.Unlock()
		return
	}
	ready := s.readyTaken(ctx, chat)
	s.parkMu.Unlock()
	if ready.ID == "" {
		say("No new session: " + brief.Line(strings.TrimPrefix(ready.Status, "none: ")))
		return
	}
	if err := s.recordTaken(ctx, chatgroups.CreatingName, w.ID, chat); err != nil {
		if back := s.giveBack(ctx, chat); back != nil {
			fmt.Fprintf(os.Stderr, "walkie: start: group %s stays claimed: %v\n", chat, back)
		}
		say("No new session: group " + chat + " could not be recorded for its session: " + brief.Line(err.Error()))
		return
	}
	s.launchFromChat(ctx, chat, w, c, t, chat, true, say)
}

// sayParked sends the one answer a /start in a parked group gets. The caller holds parkMu. A
// line that cannot go is logged: the group stays parked either way.
func (s *server) sayParked(ctx context.Context, chat, text string) {
	if err := s.sendParked(ctx, chat, parking.ParkedStartKind, text); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: start in parked group %s: answer not sent: %v\n", chat, err)
	}
}

// answerParkedStart tells the group a /start failed after the claim. A group given back is
// parked again, so the answer takes the parked door; a group that stayed a session group
// takes the ordinary one.
func (s *server) answerParkedStart(ctx context.Context, chat, text string) {
	s.parkMu.Lock()
	parked, err := parking.HasParked(s.dir, chat)
	if err == nil && parked {
		s.sayParked(ctx, chat, text)
		s.parkMu.Unlock()
		return
	}
	s.parkMu.Unlock()
	s.groupNote(chat, text)
}

// The answer a /start typed in a parked group gets when a session folder still names it.
const parkedStartHeld = "No new session: a session folder still names this group."
