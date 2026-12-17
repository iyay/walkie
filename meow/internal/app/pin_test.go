package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

type repoPinWA struct {
	*fakeWA
	idsFile  string
	textID   string
	pinnedID string
	sendErr  error
	pinErr   error
	onSend   func(context.Context) error
	// onNewID runs each time an id is made, which comes before the ids are saved and sent.
	// A test can make the work before the send slow with it.
	onNewID func()
}

func (w *repoPinWA) NewID() string {
	if w.onNewID != nil {
		w.onNewID()
	}
	return w.fakeWA.NewID()
}

func TestRepoPinPayload(t *testing.T) {
	j := types.JID{User: "120363000000000001", Server: types.GroupServer}
	m := repoPinMessage(j, "62800000001@s.whatsapp.net", "REPO_MESSAGE")
	p := m.GetPinInChatMessage()
	if p == nil || p.GetType() != waE2E.PinInChatMessage_PIN_FOR_ALL {
		t.Fatal("payload does not pin a message for the group")
	}
	k := p.GetKey()
	if k.GetRemoteJID() != "120363000000000001@g.us" || k.GetID() != "REPO_MESSAGE" || !k.GetFromMe() || k.GetParticipant() != "62800000001@s.whatsapp.net" {
		t.Fatalf("wrong pinned message key: %+v", k)
	}
	if p.GetSenderTimestampMS() == 0 || m.GetMessageContextInfo().GetMessageAddOnDurationInSecs() == 0 || m.GetConversation() != "" {
		t.Fatal("pin payload lacks its timestamp/duration or sends extra chat text")
	}
}

func (w *repoPinWA) registered(id string) error {
	b, err := os.ReadFile(w.idsFile)
	if err != nil || id == "" || !strings.Contains("\n"+string(b), "\n"+id+"\n") {
		return fmt.Errorf("outbound ID was not registered before send: %s", id)
	}
	return nil
}

func (w *repoPinWA) SendTextID(ctx context.Context, to, text, id string) (string, error) {
	if err := w.registered(id); err != nil {
		return "", err
	}
	w.textID = id
	if w.onSend != nil {
		if err := w.onSend(ctx); err != nil {
			return "", err
		}
	}
	w.fakeWA.SendText(ctx, to, text)
	return id, w.sendErr
}

func (w *repoPinWA) PinMessage(_ context.Context, to, msgID, id string) error {
	if err := w.registered(id); err != nil {
		return err
	}
	w.pinnedID = msgID
	w.sent = append(w.sent, "pin "+to)
	return w.pinErr
}

// status asks for the pin with the given parts and reads back what walkie stored.
func status(s *server, parts map[string]string) daemonapi.Response {
	return s.handle(wire.Request{Cmd: "status", To: "1", Parts: parts})
}

func stored(t *testing.T, dir, part string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "sessions", "1", "status-"+part))
	return string(b)
}

func TestStatusFirstCallPinsIdentityAndHelp(t *testing.T) {
	s, w, g := repoPinServer(t)
	r := status(s, map[string]string{"mark": "💤", "repo": "Codex • shop-api"})
	if !r.OK {
		t.Fatalf("first status: %+v", r)
	}
	if len(w.sent) != 2 || w.sent[0] != "text "+g+" Codex • shop-api\n\nReply in this group to give instructions.\nSend ? to check status." || w.sent[1] != "pin "+g {
		t.Fatalf("first status sent %q", w.sent)
	}
	if r.ID == "" || r.ID != w.textID || w.pinnedID != r.ID || stored(t, s.dir, "id") != r.ID {
		t.Fatalf("pin id: response %q sent %q pinned %q stored %q", r.ID, w.textID, w.pinnedID, stored(t, s.dir, "id"))
	}
	if stored(t, s.dir, "mark") != "💤" || stored(t, s.dir, "repo") != "Codex • shop-api" || stored(t, s.dir, "task") != "" {
		t.Fatal("parts not stored")
	}
}

func TestStatusWithNoRepoPinsNothing(t *testing.T) {
	s, w, _ := repoPinServer(t)
	r := status(s, map[string]string{"mark": "💤"})
	if !r.OK || len(w.sent) != 0 || stored(t, s.dir, "id") != "" || stored(t, s.dir, "mark") != "💤" {
		t.Fatalf("no repo: %+v sent %q", r, w.sent)
	}
}

func TestStatusLaterChangesOnlySaveTheirParts(t *testing.T) {
	for _, parts := range []map[string]string{
		{"mark": "💭"},
		{"task": "Send Id Fix"},
		{"repo": "other/repo"},
	} {
		s, w, _ := repoPinServer(t)
		first := status(s, map[string]string{"mark": "💤", "repo": "skills/walkie"})
		w.sent = nil
		// A later change must not even ask for a rate-limit slot.
		s.limit = delivery.NewLimiter(60, 0, 60)
		r := status(s, parts)
		if !r.OK || len(w.sent) != 0 || stored(t, s.dir, "id") != first.ID {
			t.Fatalf("change %v: %+v sent %q", parts, r, w.sent)
		}
		for k, v := range parts {
			if stored(t, s.dir, k) != v {
				t.Fatalf("change %v: %s not saved", parts, k)
			}
		}
	}
}

func TestStatusFirstPinFailureComesBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(w *repoPinWA)
	}{
		{"send", func(w *repoPinWA) { w.sendErr = errors.New("down") }},
		{"pin", func(w *repoPinWA) { w.pinErr = errors.New("down") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w, _ := repoPinServer(t)
			tc.set(w)
			if r := status(s, map[string]string{"mark": "💤", "repo": "r"}); r.OK || r.Error == "" {
				t.Fatalf("failed %s reported ok: %+v", tc.name, r)
			}
			// A failed send must leave no id, so the next call with a repo can still pin.
			if tc.name == "send" && stored(t, s.dir, "id") != "" {
				t.Fatalf("failed send saved an id: %q", stored(t, s.dir, "id"))
			}
		})
	}
}

func TestStatusRefusesBadInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		to    string
		parts map[string]string
		want  string
	}{
		{"line break", "1", map[string]string{"task": "a\nb"}, "one line"},
		{"line separator", "1", map[string]string{"repo": "a\u2028b"}, "one line"},
		{"unknown part", "1", map[string]string{"colour": "red"}, "unknown part"},
		{"no parts", "1", nil, "needs a part"},
		{"bad session", "100", map[string]string{"mark": "💤"}, "session number"},
		{"no group", "99", map[string]string{"mark": "💤"}, "owned group"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w, _ := repoPinServer(t)
			r := s.handle(wire.Request{Cmd: "status", To: tc.to, Parts: tc.parts})
			if r.OK || !strings.Contains(r.Error, tc.want) || len(w.sent) != 0 || stored(t, s.dir, "mark") != "" {
				t.Fatalf("bad input: %+v sent %q", r, w.sent)
			}
		})
	}
}

func TestStatusIDIsRegisteredBeforeWhatsApp(t *testing.T) {
	s, w, g := repoPinServer(t)
	w.onSend = func(context.Context) error {
		b, err := os.ReadFile(w.idsFile)
		if err != nil {
			return err
		}
		for _, id := range strings.Fields(string(b)) {
			if got := delivery.Route(delivery.ReadSessions(s.dir, time.Now()), wire.InMsg{Kind: "message", Chat: g, ID: id, Text: "x"}); len(got) != 0 {
				return fmt.Errorf("echo routed: %+v", got)
			}
		}
		if len(strings.Fields(string(b))) != 2 {
			return fmt.Errorf("both ids must be saved first: %q", b)
		}
		return nil
	}
	if r := status(s, map[string]string{"mark": "💤", "repo": "r"}); !r.OK {
		t.Fatalf("status: %+v", r)
	}
}

func TestPinrepoIsGone(t *testing.T) {
	s, w, _ := repoPinServer(t)
	if r := s.handle(wire.Request{Cmd: "pinrepo", To: "1", Text: "repo"}); r.OK || len(w.sent) != 0 {
		t.Fatalf("pinrepo still works: %+v", r)
	}
}

func repoPinServer(t *testing.T) (*server, *repoPinWA, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "CC - task")
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte(g), 0600); err != nil {
		t.Fatal(err)
	}
	w := &repoPinWA{fakeWA: wa, idsFile: filepath.Join(d, "sent-ids")}
	s.wa = w
	return s, w, g
}

// TestStatusPinProject checks the start's one pin end to end: it names the harness and the full
// project, it is sent once, and no later command edits or replaces it.
func TestStatusPinProject(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	// The agent runs in a Rex block, so the pin says Rex. The other terminals are cleared, since
	// the innermost one would win.
	for _, k := range []string{"TMUX_PANE", "HERDR_PANE_ID", "HC_TERMINAL_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("REX_SESSION", "session:1")
	t.Setenv("REX_BLOCK", "block:1")
	// A start looks for the agent's process above this one, and asks which app it runs in. The
	// test brings a process table of its own, with no app in it, so only the pane can answer and
	// the result is the same in an agent session, in a plain terminal and on a CI runner.
	claudeUnderShell(t, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))

	if n := startSession(t, dir, "work"); n != "1" {
		t.Fatalf("start printed %q", n)
	}
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	var texts []string
	for _, line := range wa.sent {
		if strings.HasPrefix(line, "text ") {
			texts = append(texts, line)
		}
	}
	want := launcher.PinText(1, strings.TrimSpace(readSessionFile(t, dir, 1, "name")), "Claude Code", "shop-api", "Rex", pinDirHere(t), pinBranch(t), "unknown")
	if len(texts) != 1 || texts[0] != "text "+group+" "+want {
		t.Fatalf("pinned %q, want %q", wa.sent, want)
	}
	pinID := strings.TrimSpace(readSessionFile(t, dir, 1, "status-id"))
	if pinID == "" {
		t.Fatal("the pin id was not saved")
	}
	// The start keeps what it pinned, so a later /new pin says the same.
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "runs-in")); got != "Rex" {
		t.Fatalf("runs-in = %q, want Rex", got)
	}

	// A start outside Git still pins, with the caller's folder as the project.
	outside := filepath.Join(t.TempDir(), "acme")
	if err := os.MkdirAll(outside, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(outside)
	if n := startSession(t, dir, "x"); n != "2" {
		t.Fatalf("the outside start printed %q", n)
	}
	group2 := strings.TrimSpace(readSessionFile(t, dir, 2, "group"))
	want = launcher.PinText(2, strings.TrimSpace(readSessionFile(t, dir, 2, "name")), "Claude Code", "acme", "Rex", pinDirHere(t), "none", "unknown")
	found := false
	for _, line := range wa.sent {
		if line == "text "+group2+" "+want {
			found = true
		}
	}
	if !found {
		t.Fatalf("an outside start pinned %q", wa.sent)
	}
}

// TestWorkspaceRepositoryPins gives a worker group the intro with no harness in it, since its
// icon already shows the harness, while a legacy session keeps the intro it always had.
func TestWorkspaceRepositoryPins(t *testing.T) {
	const wsID = "ws_ab12cd34ef56ab78"
	t.Run("a worker group pins the intro without the harness", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		enterTestRepo(t, "shop-api")
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		// A workspace channel lives in the workspace's community, so the record has one.
		community := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
		if !community.OK {
			t.Fatalf("community %+v", community)
		}
		if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: wsID, Root: "/tmp/p", Name: "shop-api", Kind: "git", Community: community.ID}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WALKIE_WORKSPACE", wsID)
		if n := startSession(t, dir, "work"); n != "1" {
			t.Fatalf("start printed %q", n)
		}
		group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
		var texts []string
		for _, line := range wa.sent {
			if strings.HasPrefix(line, "text ") {
				texts = append(texts, line)
			}
		}
		if len(texts) != 1 || !strings.HasPrefix(texts[0], "text "+group+" [unknown] shop-api\n\n- *Session ID:* #1 "+strings.TrimSpace(readSessionFile(t, dir, 1, "name"))+"\n- *Runs in:* unknown\n- *Workspace:* shop-api\n- *Dir:* ") ||
			!strings.Contains(texts[0], "\n- *Branch:* ") || !strings.Contains(texts[0], "\n- *Model:* ") ||
			!strings.HasSuffix(texts[0], "Reply here to give orders.\nSend `?` for status, `/resume` to wake a paused session, or `/help` for every command.") ||
			strings.Contains(texts[0], "Coding Agent") || strings.Contains(texts[0], "Claude") {
			t.Fatalf("pinned %q, want the worker intro with no harness", wa.sent)
		}
		if pinID := strings.TrimSpace(readSessionFile(t, dir, 1, "status-id")); pinID == "" {
			t.Fatal("the pin id was not saved")
		}
	})

	t.Run("a session with no repository pins nothing and says so", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		sess := filepath.Join(dir, "sessions", "1")
		if err := os.MkdirAll(sess, 0700); err != nil {
			t.Fatal(err)
		}
		var errOut strings.Builder
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut}}
		if err := lifecycle.MakeGroup(&c.Env, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
			t.Fatal(err)
		}
		for _, line := range wa.sent {
			if strings.HasPrefix(line, "text ") {
				t.Fatalf("a session with no repository pinned %q", wa.sent)
			}
		}
		if !strings.Contains(errOut.String(), "no pin") {
			t.Fatalf("the missing pin was silent: %q", errOut.String())
		}
	})
}

// TestStatusPinFailureKeepsTheStart keeps a refused pin a warning: the group is up, so the
// session can talk, and only the pinned line is missing.
func TestStatusPinFailureKeepsTheStart(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	wa.pinErr = true

	code, out, errOut := runTestCLI(t, dir, "start", "work")
	if code != 0 {
		t.Fatalf("start with a refused pin: exit %d (%q %q)", code, out, errOut)
	}
	if !strings.Contains(errOut, "status pin failed") {
		t.Fatalf("a refused pin should warn, got %q", errOut)
	}
	// The message went out before the pin, and its id is saved, so a later status never sends
	// the line again and only the pin is missing.
	if strings.TrimSpace(readSessionFile(t, dir, 1, "status-id")) == "" {
		t.Fatal("the sent line kept no id, so a retry would pin twice")
	}
}

func TestPinFromBodyPinsTheFullText(t *testing.T) {
	s, w, g := repoPinServer(t)
	body := "OpenCode • skills\n\nWalkie ID: #1\nCoding Agent: OpenCode\n" +
		"Repository: skills\nBranch: main\nModel: beam-free · max"
	r := s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"repo": "OpenCode • skills"}, Pin: body})
	if !r.OK {
		t.Fatalf("pin from body: %+v", r)
	}
	if len(w.sent) != 2 || w.sent[0] != "text "+g+" "+body || w.sent[1] != "pin "+g {
		t.Fatalf("sent %q, want the body as pinned text", w.sent)
	}
	if stored(t, s.dir, "pin") != "" {
		t.Fatal("the pin body must not be saved as a status part")
	}
	if stored(t, s.dir, "repo") != "OpenCode • skills" {
		t.Fatalf("repo part is %q", stored(t, s.dir, "repo"))
	}
}

// pinTextOf reads the saved pinned text. A missing file comes back as ok false.
func pinTextOf(t *testing.T, dir string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "sessions", "1", "pin-text"))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

// A pin that went up keeps its exact text, so a later /new can pin the same words again.
func TestPinStatusSavesThePinnedText(t *testing.T) {
	s, _, _ := repoPinServer(t)
	body := "OpenCode • skills\n\nWalkie ID: #1\nBranch: main"
	r := s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"repo": "r"}, Pin: body})
	if !r.OK {
		t.Fatalf("pin: %+v", r)
	}
	if got, ok := pinTextOf(t, s.dir); !ok || got != body {
		t.Fatalf("pin-text is %q (found %v), want the pinned body", got, ok)
	}
	info, err := os.Stat(filepath.Join(s.dir, "sessions", "1", "pin-text"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("pin-text mode %v (%v), want 0600", info.Mode().Perm(), err)
	}
}

// Without a pin body the default intro is what goes up, so that is what must be saved.
func TestPinStatusSavesTheDefaultIntro(t *testing.T) {
	s, _, _ := repoPinServer(t)
	if r := status(s, map[string]string{"repo": "Codex • shop-api"}); !r.OK {
		t.Fatalf("pin: %+v", r)
	}
	if got, ok := pinTextOf(t, s.dir); !ok || got != shortIntro("Codex • shop-api") {
		t.Fatalf("pin-text is %q (found %v), want the default intro", got, ok)
	}
}

// A pin that did not go up must not leave text behind, or a later /new would pin words the
// chat never showed.
func TestPinStatusFailureLeavesNoPinText(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, w *repoPinWA, d string)
	}{
		{"send fails", func(t *testing.T, w *repoPinWA, d string) { w.sendErr = errors.New("down") }},
		{"pin outcome unknown", func(t *testing.T, w *repoPinWA, d string) { w.pinErr = errors.New("down") }},
		{"status id not saved", func(t *testing.T, w *repoPinWA, d string) {
			// A folder where the file belongs makes the id write fail.
			if err := os.Mkdir(filepath.Join(d, "status-id"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w, _ := repoPinServer(t)
			tc.set(t, w, filepath.Join(s.dir, "sessions", "1"))
			r := s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"repo": "r"}, Pin: "body"})
			if r.OK {
				t.Fatalf("failed pin reported ok: %+v", r)
			}
			if got, ok := pinTextOf(t, s.dir); ok {
				t.Fatalf("pin-text left behind: %q", got)
			}
		})
	}
}

// The pin is up, so a failed save of its text is a log line, never a failed result.
func TestPinStatusTextWriteFailureStaysOK(t *testing.T) {
	s, _, _ := repoPinServer(t)
	// A folder where the file belongs makes the text write fail.
	if err := os.Mkdir(filepath.Join(s.dir, "sessions", "1", "pin-text"), 0700); err != nil {
		t.Fatal(err)
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = wr
	r := s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"repo": "r"}, Pin: "body"})
	os.Stderr = old
	wr.Close()
	logged, _ := io.ReadAll(rd)
	if !r.OK || r.ID == "" {
		t.Fatalf("a working pin reported failed: %+v", r)
	}
	if !strings.Contains(string(logged), "pin-text") {
		t.Fatalf("the failed save was not logged: %q", logged)
	}
}

func TestPinFromBodyNeedsNoRepoPart(t *testing.T) {
	s, w, g := repoPinServer(t)
	r := s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"mark": "💤"}, Pin: "OMP • walkie"})
	if !r.OK || len(w.sent) != 2 || w.sent[0] != "text "+g+" OMP • walkie" {
		t.Fatalf("pin without a repo part: %+v sent %q", r, w.sent)
	}
}

func TestPinFromBodyRefusesAControlRune(t *testing.T) {
	s, w, _ := repoPinServer(t)
	r := s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"mark": "💤"}, Pin: "a\x00b"})
	if r.OK || len(w.sent) != 0 || stored(t, s.dir, "id") != "" {
		t.Fatalf("control rune: %+v sent %q", r, w.sent)
	}
}

// Every walkie pin lasts 30 days, the longest WhatsApp offers, so an intro does not vanish
// after a week.
func TestPinsLastThirtyDays(t *testing.T) {
	jid, _ := types.ParseJID("120363000000000001@g.us")
	msg := repoPinMessage(jid, "1@s.whatsapp.net", "MSG")
	if got := msg.GetMessageContextInfo().GetMessageAddOnDurationInSecs(); got != 30*24*60*60 {
		t.Fatalf("pin lasts %d s, want 30 days", got)
	}
}

// pinDirHere is the Dir a start in the test's current folder puts in its pin.
func pinDirHere(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	return launcher.PinDir(cwd, home)
}
