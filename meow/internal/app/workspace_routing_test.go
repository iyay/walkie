package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types/events"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// routedChats is the routing decision for one chat, as the sessions and workspace records on
// disk give it.
func routedChats(t *testing.T, state string, m wire.InMsg) []delivery.Routed {
	t.Helper()
	return delivery.Route(delivery.ReadSessions(state, time.Now()), m)
}

func TestWorkspaceChannelRouting(t *testing.T) {
	const (
		worker      = "120363000000000002@g.us"
		announce    = "120363000000000003@g.us"
		legacy      = "120363000000000004@g.us"
		stranger    = "120363999999999999@g.us"
		workspaceID = "ws_ab12cd34ef56ab78"
	)
	newRig := func(t *testing.T) string {
		t.Helper()
		state := writeSessions(t, time.Now(),
			fakeSession{n: 1, group: worker, workspace: workspaceID},
			fakeSession{n: 2, group: "120363000000000005@g.us", workspace: workspaceID, sent: []string{"OWN1"}, role: "dispatcher"},
			fakeSession{n: 3, group: legacy},
		)
		w := workspaces.Workspace{
			ID: workspaceID, Root: "/tmp/rig", Name: "shop-api", Kind: "dir",
			Community: "120363000000000001@g.us", Announcement: announce,
			Stage: wsops.StageAnnouncement, Groups: []string{worker},
		}
		if err := workspaces.SaveIn(state, w); err != nil {
			t.Fatal(err)
		}
		return state
	}

	t.Run("a registered worker group reaches its session", func(t *testing.T) {
		state := newRig(t)
		got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: worker, ID: "M2", Text: "run the tests"})
		one(t, got, 1, "ORDER", "run the tests")
		// A forwarded message in the same group stays reference material.
		fwd := routedChats(t, state, wire.InMsg{Kind: "message", Chat: worker, ID: "M3", Text: "look", Forwarded: true})
		if len(fwd) != 1 || fwd[0].N != 1 || fwd[0].Kind != "REFERENCE" {
			t.Fatalf("forwarded worker message: %+v", fwd)
		}
	})

	t.Run("an unbound Announcement executes nothing", func(t *testing.T) {
		state := newRig(t)
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: announce, ID: "M4", Text: "ship it"}); len(got) != 0 {
			t.Fatalf("unbound Announcement routed %+v", got)
		}
		// Asking for status there is equally inert.
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: announce, ID: "M5", Text: "?"}); len(got) != 0 {
			t.Fatalf("unbound Announcement status routed %+v", got)
		}
	})

	t.Run("a bound Announcement reaches its dispatcher", func(t *testing.T) {
		state := newRig(t)
		if err := bindDispatcher(state, workspaceID, 2); err != nil {
			t.Fatalf("bind: %v", err)
		}
		got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: announce, ID: "M6", Text: "plan the release"})
		one(t, got, 2, "ORDER", "plan the release")
		// The dispatcher's own outgoing text comes back as an echo, never as an order.
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: announce, ID: "OWN1", Text: "sent by me"}); len(got) != 0 {
			t.Fatalf("Announcement echo routed %+v", got)
		}
		// A reaction on its message still finds the dispatcher.
		react := routedChats(t, state, wire.InMsg{Kind: "reaction", Chat: announce, ID: "R1", Target: "OWN1", Text: "👍"})
		if len(react) != 1 || react[0].N != 2 || react[0].Kind != "REACTION" {
			t.Fatalf("Announcement reaction: %+v", react)
		}
	})

	t.Run("a stale binding grants nothing", func(t *testing.T) {
		state := newRig(t)
		// The record names session 3, which is not bound to this workspace.
		w, err := workspaces.LoadIn(state, workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		w.DispatcherSession = 3
		if err := workspaces.SaveIn(state, w); err != nil {
			t.Fatal(err)
		}
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: announce, ID: "M7", Text: "ship it"}); len(got) != 0 {
			t.Fatalf("stale binding routed %+v", got)
		}
	})

	t.Run("an unregistered group of a bound session stays inert", func(t *testing.T) {
		state := newRig(t)
		// Session 2 is bound to the workspace but its group is not registered there.
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: "120363000000000005@g.us", ID: "M8", Text: "hi"}); len(got) != 0 {
			t.Fatalf("unregistered group routed %+v", got)
		}
	})

	t.Run("another workspace cannot own the same group", func(t *testing.T) {
		state := newRig(t)
		other := workspaces.Workspace{ID: "ws_cd34ef56ab78cd90", Root: "/tmp/other", Name: "other", Kind: "dir", Community: "120363000000000011@g.us", Announcement: "120363000000000012@g.us", Stage: wsops.StageAnnouncement, Groups: []string{worker}}
		if err := workspaces.SaveIn(state, other); err != nil {
			t.Fatal(err)
		}
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: worker, ID: "M9", Text: "hi"}); len(got) != 0 {
			t.Fatalf("shared group routed %+v", got)
		}
		// Routing and the send-target check agree: a chat two workspaces claim is not owned.
		if delivery.ReadSessions(state, time.Now()).Channel[worker] != 0 {
			t.Fatalf("shared group counts as an owned channel")
		}
	})

	t.Run("the read order does not decide a shared group", func(t *testing.T) {
		state := newRig(t)
		// This id sorts before the real workspace's, so the impostor record is read first.
		first := workspaces.Workspace{ID: "ws_00ef56ab78cd90ab", Root: "/tmp/first", Name: "first", Kind: "dir", Community: "120363000000000021@g.us", Announcement: "120363000000000022@g.us", Stage: wsops.StageAnnouncement, Groups: []string{worker}}
		if err := workspaces.SaveIn(state, first); err != nil {
			t.Fatal(err)
		}
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: worker, ID: "M12", Text: "hi"}); len(got) != 0 {
			t.Fatalf("shared group routed %+v", got)
		}
		if delivery.ReadSessions(state, time.Now()).Channel[worker] != 0 {
			t.Fatalf("shared group counts as an owned channel in reverse order")
		}
	})

	t.Run("legacy and unknown chats keep their rules", func(t *testing.T) {
		state := newRig(t)
		got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: legacy, ID: "M10", Text: "old work"})
		one(t, got, 3, "ORDER", "old work")
		if got := routedChats(t, state, wire.InMsg{Kind: "message", Chat: stranger, ID: "M11", Text: "hi"}); len(got) != 0 {
			t.Fatalf("unknown chat routed %+v", got)
		}
	})
}

// One dispatcher per workspace: a second live claim is refused, and a stopped owner can be
// replaced.
func TestWorkspaceDispatcherBinding(t *testing.T) {
	s, _, dir := newTestServer(t)
	ws := savedWorkspace(t, dir, "shop-api")
	for n := 1; n <= 2; n++ {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n"); err != nil {
			t.Fatal(err)
		}
		clienv.TouchSeen(d)
	}
	if r := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}}); !r.OK {
		t.Fatalf("first bind: %+v", r)
	}
	if r := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "2"}}); r.OK {
		t.Fatalf("second live claim accepted: %+v", r)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.DispatcherSession != 1 {
		t.Fatalf("binding became %d", saved.DispatcherSession)
	}
	// A claim on a session bound to another workspace is refused too.
	if r := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "9"}}); r.OK {
		t.Fatalf("unknown session accepted: %+v", r)
	}
}

// A launch that did not wait for its dispatcher, or a closed one that starts again, is marked
// registered by the dispatcher's own bind. Every other stage says something the bind must not
// overwrite.
func TestDispatcherBindMarksAStartedLaunchRegistered(t *testing.T) {
	for stage, want := range map[string]string{"started": "registered", "uncertain": "uncertain", "detached": "registered", "stopped": "stopped", "": ""} {
		s, _, dir := newTestServer(t)
		ws := savedWorkspace(t, dir, "shop-api")
		d := filepath.Join(dir, "sessions", "1")
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
		workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherStage = stage })
		if r := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}}); !r.OK {
			t.Fatalf("bind: %+v", r)
		}
		if got, _ := workspaces.LoadIn(dir, ws.ID); got.DispatcherStage != want {
			t.Fatalf("stage %q became %q, want %q", stage, got.DispatcherStage, want)
		}
	}
}

// annPinRig is a workspace with an Announcement and two dispatcher sessions, 1 and 2, of omp.
func annPinRig(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	ws := savedWorkspace(t, dir, "shop-api")
	ws, _ = workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
		w.Announcement = "120363000000000003@g.us"
		w.Stage = wsops.StageAnnouncement
	})
	for n := 1; n <= 2; n++ {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
		statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
		statedir.WriteFile(filepath.Join(d, "harness"), "OMP\n")
	}
	return s, wa, dir, ws
}

func bindAs(t *testing.T, s *server, ws workspaces.Workspace, n string) {
	t.Helper()
	if r := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": n}}); !r.OK {
		t.Fatalf("bind #%s: %+v", n, r)
	}
}

// A dispatcher's first bind pins which session it is in the Announcement, once. The same
// session binding again sends nothing; another session pins its own line.
func TestDispatcherBindPinsItsSessionOnce(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	bindAs(t, s, ws, "1")
	bindAs(t, s, ws, "1")
	if len(wa.sent) != 2 || wa.sent[0] != annText(dir, ws.Announcement, ws.Name, 1) || !strings.HasPrefix(wa.sent[1], "pin "+ws.Announcement+" ") {
		t.Fatalf("sent %q, want one line and one pin", wa.sent)
	}
	if got, _ := workspaces.LoadIn(dir, ws.ID); got.AnnouncementPin != 1 {
		t.Fatalf("announcementPin %d", got.AnnouncementPin)
	}
	// Session 1 stopped, so session 2 may take the Announcement.
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
	bindAs(t, s, ws, "2")
	if len(wa.sent) != 4 || wa.sent[2] != annText(dir, ws.Announcement, ws.Name, 2) {
		t.Fatalf("sent %q, want a line for session 2", wa.sent)
	}
	if len(wa.secrets) != 0 {
		t.Fatalf("the line carried a message secret")
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "2", "status-id")); !os.IsNotExist(err) {
		t.Fatalf("status-id was written: %v", err)
	}
}

// The role label does not depend on the harness.
func TestDispatcherPinDoesNotNeedAHarness(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness"), "")
	bindAs(t, s, ws, "1")
	if len(wa.sent) == 0 || wa.sent[0] != annText(dir, ws.Announcement, ws.Name, 1) {
		t.Fatalf("sent %q", wa.sent)
	}
}

// A send or pin that fails still binds, records the try, and is not sent again for that session.
func TestDispatcherPinFailureStillBinds(t *testing.T) {
	for name, fail := range map[string]func(*fakeWA){
		"send": func(w *fakeWA) { w.sendErr = errors.New("send refused") },
		"pin":  func(w *fakeWA) { w.pinErr = true },
	} {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, ws := annPinRig(t)
			fail(wa)
			bindAs(t, s, ws, "1")
			wa.sendErr, wa.pinErr = nil, false
			before := len(wa.sent)
			bindAs(t, s, ws, "1")
			if len(wa.sent) != before {
				t.Fatalf("the same session sent again: %q", wa.sent[before:])
			}
			if got, _ := workspaces.LoadIn(dir, ws.ID); got.AnnouncementPin != 1 || got.DispatcherSession != 1 {
				t.Fatalf("record %+v", got)
			}
		})
	}
}

// A workspace bound before this pin existed pins on the next bind of its current dispatcher.
func TestDispatcherPinsAnOlderWorkspaceOnce(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 1 })
	bindAs(t, s, ws, "1")
	if len(wa.sent) != 2 {
		t.Fatalf("sent %q, want the line and its pin", wa.sent)
	}
}

// The pinned line's echo is never an order, and a reaction on it reaches no session.
func TestDispatcherPinLineIsInert(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	bindAs(t, s, ws, "1")
	id := wa.ids[0]
	if got := routedChats(t, dir, wire.InMsg{Kind: "message", Chat: ws.Announcement, ID: id, Text: "Dispatcher 1"}); len(got) != 0 {
		t.Fatalf("echo routed %+v", got)
	}
	if got := routedChats(t, dir, wire.InMsg{Kind: "reaction", Chat: ws.Announcement, ID: "R1", Target: id, Text: "👍"}); len(got) != 0 {
		t.Fatalf("reaction routed %+v", got)
	}
}

func TestRecycledDispatcherNumberGetsItsOwnPin(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	bindAs(t, s, ws, "1")
	if err := cmdline.DetachDispatcher(dir, 1); err != nil {
		t.Fatal(err)
	}
	bindAs(t, s, ws, "1")
	bindAs(t, s, ws, "1")
	if len(wa.sent) != 4 || wa.sent[2] != annText(dir, ws.Announcement, ws.Name, 1) {
		t.Fatalf("new binding inherited old marker: %q", wa.sent)
	}
}

func TestAnnouncementChangeScopesDispatcherPin(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(strconv.FormatBool(changed), func(t *testing.T) {
			s, wa, dir, ws := annPinRig(t)
			bindAs(t, s, ws, "1")
			community := "120363000000000004@g.us"
			announcement := ws.Announcement
			if changed {
				announcement = "120363000000000005@g.us"
			}
			wa.subGroups = map[string][]string{community: {announcement}}
			wa.facts = map[string]wsops.GroupFacts{announcement: {Name: "Announcement", Parent: community, Default: true}}
			ws, _ = workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.Community = community; w.Stage = wsops.StageCommunity })
			if r := provision(s, ws); !r.OK {
				t.Fatalf("provision %+v", r)
			}
			bindAs(t, s, ws, "1")
			bindAs(t, s, ws, "1")
			want := 2
			if changed {
				want = 4
			}
			if len(wa.sent) != want {
				t.Fatalf("calls %q, want %d", wa.sent, want)
			}
			if changed && wa.sent[2] != annText(dir, announcement, ws.Name, 1) {
				t.Fatalf("wrong replacement text %q", wa.sent)
			}
		})
	}
}

func TestDispatcherBindReportsPinOutcome(t *testing.T) {
	for _, tc := range []struct{ name, status, warning string }{
		{"success", "pinned", ""}, {"previous", "previous-attempt", ""}, {"missing", "failed", "Announcement"},
		{"limit", "queued", ""}, {"sent ids", "failed", "sent ids"}, {"quiet ids", "failed", "quiet ids"},
		{"send", "failed", "send"}, {"pin", "text-sent", "pin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, ws := annPinRig(t)
			d := filepath.Join(dir, "sessions", "1")
			switch tc.name {
			case "previous":
				workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.AnnouncementPin = 1 })
			case "missing":
				workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.Announcement = "" })
			case "limit":
				s.limit = delivery.NewLimiter(0, 0, 0)
			case "sent ids":
				os.Mkdir(filepath.Join(d, "sent-ids"), 0700)
			case "quiet ids":
				os.Mkdir(filepath.Join(d, "quiet-ids"), 0700)
			case "send":
				wa.sendErr = errors.New("send refused")
			case "pin":
				wa.pinErr = true
			}
			got := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
			if !got.OK || got.Parts["pin_status"] != tc.status || (tc.warning != "" && !strings.Contains(got.Parts["pin_warning"], tc.warning)) || (tc.warning == "" && got.Parts["pin_warning"] != "") {
				t.Fatalf("outcome %+v, want %s / %s", got, tc.status, tc.warning)
			}
			saved, _ := workspaces.LoadIn(dir, ws.ID)
			if saved.DispatcherSession != 1 {
				t.Fatal("pin failure lost binding")
			}
			// A queued pin is recorded only when it goes up.
			if tc.name != "missing" && tc.name != "limit" && saved.AnnouncementPin != 1 {
				t.Fatal("attempt was not retained")
			}
			before := len(wa.sent)
			again := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
			if !again.OK || len(wa.sent) != before {
				t.Fatal("repeat bind resent a pin")
			}
			if tc.name == "quiet ids" && len(wa.sent) != 0 {
				t.Fatal("sent a message without quiet routing")
			}
		})
	}
}

func TestDispatcherPinLocalFailuresAreReported(t *testing.T) {
	for _, stage := range []string{"load", "record"} {
		t.Run(stage, func(t *testing.T) {
			s, wa, dir, ws := annPinRig(t)
			if stage == "load" {
				ws.ID = "ws_1111111111111111"
			} else {
				path, _ := workspaces.PathIn(dir, ws.ID)
				os.Remove(path + ".lock")
				if err := os.Mkdir(path+".lock", 0700); err != nil {
					t.Fatal(err)
				}
			}
			status, warning := s.pinDispatcher(context.Background(), ws.ID, 1)
			if status != "failed" || !strings.Contains(warning, "Announcement pin "+stage) || len(wa.sent) != 0 {
				t.Fatalf("status=%q warning=%q sent=%v", status, warning, wa.sent)
			}
		})
	}
}

func writeSessions(t *testing.T, now time.Time, ss ...fakeSession) string {
	t.Helper()
	state := t.TempDir()
	for _, s := range ss {
		d := filepath.Join(state, "sessions", strconv.Itoa(s.n))
		os.MkdirAll(d, 0o700)
		os.WriteFile(filepath.Join(d, "seen"), []byte(strconv.FormatInt(now.Add(-s.seenAgo).Unix(), 10)), 0o600)
		ids := ""
		for _, id := range s.sent {
			ids += id + "\n"
		}
		os.WriteFile(filepath.Join(d, "sent-ids"), []byte(ids), 0o600)
		if s.group != "" {
			os.WriteFile(filepath.Join(d, "group"), []byte(s.group+"\n"), 0o600)
		}
		if s.workspace != "" {
			os.WriteFile(filepath.Join(d, "workspace"), []byte(s.workspace+"\n"), 0o600)
		}
		if s.role != "" {
			os.WriteFile(filepath.Join(d, "role"), []byte(s.role+"\n"), 0o600)
		}
		if s.stopped {
			os.WriteFile(filepath.Join(d, "stop"), nil, 0o600)
		}
	}
	return state
}

// fakeSessions writes state/sessions/<n>/ for each session: seen how long ago (or not live
// with stopped), the ids it sent, and its group.
type fakeSession struct {
	n         int
	seenAgo   time.Duration
	stopped   bool
	sent      []string
	group     string
	workspace string
	role      string
}

func one(t *testing.T, got []delivery.Routed, n int, kind, text string) {
	t.Helper()
	if len(got) != 1 || got[0].N != n || got[0].Kind != kind || got[0].Text != text {
		t.Fatalf("want one %d %s %q, got %+v", n, kind, text, got)
	}
}

// dispatcherClick is where a tap on session n's --ask push would take the phone.
func dispatcherClick(t *testing.T, dir string, n int) string {
	t.Helper()
	statedir.WriteFile(filepath.Join(dir, "topic"), "push-topic\n")
	c := &cli{Env: clienv.Env{Dir: dir, Out: &strings.Builder{}, Err: &strings.Builder{}}}
	opt, code := outbound.ParseSend(&c.Env, []string{strconv.Itoa(n), "--ask", "which way?"})
	if code != 0 {
		t.Fatalf("parse: exit %d", code)
	}
	p := outbound.BuildPush(&c.Env, opt, statedir.SessionDir(dir, n))
	if p == nil {
		t.Fatal("no push for the --ask")
	}
	return p.Click
}

// bindAndFinish is a bind the way the daemon serves it: the answer, then the work that waits
// for the answer.
func bindAndFinish(t *testing.T, s *server, ws workspaces.Workspace, n int) daemonapi.Response {
	t.Helper()
	r := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": strconv.Itoa(n)}})
	if !r.OK {
		t.Fatalf("bind #%d: %+v", n, r)
	}
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	return r
}

// inviteLinks counts the link asks that reach WhatsApp, and can make them fail the way a
// rate limit does.
type inviteLinks struct {
	*fakeWA
	calls *int
	fail  bool
}

func (w inviteLinks) InviteLink(ctx context.Context, jid string) (string, error) {
	*w.calls++
	if w.fail {
		return "", errors.New("rate-overlimit")
	}
	return w.fakeWA.InviteLink(ctx, jid)
}

// A tap on a dispatcher's push opens its Announcement, the way a worker's opens its group. A
// link WhatsApp will not give never fails the bind, and the session never keeps the link of
// a chat it is not bound to.
func TestBoundDispatcherPushOpensTheAnnouncement(t *testing.T) {
	cases := map[string]struct {
		old  string
		fail bool
		want string
	}{
		"a new dispatcher":                   {want: "link"},
		"a worker turned dispatcher":         {old: "https://chat.whatsapp.com/OLDWORKERGROUP", want: "link"},
		"a worker turned dispatcher refused": {old: "https://chat.whatsapp.com/OLDWORKERGROUP", fail: true, want: "whatsapp://"},
		"a new dispatcher refused":           {fail: true, want: "whatsapp://"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, ws := annPinRig(t)
			calls := 0
			s.wa = inviteLinks{fakeWA: wa, calls: &calls, fail: c.fail}
			want := c.want
			if want == "link" {
				want, _ = wa.InviteLink(context.Background(), ws.Announcement)
			}
			d := statedir.SessionDir(dir, 1)
			statedir.WriteFile(filepath.Join(d, "group"), ws.Announcement+"\n")
			if c.old != "" {
				statedir.WriteFile(filepath.Join(d, "link"), c.old+"\n")
			}
			if r := bindAndFinish(t, s, ws, 1); r.Parts["pin_warning"] != "" {
				t.Fatalf("bind: %+v", r)
			}
			if got := dispatcherClick(t, dir, 1); got != want {
				t.Fatalf("push opens %q, want %q", got, want)
			}
			if calls != 1 {
				t.Fatalf("%d link asks, want 1", calls)
			}
			// The push itself never asks WhatsApp for a link.
			dispatcherClick(t, dir, 1)
			if calls != 1 {
				t.Fatalf("a push asked for a link: %d asks", calls)
			}
		})
	}
}

// A dispatcher that another session replaced loses the link, and a link asked for a binding
// that moved while the ask ran never lands.
func TestDispatcherLinkFollowsTheBinding(t *testing.T) {
	t.Run("replaced", func(t *testing.T) {
		s, wa, dir, ws := annPinRig(t)
		bindAndFinish(t, s, ws, 1)
		// The first dispatcher is down, so the second may bind.
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "stop"), "")
		bindAndFinish(t, s, ws, 2)
		want, _ := wa.InviteLink(context.Background(), ws.Announcement)
		if got := dispatcherClick(t, dir, 1); got != "whatsapp://" {
			t.Fatalf("replaced #1 opens %q", got)
		}
		if got := dispatcherClick(t, dir, 2); got != want {
			t.Fatalf("#2 opens %q, want %q", got, want)
		}
	})
	t.Run("moved during the ask", func(t *testing.T) {
		s, _, dir, ws := annPinRig(t)
		first := s.handle(wire.Request{Cmd: "workspacebind", To: ws.ID, Parts: map[string]string{"session": "1"}})
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "stop"), "")
		bindAndFinish(t, s, ws, 2)
		first.AfterAnswer()
		if got := dispatcherClick(t, dir, 1); got != "whatsapp://" {
			t.Fatalf("#1 kept a link after the binding moved: %q", got)
		}
	})
}

// boundBefore binds session 1 the way a walkie without saved links left it: bound, in the
// Announcement, with no link file.
func boundBefore(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace) {
	t.Helper()
	s, wa, dir, ws := annPinRig(t)
	ws, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 1 })
	if err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "group"), ws.Announcement+"\n")
	return s, wa, dir, ws
}

// A dispatcher bound before links were saved gets one once WhatsApp connects, asked at most
// once a daemon run. A dispatcher folder that is no longer bound loses its link.
func TestConnectGivesBoundDispatchersTheirLink(t *testing.T) {
	t.Run("on connect", func(t *testing.T) {
		s, wa, dir, ws := boundBefore(t)
		want, _ := wa.InviteLink(context.Background(), ws.Announcement)
		eventHandler(s, nil, newInbound(), newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))(&events.Connected{})
		deadline := time.Now().Add(5 * time.Second)
		for dispatcherClick(t, dir, 1) != want {
			if time.Now().After(deadline) {
				t.Fatalf("push still opens %q after connect, want %q", dispatcherClick(t, dir, 1), want)
			}
			time.Sleep(10 * time.Millisecond)
		}
		// The connect also started AfterConnect. It takes one lock, so a second run here waits
		// for it, and nothing writes in the folder while the test cleans it up.
		wsops.AfterConnect(s.wa, s.dir)
	})
	t.Run("a stale link from before", func(t *testing.T) {
		s, wa, dir, ws := boundBefore(t)
		// A worker turned dispatcher on an older walkie kept its worker group's link.
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "link"), "https://chat.whatsapp.com/OLDWORKERGROUP\n")
		want, _ := wa.InviteLink(context.Background(), ws.Announcement)
		s.fillDispatcherLinks(&dispatcherLinkTries{})
		if got := dispatcherClick(t, dir, 1); got != want {
			t.Fatalf("push opens %q, want %q", got, want)
		}
	})
	t.Run("once a run", func(t *testing.T) {
		s, wa, dir, _ := boundBefore(t)
		calls := 0
		s.wa = inviteLinks{fakeWA: wa, calls: &calls, fail: true}
		run := &dispatcherLinkTries{}
		s.fillDispatcherLinks(run)
		s.fillDispatcherLinks(run)
		if calls != 1 || dispatcherClick(t, dir, 1) != "whatsapp://" {
			t.Fatalf("%d asks in one run, want 1", calls)
		}
		s.fillDispatcherLinks(&dispatcherLinkTries{})
		if calls != 2 {
			t.Fatalf("%d asks after a new run, want 2", calls)
		}
	})
	t.Run("no longer bound", func(t *testing.T) {
		s, _, dir, _ := boundBefore(t)
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 2), "link"), "https://chat.whatsapp.com/OLDANNOUNCEMENT\n")
		s.fillDispatcherLinks(&dispatcherLinkTries{})
		if got := dispatcherClick(t, dir, 2); got != "whatsapp://" {
			t.Fatalf("unbound #2 opens %q", got)
		}
	})
}
