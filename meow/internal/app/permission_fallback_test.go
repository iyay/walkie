package app

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

const (
	fallbackAnnounce = "120363000000000021@g.us"
	fallbackOtherAnn = "120363000000000022@g.us"
)

// bindAnnouncement makes a workspace whose Announcement is announce. The dispatcher session
// owns that chat as its group, the way a real dispatcher does. A dispatcher of 0 leaves the
// Announcement with nobody bound to it. The worker sessions are bound to the workspace.
func bindAnnouncement(t *testing.T, dir, name, announce string, dispatcher int, workers ...int) workspaces.Workspace {
	t.Helper()
	ws := savedWorkspace(t, dir, name)
	ws.Announcement, ws.Stage, ws.DispatcherSession = announce, wsops.StageAnnouncement, dispatcher
	for _, n := range workers {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if err := statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n"); err != nil {
			t.Fatal(err)
		}
		ws.Groups = append(ws.Groups, strings.TrimSpace(statedir.SessionFile(d, "group")))
	}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if dispatcher != 0 {
		liveSession(t, dir, dispatcher, announce)
		d := filepath.Join(dir, "sessions", strconv.Itoa(dispatcher))
		if err := statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n"); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n"); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

// newPromptRig is the guard rig with session 1 bound to a workspace. Session 2 is its
// dispatcher, and its group is the workspace's Announcement.
func newPromptRig(t *testing.T) guardRig {
	t.Helper()
	r := newGuardRig(t, true)
	bindAnnouncement(t, r.dir, "shop-api", fallbackAnnounce, 2, 1)
	return r
}

// afterOpen is a WhatsApp time after any wait the test opened, as the time of a message the
// user sent once the prompt was on the phone. The daemon's clock moves there too, since a
// message from the future counts as sent now.
func afterOpen(s *server) int64 {
	at := time.Now().Unix() + 60
	useClock(s, at)
	return at
}

// refuse makes WhatsApp refuse every send to one chat.
func (r guardRig) refuse(chat string) {
	r.wa.mu.Lock()
	defer r.wa.mu.Unlock()
	if r.wa.sendErrFor == nil {
		r.wa.sendErrFor = map[string]error{}
	}
	r.wa.sendErrFor[chat] = errors.New("refused")
}

// groupOf is session 1's own group.
func (r guardRig) groupOf(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(readSessionFile(t, r.dir, 1, "group"))
}

// sentTo counts the prompts the fake account sent to one chat. The outcome lines walkie adds
// there after an answer are not prompts.
func (r guardRig) sentTo(chat string) int {
	return strings.Count(r.sent(), "text "+chat+" *Claude Code:*")
}

// announcementPrompt is the prompt the Announcement gets: the usual prompt with one more line,
// the session, right after the tool, and a last line that says to type the answer there with
// the prompt's own code.
func announcementPrompt(t *testing.T, r guardRig, code string) string {
	t.Helper()
	line := "- Session: #1"
	if name := strings.TrimSpace(readSessionFile(t, r.dir, 1, "name")); name != "" {
		line += " " + name
	}
	plain := permMsg("Bash", "What: Create x", "Command: touch x.txt", exactLine)
	typed := strings.Replace(plain, "Swipe-reply allow or deny within 10 minutes.", "Type allow "+code+" or deny "+code+" here within 10 minutes.", 1)
	return "*Claude Code:*\n\n" + strings.Replace(typed, "- Tool: Bash\n", "- Tool: Bash\n"+line+"\n", 1)
}

// promptCodeIn reads the code from the last line of the Announcement prompt in sent.
func promptCodeIn(sent string) string {
	m := regexp.MustCompile(`Type allow (\S+) or deny \S+ here within 10 minutes\.`).FindStringSubmatch(sent)
	if m == nil {
		return ""
	}
	return m[1]
}

// replyInAnnouncement waits for the prompt's wait to open, then types the answer in the
// Announcement, with no quote: a swipe-reply there arrives with no text.
func replyInAnnouncement(r guardRig, text, id string) {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if r.openPrompt() != "" {
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: id, Text: text, Time: afterOpen(r.s)})
			return
		}
	}
}

// The group may refuse the prompt, or be gone. While the workspace has an Announcement the
// daemon may send to, the prompt goes there once, with the session named, and a swipe-reply
// there answers the session that asked, never the dispatcher.
func TestPermissionPromptFallsBackToTheAnnouncement(t *testing.T) {
	for _, tc := range []struct{ reply, behavior, message string }{
		{"allow 1", "allow", ""},
		{"deny 1", "deny", "Denied from WhatsApp."},
	} {
		t.Run("group refused, "+tc.reply+" in the Announcement", func(t *testing.T) {
			r := newPromptRig(t)
			r.refuse(r.groupOf(t))
			go replyInAnnouncement(r, tc.reply, "REPLY-A")
			behavior, message := decision(t, r.run(t, bashInput, ""))
			if behavior != tc.behavior || message != tc.message {
				t.Fatalf("decision %q %q, want %q %q", behavior, message, tc.behavior, tc.message)
			}
			if got := r.sentTo(fallbackAnnounce); got != 1 {
				t.Fatalf("Announcement got %d prompts, want 1:\n%s", got, r.sent())
			}
			code := promptCodeIn(r.sent())
			if !regexp.MustCompile(`^1[2-9a-hjkmnp-z]{3}$`).MatchString(code) {
				t.Fatalf("the prompt's code is %q, want session 1 and 3 safe characters:\n%s", code, r.sent())
			}
			if want := announcementPrompt(t, r, code); !strings.Contains(r.sent(), "text "+fallbackAnnounce+" "+want) {
				t.Fatalf("Announcement prompt, want:\n%s\nsent:\n%s", want, r.sent())
			}
			// The answer closes the wait; it is no order for the dispatcher or for the agent.
			if q := readQueue(t, r.dir, 2); len(q) != 0 {
				t.Fatalf("the answer reached the dispatcher as an order: %+v", q)
			}
			if q := readQueue(t, r.dir, 1); len(q) != 0 {
				t.Fatalf("the answer reached the asking agent as an order: %+v", q)
			}
		})
	}

	t.Run("group gone from the owned set", func(t *testing.T) {
		r := newPromptRig(t)
		// The daemon no longer owns the group, and no workspace lists it either.
		if err := clienv.SaveGroups(r.s.dir, map[string]bool{}, ""); err != nil {
			t.Fatal(err)
		}
		ws, err := workspaces.LoadIn(r.dir, strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")))
		if err != nil {
			t.Fatal(err)
		}
		ws.Groups = nil
		if err := workspaces.SaveIn(r.dir, ws); err != nil {
			t.Fatal(err)
		}
		go replyInAnnouncement(r, "allow 1", "REPLY-G")
		if behavior, _ := decision(t, r.run(t, bashInput, "")); behavior != "allow" {
			t.Fatalf("decision %q", behavior)
		}
		if got := r.sentTo(fallbackAnnounce); got != 1 {
			t.Fatalf("Announcement got %d prompts, want 1:\n%s", got, r.sent())
		}
	})

	t.Run("queued is reaching the group, so no fallback starts", func(t *testing.T) {
		r := newPromptRig(t)
		// No slot is free, so the prompt waits in the outbox. The wait is on that message,
		// and a reply in the group still answers it.
		r.s.limit = delivery.NewLimiter(0, 0, 0)
		if behavior, _ := decision(t, r.run(t, bashInput, "allow")); behavior != "allow" {
			t.Fatalf("decision %q", behavior)
		}
		if got := r.sentTo(fallbackAnnounce); got != 0 {
			t.Fatalf("a queued prompt also went to the Announcement:\n%s", r.sent())
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r guardRig)
	}{
		{"session has no workspace", func(t *testing.T, r guardRig) {
			if err := statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "workspace"), "\n"); err != nil {
				t.Fatal(err)
			}
		}},
		{"workspace has no Announcement", func(t *testing.T, r guardRig) {
			bindAnnouncement(t, r.dir, "bare", "", 0, 1)
		}},
		{"Announcement has no dispatcher bound", func(t *testing.T, r guardRig) {
			bindAnnouncement(t, r.dir, "unbound", fallbackOtherAnn, 0, 1)
		}},
	} {
		t.Run(tc.name+", nothing else is tried", func(t *testing.T) {
			r := newPromptRig(t)
			r.refuse(r.groupOf(t))
			tc.setup(t, r)
			if out := r.run(t, bashInput, ""); out != "" {
				t.Fatalf("guard printed %q, want nothing", out)
			}
			if got := r.sentTo(fallbackAnnounce) + r.sentTo(fallbackOtherAnn); got != 0 {
				t.Fatalf("a prompt went to an Announcement it may not:\n%s", r.sent())
			}
		})
	}

	t.Run("the dispatcher's own group is the Announcement, so it is not tried twice", func(t *testing.T) {
		r := newPromptRig(t)
		if err := statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "group"), fallbackAnnounce+"\n"); err != nil {
			t.Fatal(err)
		}
		r.refuse(fallbackAnnounce)
		if out := r.run(t, bashInput, ""); out != "" {
			t.Fatalf("guard printed %q, want nothing", out)
		}
		if got := r.sentTo(fallbackAnnounce); got != 1 {
			t.Fatalf("the Announcement was tried %d times, want 1:\n%s", got, r.sent())
		}
	})
}

// announceRig is two workspaces. Workspace one has worker session 1, and dispatcher session 2
// whose group is its Announcement. Workspace two has worker session 3 and dispatcher session 4.
type announceRig struct {
	s    *server
	wa   *fakeWA
	dir  string
	sock string
	g1   string
	g3   string
}

func newAnnounceRig(t *testing.T) announceRig {
	t.Helper()
	s, wa, dir := newTestServer(t)
	g1, g3 := makeGroup(t, s, "@1"), makeGroup(t, s, "@3")
	liveSession(t, dir, 1, g1)
	liveSession(t, dir, 3, g3)
	bindAnnouncement(t, dir, "shop-api", fallbackAnnounce, 2, 1)
	bindAnnouncement(t, dir, "billing", fallbackOtherAnn, 4, 3)
	return announceRig{s, wa, dir, serveTest(t, s, dir), g1, g3}
}

// open holds a prompt open for session n and returns the connection to read its answer from.
func (r announceRig) open(t *testing.T, n int, id string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, rd := permConn(t, r.sock, strconv.Itoa(n), id, "60")
	permOpen(t, r.s, n, id)
	return c, rd
}

// openIn holds a prompt open for session n that was sent to chat, and returns the connection to
// read its answer from.
func (r announceRig) openIn(t *testing.T, n int, id, chat string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	json.NewEncoder(c).Encode(wire.Request{Cmd: "permwait", To: strconv.Itoa(n), ID: id, Chat: chat, Text: "60"})
	permOpen(t, r.s, n, id)
	return c, bufio.NewReader(c)
}

// A swipe-reply is matched to its prompt by the quoted message id, so an answer from the
// Announcement reaches the session that asked. Anything that is not exactly that stays an
// ordinary order for the chat it came from.
func TestPermwaitAnswersByQuotedIdAcrossChats(t *testing.T) {
	t.Run("a reply in the Announcement answers the worker that asked, not the dispatcher", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.open(t, 1, "P1")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "R1", Text: "allow", Quoted: "P1"})
		if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
			t.Fatalf("answer %+v", got)
		}
		if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
			t.Fatalf("the answer was also queued as an order: %q", got)
		}
	})

	t.Run("a reply from a chat that is not the group or the Announcement answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.open(t, 1, "P1")
		// Another worker's group, and another workspace's Announcement.
		r.s.onMessage(wire.InMsg{Chat: r.g3, ID: "X1", Text: "allow", Quoted: "P1"})
		r.s.onMessage(wire.InMsg{Chat: fallbackOtherAnn, ID: "X2", Text: "allow", Quoted: "P1"})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a reply from a chat that does not speak for session 1 answered its prompt")
		}
		if got := queueIDs(t, r.dir, 3); got != "X1" {
			t.Fatalf("session 3 queue %q, want X1", got)
		}
		if got := queueIDs(t, r.dir, 4); got != "X2" {
			t.Fatalf("session 4 queue %q, want X2", got)
		}
	})

	t.Run("a reply that quotes no open prompt is an order for its chat", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.open(t, 1, "P1")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "A", Text: "allow"})
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "B", Text: "allow", Quoted: "STALE"})
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "C", Text: "allow please", Quoted: "P1"})
		if got := queueIDs(t, r.dir, 2); got != "A,B,C" {
			t.Fatalf("dispatcher queue %q, want A,B,C", got)
		}
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a non-answer closed the wait")
		}
		// Once answered, the same reply again is an order, not a second answer.
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "D", Text: "deny", Quoted: "P1"})
		if got := nextLine(t, c, rd); got.Text != "deny" {
			t.Fatalf("answer %+v", got)
		}
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "E", Text: "allow", Quoted: "P1"})
		if got := queueIDs(t, r.dir, 2); got != "A,B,C,E" {
			t.Fatalf("dispatcher queue %q after the wait closed", got)
		}
	})

	t.Run("the dispatcher's own prompt is answered in its Announcement, and only there", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.open(t, 2, "D1")
		r.s.onMessage(wire.InMsg{Chat: r.g1, ID: "W", Text: "allow", Quoted: "D1"})
		if !r.s.perms.IsOpen(2, "D1") {
			t.Fatal("a worker group answered the dispatcher's prompt")
		}
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "Y", Text: "allow", Quoted: "D1"})
		if got := nextLine(t, c, rd); got.Text != "allow" {
			t.Fatalf("answer %+v", got)
		}
	})

	t.Run("one id on two open prompts answers neither", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.open(t, 1, "DUP")
		r.open(t, 2, "DUP")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "Z", Text: "allow", Quoted: "DUP"})
		if !r.s.perms.IsOpen(1, "DUP") || !r.s.perms.IsOpen(2, "DUP") {
			t.Fatal("an answer picked one of two prompts that share an id")
		}
	})
}

// permPushRig is a watched prompt rig with a push topic and a stand-in push server.
func permPushRig(t *testing.T, topic bool) (guardRig, *noticeServer) {
	t.Helper()
	noPushEnv(t)
	n := newNoticeServer(t)
	r := newPromptRig(t)
	if topic {
		topicState(t, r.dir, "walkie-abc")
		if err := statedir.WriteFile(filepath.Join(r.dir, "ntfy-url"), n.URL+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return r, n
}

// permPushText is the one push a prompt that reached no chat makes.
const permPushText = "A tool waits for your permission in the terminal."

// pushesOf is the pushes the stand-in server got, once the daemon's own late ones are in. The
// daemon posts its pushes after it answers, and counts each post, so this waits for that
// count to reach zero, with a deadline, and sleeps for no fixed time.
func pushesOf(r guardRig, n *noticeServer) []notice {
	done := make(chan struct{})
	go func() {
		r.s.posts.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return n.got()
}

// A prompt that reaches neither the group nor the Announcement makes exactly one push, that
// says only that a tool waits in the terminal, and never the general unavailable push too.
func TestPermissionPromptPushesOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r guardRig)
	}{
		{"daemon down", func(t *testing.T, r guardRig) {
			old := platform.SpawnDaemon
			platform.SpawnDaemon = func(string) error { return daemonapi.ErrNoDaemon }
			t.Cleanup(func() { platform.SpawnDaemon = old })
			if err := os.Remove(filepath.Join(r.dir, "meow.sock")); err != nil {
				t.Fatal(err)
			}
		}},
		{"unlinked", func(t *testing.T, r guardRig) {
			r.s.mu.Lock()
			r.wa.user = ""
			r.s.mu.Unlock()
		}},
		{"group and Announcement both refused", func(t *testing.T, r guardRig) {
			r.refuse(r.groupOf(t))
			r.refuse(fallbackAnnounce)
		}},
		{"group refused, no Announcement", func(t *testing.T, r guardRig) {
			r.refuse(r.groupOf(t))
			bindAnnouncement(t, r.dir, "bare", "", 0, 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, n := permPushRig(t, true)
			tc.setup(t, r)
			if out := r.run(t, bashInput, ""); out != "" {
				t.Fatalf("guard printed %q, want nothing", out)
			}
			pushes := pushesOf(r, n)
			if len(pushes) != 1 || pushes[0].body != permPushText || pushes[0].priority != "high" {
				t.Fatalf("pushes %+v, want one high push saying %q", pushes, permPushText)
			}
			// The title is public: the session and the project, never the tool or its input.
			title := pushes[0].title
			if !strings.HasPrefix(title, "#1 ") || strings.Contains(title+pushes[0].body, "Bash") ||
				strings.Contains(title+pushes[0].body, "touch") || strings.Contains(title+pushes[0].body, "Claude Code") {
				t.Fatalf("push title %q names more than the session and the project", title)
			}
		})
	}

	t.Run("group refused, Announcement takes it: no terminal push", func(t *testing.T) {
		r, n := permPushRig(t, true)
		r.refuse(r.groupOf(t))
		go replyInAnnouncement(r, "allow 1", "REPLY-P")
		if behavior, _ := decision(t, r.run(t, bashInput, "")); behavior != "allow" {
			t.Fatalf("decision %q", behavior)
		}
		for _, p := range pushesOf(r, n) {
			if strings.Contains(p.body, "in the terminal") || strings.Contains(p.body, "unavailable") {
				t.Fatalf("a push said the prompt reached nobody: %+v", p)
			}
		}
	})

	t.Run("no watcher: nothing is asked and nothing is pushed", func(t *testing.T) {
		noPushEnv(t)
		n := newNoticeServer(t)
		r := newGuardRig(t, false)
		topicState(t, r.dir, "walkie-abc")
		if err := statedir.WriteFile(filepath.Join(r.dir, "ntfy-url"), n.URL+"\n"); err != nil {
			t.Fatal(err)
		}
		r.refuse(r.groupOf(t))
		if out := r.run(t, bashInput, ""); out != "" {
			t.Fatalf("guard printed %q, want nothing", out)
		}
		if pushes := pushesOf(r, n); len(pushes) != 0 {
			t.Fatalf("pushes %+v, want none", pushes)
		}
	})

	t.Run("no topic: nothing is pushed", func(t *testing.T) {
		r, n := permPushRig(t, false)
		r.refuse(r.groupOf(t))
		r.refuse(fallbackAnnounce)
		if out := r.run(t, bashInput, ""); out != "" {
			t.Fatalf("guard printed %q, want nothing", out)
		}
		if pushes := pushesOf(r, n); len(pushes) != 0 {
			t.Fatalf("pushes %+v, want none", pushes)
		}
	})
}

// loseSendsTo puts a stand-in in front of the daemon's socket. It passes every request on,
// except a send to chat: that one it reads, drops and never answers, the way a daemon that
// died in the middle of a send would.
func (r guardRig) loseSendsTo(t *testing.T, chat string) {
	t.Helper()
	sock, real := filepath.Join(r.dir, "meow.sock"), filepath.Join(r.dir, "real.sock")
	if err := os.Rename(sock, real); err != nil {
		t.Fatal(err)
	}
	ln := listenUnix(t, sock)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var req wire.Request
				if json.NewDecoder(conn).Decode(&req) != nil || (req.Cmd == "send" && req.To == chat) {
					return
				}
				up, err := net.Dial("unix", real)
				if err != nil {
					return
				}
				defer up.Close()
				if json.NewEncoder(up).Encode(req) != nil {
					return
				}
				go func() {
					io.Copy(up, conn)
					up.Close()
				}()
				io.Copy(conn, up)
			}()
		}
	}()
}

// A send the daemon took but never answered may be in the group already. The prompt is not
// sent again to the Announcement: that would be two prompts, and the one in the group could
// not be answered. No wait opens, and the user gets the one push.
func TestPermissionLostDaemonAnswerNeverResends(t *testing.T) {
	r, n := permPushRig(t, true)
	r.loseSendsTo(t, r.groupOf(t))
	if out := r.run(t, bashInput, ""); out != "" {
		t.Fatalf("guard printed %q, want nothing", out)
	}
	if got := r.sentTo(fallbackAnnounce); got != 0 {
		t.Fatalf("the Announcement got %d prompts after a lost answer, want 0:\n%s", got, r.sent())
	}
	if id := r.openPrompt(); id != "" {
		t.Fatalf("a wait opened on %q for a prompt that may not exist", id)
	}
	pushes := pushesOf(r, n)
	if len(pushes) != 1 || pushes[0].body != permPushText {
		t.Fatalf("pushes %+v, want one saying %q", pushes, permPushText)
	}
}

// Swipe-replies in the Announcement arrive with no text and no quote, so the answer there is
// typed: exactly allow or deny and the session number, in an Announcement of the session's
// workspace, for a prompt that was sent to that Announcement. Anything else stays an order.
func TestPermwaitTypedAnswerInTheAnnouncement(t *testing.T) {
	t.Run("allow and deny answer the session, with the case and the spaces ignored", func(t *testing.T) {
		for _, tc := range []struct{ text, want string }{
			{"allow 1", "allow"}, {"deny 1", "deny"}, {"ALLOW 1 ", "allow"}, {"  Deny 1", "deny"},
		} {
			r := newAnnounceRig(t)
			c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "T1", Text: tc.text, Time: afterOpen(r.s)})
			if got := nextLine(t, c, rd); !got.OK || got.Text != tc.want {
				t.Fatalf("%q: answer %+v, want %s", tc.text, got, tc.want)
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("%q: the answer was also queued as an order: %q", tc.text, got)
			}
		}
	})

	for _, tc := range []struct{ name, text string }{
		{"more words after the answer", "allow 1 please"},
		{"no session number", "allow"},
		{"a session number first", "1 allow"},
		{"two session numbers", "allow 1 2"},
		{"a leading zero", "allow 01"},
		{"a plus sign", "allow +1"},
		{"a session that has no open prompt", "allow 7"},
	} {
		t.Run(tc.name+" is an order, and the prompt stays open", func(t *testing.T) {
			r := newAnnounceRig(t)
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "O1", Text: tc.text, Time: afterOpen(r.s)})
			if !r.s.perms.IsOpen(1, "P1") {
				t.Fatalf("%q answered the prompt", tc.text)
			}
			if got := queueIDs(t, r.dir, 2); got != "O1" {
				t.Fatalf("dispatcher queue %q, want the message as an order", got)
			}
		})
	}

	t.Run("a swipe-reply with no text answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openIn(t, 1, "P1", fallbackAnnounce)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "S1", Quoted: "P1"})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a reply with no text answered the prompt")
		}
	})

	t.Run("another workspace's Announcement answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackOtherAnn, ID: "X1", Text: "allow 1", Time: afterOpen(r.s)})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("another workspace's Announcement answered session 1")
		}
		if got := queueIDs(t, r.dir, 4); got != "X1" {
			t.Fatalf("session 4 queue %q, want X1", got)
		}
	})

	t.Run("an Announcement that holds no prompt of that session answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		// Session 3 asked in its own workspace's Announcement. Typing its number in the
		// first workspace's Announcement must not reach it.
		r.openCode(t, 3, "P3", fallbackOtherAnn, "3k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "X2", Text: "allow 3", Time: afterOpen(r.s)})
		if !r.s.perms.IsOpen(3, "P3") {
			t.Fatal("an Announcement of another workspace answered session 3")
		}
	})

	t.Run("an Announcement of another workspace never speaks for the session, whatever the prompt claims", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "P1", fallbackOtherAnn, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackOtherAnn, ID: "X3", Text: "allow 1", Time: afterOpen(r.s)})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("an Announcement of another workspace answered session 1")
		}
		if got := queueIDs(t, r.dir, 4); got != "X3" {
			t.Fatalf("session 4 queue %q, want X3", got)
		}
	})

	t.Run("a prompt that went to the session group is not answered from the Announcement", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openIn(t, 1, "P1", r.g1)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "G1", Text: "allow 1", Time: afterOpen(r.s)})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a typed answer in the Announcement took a prompt that was sent to the group")
		}
	})

	t.Run("a typed answer in the session group is an order, as before", func(t *testing.T) {
		for _, chat := range []string{"group", "announcement"} {
			r := newAnnounceRig(t)
			sent := fallbackAnnounce
			if chat == "group" {
				sent = r.g1
			}
			r.openIn(t, 1, "P1", sent)
			r.s.onMessage(wire.InMsg{Chat: r.g1, ID: "Q1", Text: "allow 1", Time: afterOpen(r.s)})
			if !r.s.perms.IsOpen(1, "P1") {
				t.Fatalf("a typed answer in the group answered a prompt sent to the %s", chat)
			}
			if got := queueIDs(t, r.dir, 1); got != "Q1" {
				t.Fatalf("session 1 queue %q, want the typed text as an order", got)
			}
		}
	})

	t.Run("two open prompts of one session: nothing is answered and both stay open", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "A1", Text: "allow 1", Time: afterOpen(r.s)})
		if !r.s.perms.IsOpen(1, "OLD") || !r.s.perms.IsOpen(1, "NEW") {
			t.Fatal("a typed answer took one of two open prompts")
		}
		waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+shortcutRefusal(1))
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("dispatcher queue %q, want no order", got)
		}
	})

	t.Run("a prompt that opened after the message was sent is not answered", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		// The user typed this at WhatsApp second 1, long before the prompt existed.
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "E1", Text: "allow 1", Time: 1})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a message sent before the prompt opened approved it")
		}
		waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+shortcutRefusal(1))
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("dispatcher queue %q, want no order", got)
		}
	})

	t.Run("an old prompt and a new one: a message from between them answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, 1000)
		r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		clock.at(1030)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "E2", Text: "allow 1", Time: 1010})
		if !r.s.perms.IsOpen(1, "OLD") || !r.s.perms.IsOpen(1, "NEW") {
			t.Fatal("a message sent before the new prompt approved a prompt")
		}
	})

	t.Run("a message with no WhatsApp time answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "E3", Text: "allow 1"})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a message with no time approved the prompt")
		}
	})

	t.Run("a forwarded message is never an answer", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "F1", Text: "allow 1", Time: afterOpen(r.s), Forwarded: true})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a forwarded allow approved the prompt")
		}
	})

	t.Run("a message that quotes another is never a typed answer", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "Q9", Text: "allow 1", Time: afterOpen(r.s), Quoted: "SOMETHING-ELSE"})
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a quoting allow approved the prompt")
		}
	})

	t.Run("an answer for a prompt that already ended is an order", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "A1", Text: "allow 1", Time: afterOpen(r.s)})
		nextLine(t, c, rd)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "A2", Text: "allow 1", Time: afterOpen(r.s)})
		if got := queueIDs(t, r.dir, 2); got != "A2" {
			t.Fatalf("dispatcher queue %q, want A2 as an order", got)
		}
	})
}

// Allowed, Denied and the timeout line go to the chat the prompt was sent to, and only there.
func TestPermwaitOutcomeLineGoesToThePromptsChat(t *testing.T) {
	for _, tc := range []struct {
		name, text, line string
	}{
		{"allowed", "allow 1", "*walkie:* Allowed for #1."},
		{"denied", "deny 1", "*walkie:* Denied for #1."},
	} {
		t.Run(tc.name+" in the Announcement", func(t *testing.T) {
			r := newAnnounceRig(t)
			c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "T1", Text: tc.text, Time: afterOpen(r.s)})
			nextLine(t, c, rd)
			waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" "+tc.line)
			if got := sentTexts(r.s, r.wa); strings.Contains(got, "text "+r.g1+" ") {
				t.Fatalf("the outcome line also went to the session group:\n%s", got)
			}
		})
	}

	t.Run("a prompt sent to the group is answered in the group", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.openIn(t, 1, "P1", r.g1)
		r.s.onMessage(wire.InMsg{Chat: r.g1, ID: "R1", Text: "allow", Quoted: "P1"})
		nextLine(t, c, rd)
		waitSent(t, r.s, r.wa, "text "+r.g1+" *walkie:* Allowed for #1.")
		if got := sentTexts(r.s, r.wa); strings.Contains(got, "text "+fallbackAnnounce+" ") {
			t.Fatalf("the outcome line went to the Announcement:\n%s", got)
		}
	})

	t.Run("a prompt with no answer in time says so in the Announcement", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, err := net.Dial("unix", r.sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		json.NewEncoder(c).Encode(wire.Request{Cmd: "permwait", To: "1", ID: "P1", Chat: fallbackAnnounce, Text: "1"})
		waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* No answer in time")
		if got := sentTexts(r.s, r.wa); strings.Contains(got, "text "+r.g1+" ") {
			t.Fatalf("the timeout line went to the session group:\n%s", got)
		}
	})
}
