package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// parkedSendRig is a test server with one parked group in a community, two session groups
// and a fresh limiter, so a test counts only its own slots. The session groups are made
// before the park, since a group asked for while one is parked would take that group.
func parkedSendRig(t *testing.T) (*server, *fakeWA, string, []string) {
	t.Helper()
	s, wa, _, g := parkGroupRig(t)
	live := []string{makeGroup(t, s, "@8"), makeGroup(t, s, "@9")}
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park: %+v", r)
	}
	s.limit = delivery.NewLimiter(60, 20, 60)
	wa.mu.Lock()
	wa.sent = nil
	wa.mu.Unlock()
	return s, wa, g, live
}

// sendParkedNow calls sendParked the way its callers do, with parkMu held.
func sendParkedNow(s *server, to string, kind parking.ParkedKind, text string) error {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	return s.sendParked(context.Background(), to, kind, text)
}

func parkedTexts(wa *fakeWA) []string {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	var texts []string
	for _, m := range wa.sent {
		if strings.HasPrefix(m, "text ") {
			texts = append(texts, m)
		}
	}
	return texts
}

func TestSendParkedSendsTheThreeKindsWithOneSlotEach(t *testing.T) {
	s, wa, g, _ := parkedSendRig(t)
	for _, kind := range []parking.ParkedKind{parking.ParkedNoteKind, parking.ParkedUnarchiveKind, parking.ParkedStartKind} {
		if err := sendParkedNow(s, g, kind, "line"); err != nil {
			t.Fatalf("kind %d: %v", kind, err)
		}
	}
	if got := parkedTexts(wa); len(got) != 3 {
		t.Fatalf("sent %v, want three texts", got)
	}
	if _, inGroup := s.limit.Used(time.Now(), g); inGroup != 3 {
		t.Fatalf("slots used in the group = %d, want 3", inGroup)
	}
}

// Only a parked group, or one being dressed right now, and only the three kinds get through.
func TestSendParkedRefusesWhatItMayNotSend(t *testing.T) {
	s, wa, g, live := parkedSendRig(t)
	cases := []struct {
		name string
		to   string
		kind parking.ParkedKind
	}{
		{"a session group", live[0], parking.ParkedNoteKind},
		{"a group walkie never saw", "120363000000000777@g.us", parking.ParkedNoteKind},
		{"an empty id", "", parking.ParkedNoteKind},
		{"no kind", g, 0},
		{"a kind past the three", g, parking.ParkedStartKind + 1},
		{"a negative kind", g, -1},
	}
	for _, c := range cases {
		if err := sendParkedNow(s, c.to, c.kind, "line"); err == nil {
			t.Fatalf("%s: the send was not refused", c.name)
		}
	}
	if got := parkedTexts(wa); len(got) != 0 {
		t.Fatalf("a refused send went out: %v", got)
	}
	if hour, _ := s.limit.Used(time.Now(), g); hour != 0 {
		t.Fatalf("a refused send took %d slots", hour)
	}
	// The mark of a group being dressed goes when the dress ends, so it cannot open the door later.
	other := live[1]
	s.parkMu.Lock()
	s.dressParked(context.Background(), other, "", "", "", 3)
	s.parkMu.Unlock()
	if err := sendParkedNow(s, other, parking.ParkedNoteKind, "line"); err == nil {
		t.Fatal("a group whose dress ended, and that is not parked, got a message")
	}
}

// With no slot free the message is skipped and logged, and nothing waits in the outbox.
func TestSendParkedWithNoSlotSendsNothingAndQueuesNothing(t *testing.T) {
	s, wa, g, _ := parkedSendRig(t)
	s.limit = delivery.NewLimiter(1, 20, 60)
	if err := sendParkedNow(s, g, parking.ParkedNoteKind, "first"); err != nil {
		t.Fatal(err)
	}
	var err error
	log := stderrOf(t, func() { err = sendParkedNow(s, g, parking.ParkedNoteKind, "second") })
	if err == nil {
		t.Fatal("a send with no slot did not say so")
	}
	if !strings.Contains(log, "no slot") || !strings.Contains(log, g) {
		t.Fatalf("the log does not name the skipped message: %q", log)
	}
	if got := parkedTexts(wa); len(got) != 1 {
		t.Fatalf("sent %v, want only the first", got)
	}
	if n := s.out.Count(g); n != 0 {
		t.Fatalf("%d messages wait in the outbox for a parked group", n)
	}
}

// Every other way out refuses a parked group, so sendParked stays its only door. It still
// does when a park could not save its records and state/groups and the workspace name it.
func TestOtherSendPathsRefuseAParkedGroup(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "parked", true: "parked and still recorded"}[stale], func(t *testing.T) {
			s, wa, g, _ := parkedSendRig(t)
			if stale {
				staleParkRecords(t, s.dir, g)
			}
			// A session folder a failed close left still names the group, for the pin below.
			writeSessionGroup(t, s.dir, 1, g)
			doc := filepath.Join(t.TempDir(), "a.txt")
			if err := os.WriteFile(doc, []byte("notes"), 0o600); err != nil {
				t.Fatal(err)
			}
			// A picture and a file share one gate, so the file stands for both.
			for _, c := range []struct {
				r    wire.Request
				want string
			}{
				{wire.Request{Cmd: "send", To: g, Text: "hello"}, "target not allowed"},
				{wire.Request{Cmd: "senddoc", To: g, File: doc}, "target not allowed"},
				{wire.Request{Cmd: "markunread", To: g, Text: "m1"}, "not a group walkie made"},
				{wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"task": "build"}}, "owned group"},
			} {
				if got := s.handle(c.r); got.OK || !strings.Contains(got.Error, c.want) {
					t.Fatalf("%s to a parked group = %+v, want refused with %q", c.r.Cmd, got, c.want)
				}
			}
			// A file that cannot go now would wait in the outbox before its upload, so the
			// fast path that queues it refuses a parked group too.
			s.limit = delivery.NewLimiter(60, 20, 1)
			s.limit.Allow(time.Now(), g)
			if _, _, queued := s.queueFileIfWaiting(wire.Request{Cmd: "senddoc", To: g, File: doc}); queued {
				t.Fatal("a file for a parked group was queued")
			}
			// A notice waits in the outbox; the loop sets it aside and never sends it.
			s.queueNotice(g, "a notice", time.Now())
			s.sendNext(time.Now())
			wa.mu.Lock()
			defer wa.mu.Unlock()
			if len(wa.sent) != 0 || len(wa.docIDs) != 0 {
				t.Fatalf("something reached a parked group: sent %v docs %v", wa.sent, wa.docIDs)
			}
			if n := s.out.Count(g); n != 0 {
				t.Fatalf("%d sends wait in the outbox for a parked group", n)
			}
		})
	}
}

// A parked list nobody can read proves nothing, so a session group gets its sends and its
// messages the way it did before groups were parked.
func TestUnreadableParkedListKeepsTodaysAnswers(t *testing.T) {
	s, wa, _, live := parkedSendRig(t)
	if err := os.WriteFile(filepath.Join(s.dir, parking.ParkedGroupsFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "send", To: live[0], Text: "hello"}); !r.OK {
		t.Fatalf("send to a session group: %+v", r)
	}
	s.onMessage(wire.InMsg{Chat: live[0], ID: "KEPT1", Text: "build it"})
	if b, _ := os.ReadFile(filepath.Join(s.dir, "inbox.jsonl")); !strings.Contains(string(b), "KEPT1") {
		t.Fatalf("a message in a session group was dropped: %q", b)
	}
	if got := parkedTexts(wa); !slices.Contains(got, "text "+live[0]+" hello") {
		t.Fatalf("sent %v, want hello", got)
	}
}

// echoWA hands the first text it sends back to onMessage at once, the way WhatsApp sends
// the daemon an echo of its own group message while the send still runs. Only the first one
// comes back: a later text may go out while s.mu is held, and a real echo arrives on its own
// worker after that, so handing it back here would lock the test.
type echoWA struct {
	*fakeWA
	s      *server
	echoed *bool
}

func (w echoWA) echo(to, id, text string) {
	if *w.echoed {
		return
	}
	*w.echoed = true
	w.s.onMessage(wire.InMsg{Kind: "message", Chat: to, ID: id, Text: text, Time: time.Now().Unix()})
}

func (w echoWA) SendText(ctx context.Context, to, text string) (string, error) {
	id, err := w.fakeWA.SendText(ctx, to, text)
	w.echo(to, id, text)
	return id, err
}

func (w echoWA) SendTextID(ctx context.Context, to, text, id string) (string, error) {
	got, err := w.fakeWA.SendTextID(ctx, to, text, id)
	w.echo(to, id, text)
	return got, err
}

// closingSession writes session 7 the way a close leaves it while the park runs: it still
// names the group and holds stop.
func closingSession(t *testing.T, dir, g string) string {
	t.Helper()
	sd := filepath.Join(dir, "sessions", "7")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"group": g + "\n", "workspace": parkTestWorkspace + "\n", "stop": ""} {
		if err := os.WriteFile(filepath.Join(sd, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return sd
}

// The note goes out while the closing session still names the group. Its echo must not reach
// that session as an order, or the paused-session notice would be a second text in the chat.
func TestParkedNoteEchoIsNoOrderForTheClosingSession(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	sd := closingSession(t, dir, g)
	s.wa = echoWA{fakeWA: wa, s: s, echoed: new(bool)}
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park: %+v", r)
	}
	if got, want := parkedTexts(wa), []string{"text " + g + " " + parkedNote}; !slices.Equal(got, want) {
		t.Fatalf("texts in the parked group = %v, want only the note", got)
	}
	if b, err := os.ReadFile(delivery.QueuePath(s.dir, 7)); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		t.Fatalf("the note's echo reached the session queue: %s", b)
	}
	if told := statedir.SessionFile(sd, pauseToldFile); told != "" {
		t.Fatalf("the note's echo was told it reached a paused session: %q", told)
	}
}

// A note whose id cannot be listed for the session would come back as an order, so it is
// not sent at all, and it uses no send slot.
func TestSendParkedSendsNothingWhenItsIDCannotBeListed(t *testing.T) {
	s, wa, g, _ := parkedSendRig(t)
	sd := closingSession(t, s.dir, g)
	// A folder where the id list should be makes the list impossible to write.
	if err := os.MkdirAll(filepath.Join(sd, "sent-ids"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sendParkedNow(s, g, parking.ParkedNoteKind, "line"); err == nil {
		t.Fatal("sendParked sent with no id listed for the session")
	}
	if got := parkedTexts(wa); len(got) != 0 {
		t.Fatalf("sent %v, want nothing", got)
	}
	if _, inGroup := s.limit.Used(time.Now(), g); inGroup != 0 {
		t.Fatalf("slots used in the group = %d, want 0", inGroup)
	}
}

// A person about to type /start in a free group should see which project it is for. The note
// names the workspace only when one owns the group's community; otherwise it keeps the old
// first sentence, so it never names a wrong workspace.
func TestParkedNoteNamesTheWorkspaceOfItsCommunity(t *testing.T) {
	dir := t.TempDir()
	const community = "120363000000000901@g.us"
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: "ws_0000000a000000b1", Root: "/repo", Name: "skills", Kind: "git", Community: community}); err != nil {
		t.Fatal(err)
	}
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: "ws_0000000a000000b2", Root: "/other", Name: "other", Kind: "git"}); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, workspaces.DirName, "ws_0000000a000000b3.json")
	if err := os.WriteFile(broken, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	named := strings.Replace(parkedNote, "This group is free.", "This group is free for the `skills` workspace.", 1)
	for _, c := range []struct {
		name, community, want string
	}{
		{"a workspace owns the community", community, named},
		{"the shared community no workspace owns", "120363000000000902@g.us", parkedNote},
		{"a group in no community", "", parkedNote},
	} {
		if got := parkedNoteFor(dir, c.community); got != c.want {
			t.Errorf("%s: note %q, want %q", c.name, got, c.want)
		}
	}
	if got := parkedNoteFor(filepath.Join(dir, "missing"), community); got != parkedNote {
		t.Errorf("unreadable workspace records: note %q, want the old note", got)
	}
}
