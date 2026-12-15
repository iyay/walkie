package app

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// unarchiveRig is the parked-send rig with its background work run at once, so a test reads
// what an archive change sent right after it. When owned is true the workspace owns the
// community the parked entry records.
func unarchiveRig(t *testing.T, owned bool) (*server, *fakeWA, string, []string) {
	t.Helper()
	s, wa, g, live := parkedSendRig(t)
	s.background = func(f func()) { f() }
	// The unarchive note lists the terminals this machine has, so every program is found and
	// the note reads the same on any machine.
	old := platform.LookProgram
	platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
	t.Cleanup(func() { platform.LookProgram = old })
	community := parkedEntry(t, s.dir, g).Community
	if community == "" {
		t.Fatal("the parked entry records no community")
	}
	if owned {
		if err := workspaces.SaveIn(s.dir, workspaces.Workspace{ID: parkTestWorkspace, Root: "/repo", Name: "repo", Kind: "git", Community: community}); err != nil {
			t.Fatal(err)
		}
	}
	return s, wa, g, live
}

// archiveChange sends one archive change through the WhatsApp event handler, the way the
// phone's sync reaches the daemon.
func archiveChange(t *testing.T, s *server, chat string, archived, fullSync bool) {
	t.Helper()
	jid, err := types.ParseJID(chat)
	if err != nil {
		t.Fatal(err)
	}
	handle := eventHandler(s, nil, newInbound(), newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
	handle(&events.Archive{JID: jid, Timestamp: time.Now(), Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(archived)}, FromFullSync: fullSync})
}

func textTo(g, text string) string { return "text " + g + " " + text }

// unarchiveNote is what a free parked group of the rig's workspace gets when it leaves
// Archived: its own line, a blank line, then the launch message every start gets.
func unarchiveNote(t *testing.T, s *server) string {
	t.Helper()
	w, err := workspaces.LoadIn(s.dir, parkTestWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	harnesses, err := phonestart.HarnessChoices(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	terminals := phonestart.TerminalChoices(s.dir)
	return "This group is free. Archive it again to keep it for later.\n\n" + phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), "")
}

// sessionGroupNo is the session number the tests give a group a session names.
const sessionGroupNo = 7

// inSession makes session sessionGroupNo name group g and hands g back.
func inSession(t *testing.T, s *server, g string) string {
	t.Helper()
	writeSessionGroup(t, s.dir, sessionGroupNo, g)
	return g
}

// seenAt writes the time session sessionGroupNo was last seen, so a test can make it live or
// not live with no waiting.
func seenAt(t *testing.T, s *server, at time.Time) {
	t.Helper()
	d := statedir.SessionDir(s.dir, sessionGroupNo)
	if err := statedir.WriteFile(filepath.Join(d, "seen"), strconv.FormatInt(at.Unix(), 10)+"\n"); err != nil {
		t.Fatal(err)
	}
}

// Every kind of archive change, and what it sends. Only an archive-off change, not from a full
// sync, for a free parked group, and an archive-on change for a running session's group, send
// a line, and the parked list stays as it was.
func TestArchiveChangeSendsOnlyItsLine(t *testing.T) {
	cases := []struct {
		name     string
		owned    bool
		setup    func(t *testing.T, s *server, g string, live []string) string
		archived bool
		fullSync bool
		want     func(g string) []string
		// note says the group gets the unarchive note, which is built from the rig's machine.
		note bool
	}{
		{name: "unarchive of a parked group in a workspace community", owned: true, note: true},
		{name: "unarchive of a parked group in no workspace community",
			want: func(g string) []string { return []string{textTo(g, parkedUnarchiveNoWorkspace)} }},
		{name: "unarchive of a parked entry that records no community, while a workspace has none either",
			setup: func(t *testing.T, s *server, g string, _ []string) string {
				e := parkedEntry(t, s.dir, g)
				e.Community = ""
				if err := parking.SaveParked(s.dir, []workspaces.ParkedGroup{e}); err != nil {
					t.Fatal(err)
				}
				return g
			},
			want: func(g string) []string { return []string{textTo(g, parkedUnarchiveNoWorkspace)} }},
		{name: "archive of a parked group", owned: true, archived: true},
		{name: "unarchive from a full sync", owned: true, fullSync: true},
		{name: "archive from a full sync", owned: true, archived: true, fullSync: true},
		{name: "unarchive of a claimed group", owned: true,
			setup: func(t *testing.T, s *server, g string, _ []string) string {
				if _, ok, err := claimOldestParked(s.dir, time.Now(), parkedEntry(t, s.dir, g).Community); err != nil || !ok {
					t.Fatalf("claim: %v %v", ok, err)
				}
				return g
			}},
		{name: "unarchive of a claimed group a crash left in the list too", owned: true,
			setup: func(t *testing.T, s *server, g string, _ []string) string {
				if err := parking.SaveClaims(s.dir, []workspaces.ParkedClaim{{ParkedGroup: parkedEntry(t, s.dir, g), Claimed: time.Now()}}); err != nil {
					t.Fatal(err)
				}
				return g
			}},
		{name: "archive of a session group", owned: true, archived: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string { return inSession(t, s, live[0]) },
			want:  func(g string) []string { return []string{textTo(g, sessionArchivedLine)} }},
		{name: "archive of a live worker session's group", owned: true, archived: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string {
				g := inSession(t, s, live[0])
				seenAt(t, s, time.Now())
				return g
			},
			want: func(g string) []string { return []string{textTo(g, sessionArchivedLine)} }},
		// A folder with no stop mark whose session has not been seen for a while is no running
		// session, so the line would tell a lie.
		{name: "archive of a group whose session is not live", owned: true, archived: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string {
				g := inSession(t, s, live[0])
				seenAt(t, s, time.Now().Add(-2*delivery.LiveFor))
				return g
			}},
		// close is refused in an Announcement, so the line would point at a word that does nothing.
		{name: "archive of an Announcement a dispatcher is bound to", owned: true, archived: true,
			setup: func(t *testing.T, s *server, _ string, _ []string) string {
				const announce = "120363000000000778@g.us"
				g := inSession(t, s, announce)
				d := statedir.SessionDir(s.dir, sessionGroupNo)
				if err := statedir.WriteFile(filepath.Join(d, "workspace"), parkTestWorkspace+"\n"); err != nil {
					t.Fatal(err)
				}
				if err := statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n"); err != nil {
					t.Fatal(err)
				}
				seenAt(t, s, time.Now())
				if _, err := workspaces.Update(s.dir, parkTestWorkspace, func(cur *workspaces.Workspace) {
					cur.Announcement, cur.DispatcherSession = announce, sessionGroupNo
				}); err != nil {
					t.Fatal(err)
				}
				if delivery.ReadSessions(s.dir, time.Now()).Announcement[announce] != sessionGroupNo {
					t.Fatal("the rig did not bind the Announcement")
				}
				return g
			}},
		{name: "unarchive of a session group", owned: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string { return inSession(t, s, live[0]) }},
		{name: "archive of a session group from a full sync", owned: true, archived: true, fullSync: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string { return inSession(t, s, live[0]) }},
		{name: "archive of a session group whose session is closing", owned: true, archived: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string {
				g := inSession(t, s, live[0])
				if err := os.WriteFile(filepath.Join(statedir.SessionDir(s.dir, sessionGroupNo), "stop"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return g
			}},
		{name: "archive of a session group a park is dressing", owned: true, archived: true,
			setup: func(t *testing.T, s *server, _ string, live []string) string {
				s.parkDressing = map[string]bool{live[0]: true}
				return inSession(t, s, live[0])
			}},
		{name: "archive of a parked group a session folder still names", owned: true, archived: true,
			setup: func(t *testing.T, s *server, g string, _ []string) string { return inSession(t, s, g) }},
		{name: "archive of a claimed group a session folder names", owned: true, archived: true,
			setup: func(t *testing.T, s *server, g string, _ []string) string {
				if _, ok, err := claimOldestParked(s.dir, time.Now(), parkedEntry(t, s.dir, g).Community); err != nil || !ok {
					t.Fatalf("claim: %v %v", ok, err)
				}
				return inSession(t, s, g)
			}},
		{name: "archive of a group walkie does not know", owned: true, archived: true,
			setup: func(_ *testing.T, _ *server, _ string, _ []string) string { return "120363000000000777@g.us" }},
		{name: "unarchive of a group walkie does not know", owned: true,
			setup: func(_ *testing.T, _ *server, _ string, _ []string) string { return "120363000000000777@g.us" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, wa, g, live := unarchiveRig(t, c.owned)
			chat := g
			if c.setup != nil {
				chat = c.setup(t, s, g, live)
			}
			list, _ := parking.LoadParked(s.dir)
			claims, _ := workspaces.LoadClaims(s.dir)
			archiveChange(t, s, chat, c.archived, c.fullSync)
			var want []string
			if c.want != nil {
				want = c.want(chat)
			}
			if c.note {
				want = []string{textTo(chat, unarchiveNote(t, s))}
			}
			if got := parkedTexts(wa); !slices.Equal(got, want) {
				t.Fatalf("sent %q, want %q", got, want)
			}
			after, _ := parking.LoadParked(s.dir)
			afterClaims, _ := workspaces.LoadClaims(s.dir)
			if !slices.Equal(after, list) || !slices.EqualFunc(afterClaims, claims, func(a, b workspaces.ParkedClaim) bool { return a.ID == b.ID && a.Claimed.Equal(b.Claimed) }) {
				t.Fatalf("parked %v claims %v, want %v and %v as before", after, afterClaims, list, claims)
			}
			if n := s.out.Count(chat); n != 0 {
				t.Fatalf("%d messages wait in the outbox", n)
			}
		})
	}
}

// A parked group archived on the phone is in Archived now, so it owes no archive. The mark
// goes with no call to WhatsApp and no message.
func TestArchiveOfAParkedGroupClearsItsOwedArchive(t *testing.T) {
	s, wa, g, _ := unarchiveRig(t, true)
	e := parkedEntry(t, s.dir, g)
	e.ArchiveOwed = true
	if err := parking.SaveParked(s.dir, []workspaces.ParkedGroup{e}); err != nil {
		t.Fatal(err)
	}
	wa.mu.Lock()
	wa.calls = nil
	wa.mu.Unlock()
	archiveChange(t, s, g, true, false)
	if parkedEntry(t, s.dir, g).ArchiveOwed {
		t.Fatal("the group still owes an archive after the phone archived it")
	}
	wa.mu.Lock()
	calls := slices.Clone(wa.calls)
	wa.mu.Unlock()
	if len(calls) != 0 || len(parkedTexts(wa)) != 0 {
		t.Fatalf("clearing the mark reached WhatsApp: calls %v, texts %v", calls, parkedTexts(wa))
	}
}

// The phone can unarchive a group many times, and each time is a new hand action.
func TestEachUnarchiveOfAParkedGroupGetsItsOwnLine(t *testing.T) {
	s, wa, g, _ := unarchiveRig(t, true)
	archiveChange(t, s, g, false, false)
	archiveChange(t, s, g, true, false)
	archiveChange(t, s, g, false, false)
	want := []string{textTo(g, unarchiveNote(t, s)), textTo(g, unarchiveNote(t, s))}
	if got := parkedTexts(wa); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

// With no send slot free the line is skipped and logged, and nothing waits for later.
func TestUnarchiveWithNoSlotSendsNothingAndQueuesNothing(t *testing.T) {
	s, wa, g, _ := unarchiveRig(t, true)
	s.limit = delivery.NewLimiter(0, 20, 60)
	log := stderrOf(t, func() { archiveChange(t, s, g, false, false) })
	if got := parkedTexts(wa); len(got) != 0 {
		t.Fatalf("sent %q with no slot free", got)
	}
	if !strings.Contains(log, g) {
		t.Fatalf("the log does not name the skipped line: %q", log)
	}
	if n := s.out.Count(g); n != 0 {
		t.Fatalf("%d messages wait in the outbox", n)
	}
	if !slices.Contains(parkedIDs(t, s.dir), g) {
		t.Fatal("the group left the parked list")
	}
}

// When walkie cannot read what it keeps, it cannot tell which line is true, so it sends none.
func TestUnarchiveWithUnreadableRecordsSendsNothing(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(t *testing.T, s *server)
	}{
		{"the parked list", func(t *testing.T, s *server) {
			if err := os.WriteFile(filepath.Join(s.dir, parking.ParkedGroupsFile), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"the claims", func(t *testing.T, s *server) {
			if err := os.WriteFile(filepath.Join(s.dir, workspaces.ParkedClaimsFile), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a workspace record", func(t *testing.T, s *server) {
			if err := os.WriteFile(filepath.Join(s.dir, workspaces.DirName, otherWorkspace+".json"), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The workspace owns no community here, so only a record that cannot be read could
			// make the question true. walkie must not guess.
			s, wa, g, _ := unarchiveRig(t, false)
			c.spoil(t, s)
			log := stderrOf(t, func() { archiveChange(t, s, g, false, false) })
			if got := parkedTexts(wa); len(got) != 0 {
				t.Fatalf("sent %q with %s unreadable", got, c.name)
			}
			if !strings.Contains(log, "walkie: unarchive") {
				t.Fatalf("the log does not say why nothing was sent: %q", log)
			}
		})
	}
}

// An archived session group hears once that its session runs on, and nothing about the
// session changes. The line's id is listed for the session first, so its echo is no order.
func TestArchiveOfASessionGroupEndsNothing(t *testing.T) {
	s, wa, _, live := unarchiveRig(t, true)
	g := inSession(t, s, live[0])
	d := statedir.SessionDir(s.dir, sessionGroupNo)
	groupsBefore, _ := os.ReadFile(filepath.Join(s.dir, "groups"))
	wa.mu.Lock()
	idsBefore := len(wa.ids)
	wa.mu.Unlock()
	archiveChange(t, s, g, true, false)
	archiveChange(t, s, g, true, false)
	want := []string{textTo(g, sessionArchivedLine), textTo(g, sessionArchivedLine)}
	if got := parkedTexts(wa); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
	wa.mu.Lock()
	ids := slices.Clone(wa.ids[idsBefore:])
	wa.mu.Unlock()
	if len(ids) != 2 {
		t.Fatalf("ids %v, want one for each line", ids)
	}
	listed := strings.Fields(statedir.SessionFile(d, "sent-ids"))
	for _, id := range ids {
		if !slices.Contains(listed, id) {
			t.Fatalf("id %s is not listed for the session: %v", id, listed)
		}
	}
	entries, err := os.ReadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "group" && e.Name() != "sent-ids" {
			t.Fatalf("the archive line wrote %s into the session folder", e.Name())
		}
	}
	if after, _ := os.ReadFile(filepath.Join(s.dir, "groups")); string(after) != string(groupsBefore) {
		t.Fatalf("state/groups changed: %q, was %q", after, groupsBefore)
	}
	if n := s.out.Count(g); n != 0 {
		t.Fatalf("%d messages wait in the outbox", n)
	}
}

// With no send slot free the archive line is skipped and logged, and nothing waits for later.
func TestArchiveOfASessionGroupWithNoSlotSendsNothing(t *testing.T) {
	s, wa, _, live := unarchiveRig(t, true)
	g := inSession(t, s, live[0])
	s.limit = delivery.NewLimiter(0, 20, 60)
	log := stderrOf(t, func() { archiveChange(t, s, g, true, false) })
	if got := parkedTexts(wa); len(got) != 0 {
		t.Fatalf("sent %q with no slot free", got)
	}
	if !strings.Contains(log, g) {
		t.Fatalf("the log does not name the skipped line: %q", log)
	}
	if n := s.out.Count(g); n != 0 {
		t.Fatalf("%d messages wait in the outbox", n)
	}
}

// The phone question, the /start answer and the unarchive note all carry the one launch
// message, so the user reads the same words wherever they are asked.
func TestEveryPlaceSendsTheSameLaunchMessage(t *testing.T) {
	s, wa, w, parked, chat, _ := startRig(t)
	harnesses, err := phonestart.HarnessChoices(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	terminals := phonestart.TerminalChoices(s.dir)
	message := phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), "")
	// The park of the rig sent its own note, which is no part of this check.
	wa.mu.Lock()
	wa.sent = nil
	wa.mu.Unlock()

	s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: "/start"})
	const phoneGroup = "120363000000000391@g.us"
	user, _ := s.wa.Self()
	s.onJoinedGroup(phoneGroupEvent(phoneGroup, w.Community, user))
	archiveChange(t, s, parked, false, false)

	for _, place := range []struct{ name, chat, want string }{
		{"the /start answer", chat, message},
		{"the phone question", phoneGroup, message},
		{"the unarchive note", parked, parkedUnarchiveQuestion + "\n\n" + message},
	} {
		if got := textsTo(t, s, wa, place.chat); !slices.Equal(got, []string{place.want}) {
			t.Errorf("%s: sent %q, want %q", place.name, got, place.want)
		}
	}
}

// phoneGroupEvent is a group the user just made on the phone in a community.
func phoneGroupEvent(id, community, user string) chatgroups.PhoneGroup {
	return chatgroups.PhoneGroup{ID: id, Type: "new", Senders: []string{"999@lid", user}, Parent: community}
}
