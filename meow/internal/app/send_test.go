package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/outbound"
	"walkie/internal/platform"
	"walkie/internal/watching"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
)

// sendTestSession starts one session and returns its state folder and its group id.
func sendTestSession(t *testing.T) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "work")
	// The start sends its own pin; a send test looks only at what the send did.
	wa.sent, wa.ids = nil, nil
	return s, wa, dir, strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
}

func TestSendCommandReachesTheSessionGroup(t *testing.T) {
	_, wa, dir, group := sendTestSession(t)

	code, out, errOut := runTestCLI(t, dir, "send", "1", "hello there")
	if code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	// The marker tells the agent's own messages from the user's in a chat both use.
	want := "text " + group + " *Claude Code:*\n\nhello there"
	if len(wa.sent) != 1 || wa.sent[0] != want {
		t.Fatalf("sent %q, want %q", wa.sent, want)
	}
	if len(wa.marks) != 1 {
		t.Fatalf("a sent message should be marked unread on the phone, got %d marks", len(wa.marks))
	}
	if !strings.Contains(out, "sent meow ") {
		t.Fatalf("send printed %q", out)
	}
	ids := wa.ids
	if len(ids) != 1 || !strings.Contains(readSessionFile(t, dir, 1, "sent-ids"), ids[0]) {
		t.Fatalf("sent-ids should record the message id %q, got %q", ids, readSessionFile(t, dir, 1, "sent-ids"))
	}
}

func TestSendCommandKeepsMultiLineText(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, _, errOut := runTestCLI(t, dir, "send", "1", "first line\nsecond → line")
	if code != 0 {
		t.Fatalf("multi-line send: exit %d (%q)", code, errOut)
	}
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "first line\nsecond → line") {
		t.Fatalf("sent %q, want the text unchanged", wa.sent)
	}
}

func TestSendCommandTakesFlagsAnywhere(t *testing.T) {
	enterTestRepo(t, "shop-api")
	_, wa, dir, _ := sendTestSession(t)
	// A leftover thinking record from an older build must not bring a rename back.
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "thinking-from"), []byte("💭\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "send", "1", "done now", "--done")
	if code != 0 {
		t.Fatalf("send --done: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.renamed) != 0 {
		t.Fatalf("renamed %q, want no rename", wa.renamed)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "status-mark")); got != "✅" {
		t.Fatalf("status mark is %q, want done", got)
	}
}

// A permission notice asks while the agent still works, so --keep-thinking leaves the thinking
// name and the done mark alone, though --ask still asks.
func TestSendKeepThinkingLeavesTheThinkingName(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "thinking-from"), []byte("#1 cc • work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--keep-thinking", "--ask", "a tool waits")
	if code != 0 || !strings.Contains(out, "sent meow ") {
		t.Fatalf("send --keep-thinking --ask: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.renamed) != 0 {
		t.Fatalf("renamed %q, want the thinking name kept", wa.renamed)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "thinking-from")); err != nil {
		t.Fatalf("the thinking record went: %v", err)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "status-mark")); got == "✅" {
		t.Fatal("a notice marked the session done")
	}
}

// A long line goes out whole: WhatsApp wraps it on the phone, and a sentence cut by hand reads
// worse than one the phone wraps.
func TestSendCommandSendsALongLineWhole(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	line := strings.Repeat("x", 300)
	code, out, _ := runTestCLI(t, dir, "send", "1", "first\n"+line)
	if code != 0 || len(wa.sent) == 0 || !strings.Contains(wa.sent[0], line) {
		t.Fatalf("long line: exit %d (out %q), sent %q", code, out, wa.sent)
	}
}

// The whole text has one cap, 4096 runes. One rune more is refused before anything is sent, so
// a pasted log goes as a file instead.
func TestSendCommandCapsTheWholeText(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	if code, out, _ := runTestCLI(t, dir, "send", "1", strings.Repeat("é", 4096)); code != 0 || len(wa.sent) != 1 {
		t.Fatalf("4096 runes: exit %d (out %q), sent %d", code, out, len(wa.sent))
	}
	code, out, _ := runTestCLI(t, dir, "send", "1", strings.Repeat("é", 4097))
	if code != 1 || !strings.Contains(out, "NOT SENT: the message is longer than 4096 characters, shorten it or send a file with --doc") {
		t.Fatalf("4097 runes: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 {
		t.Fatalf("a refused send went out: %d sends", len(wa.sent))
	}
}

// The usage line names every flag an agent may use, so a mistyped tip flag is recoverable.
func TestSendUsageNamesTheTipFlags(t *testing.T) {
	_, _, dir, _ := sendTestSession(t)
	code, _, errOut := runTestCLI(t, dir, "send", "1", "--tip")
	if code != 2 {
		t.Fatalf("a bare --tip: exit %d", code)
	}
	for _, want := range []string{"--tip ", "--tip-language", "--tip-text"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("usage line lacks %q: %s", want, errOut)
		}
	}
}

func TestSendCommandRefusesUnknownFlags(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	for _, args := range [][]string{
		{"send", "1", "hi", "--nope"},
		{"send", "1", "one", "two", "three"},
		{"send", "1", "--doc"},
		{"send", "1", "--image"},
		{"send", "1", "--image", "a.png", "--doc", "b.txt", "hi"},
		{"send", "1", "--review"},
		{"send", "1", "--review", "a.md", "--doc", "b.txt", "hi"},
		{"send", "1", "--doc", "b.txt", "--review", "a.md", "hi"},
		{"send", "1", "--image", "a.png", "--review", "a.md", "hi"},
		{"send", "1"},
	} {
		if code, _, _ := runTestCLI(t, dir, args...); code != 2 {
			t.Fatalf("%v: exit %d, want 2", args, code)
		}
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a usage mistake must send nothing, got %q", wa.sent)
	}
}

func TestSendCommandSendsTheTextBeforeTheFile(t *testing.T) {
	t.Run("the text goes first, then the file with no caption", func(t *testing.T) {
		_, wa, dir, group := sendTestSession(t)
		doc := filepath.Join(dir, "report.txt")
		statedir.WriteFile(doc, "data")
		code, out, errOut := runTestCLI(t, dir, "send", "1", "--doc", doc, "see the file")
		if code != 0 {
			t.Fatalf("send with a document: exit %d (%q %q)", code, out, errOut)
		}
		if len(wa.sent) != 2 || strings.HasPrefix(wa.sent[0], "doc ") || wa.sent[1] != "doc "+group+" report.txt" {
			t.Fatalf("sent %q, want the text and then the document", wa.sent)
		}
		if len(wa.captions) != 1 || wa.captions[0] != "" {
			t.Fatalf("captions %q, want none on a plain document", wa.captions)
		}
		if got := readSessionFile(t, dir, 1, "sent-ids"); len(wa.docIDs) != 1 || !strings.Contains(got, wa.docIDs[0]) {
			t.Fatalf("sent-ids should record the document id, got %q", got)
		}
	})
	t.Run("a refused text sends no file", func(t *testing.T) {
		_, wa, dir, _ := sendTestSession(t)
		doc := filepath.Join(dir, "report.txt")
		statedir.WriteFile(doc, "data")
		wa.mu.Lock()
		wa.sendErr = errors.New("refused")
		wa.mu.Unlock()
		code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", doc, "see the file")
		if code == 0 || strings.Contains(out, "went out") {
			t.Fatalf("exit %d out %q, want a refusal that claims nothing went out", code, out)
		}
		for _, line := range wa.sent {
			if strings.HasPrefix(line, "doc ") {
				t.Fatalf("sent %q: the file went out after its text was refused", wa.sent)
			}
		}
	})
	t.Run("a file refused after its text says the text went out", func(t *testing.T) {
		_, wa, dir, _ := sendTestSession(t)
		doc := filepath.Join(dir, "report.txt")
		statedir.WriteFile(doc, "data")
		wa.mu.Lock()
		wa.uploadErr = errors.New("upload refused")
		wa.mu.Unlock()
		code, out, _ := runTestCLI(t, dir, "send", "1", "--done", "--doc", doc, "see the file")
		if code == 0 || !strings.Contains(out, "the text went out; ") {
			t.Fatalf("exit %d out %q, want a failure that says the text went out", code, out)
		}
		// The answer itself went out, so the turn shows as done.
		if got := readSessionFile(t, dir, 1, "status-mark"); !strings.Contains(got, "✅") {
			t.Fatalf("status mark %q, want ✅ for an answer whose text went out", got)
		}
		if len(wa.sent) != 1 || strings.HasPrefix(wa.sent[0], "doc ") {
			t.Fatalf("sent %q, want only the text", wa.sent)
		}
	})
}

func TestSendCommandRefusesAMissingDocument(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", filepath.Join(dir, "gone.txt"), "text")
	if code != 1 {
		t.Fatalf("missing document: exit %d, want 1 (out %q)", code, out)
	}
	if !strings.Contains(out, "NOT SENT: cannot read") {
		t.Fatalf("missing document should say so, got %q", out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a refused document must send nothing, got %q", wa.sent)
	}
}

func TestSendCommandRefusesAPipeAsADocument(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	// A name relative to the work folder: the CLI's refusal names it as typed, while the
	// daemon's would name the full path, so this shows the CLI itself refused.
	t.Chdir(dir)
	if err := syscall.Mkfifo("pipe.md", 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", "pipe.md", "text")
	if code != 1 || strings.TrimSpace(out) != "NOT SENT: cannot read pipe.md" {
		t.Fatalf("pipe: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a refused document must send nothing, got %q", wa.sent)
	}
}

func TestSendCommandNeedsASessionWithAGroup(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0700); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runTestCLI(t, dir, "send", "1", "hi")
	if code != 1 || !strings.Contains(out, "has no group") {
		t.Fatalf("send without a group: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a session with no group must send nothing, got %q", wa.sent)
	}
	// A number that is no session number is a mistake, not text for some other chat.
	if code, _, errOut := runTestCLI(t, dir, "send", "0", "hi"); code != 2 || !strings.Contains(errOut, "not a session number") {
		t.Fatalf("send 0: exit %d, err %q", code, errOut)
	}
	if code, _, _ := runTestCLI(t, dir, "send", "5", "hi"); code != 2 {
		t.Fatalf("send to a missing session: exit %d, want 2", code)
	}
}

func TestSendCommandWithoutADaemon(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	// The socket answers no more, and no daemon can be started here: the message must fail
	// loudly, not look delivered.
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	if err := os.Remove(filepath.Join(dir, "meow.sock")); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runTestCLI(t, dir, "send", "1", "hi")
	if code != 1 {
		t.Fatalf("send without a daemon: exit %d, want 1 (out %q)", code, out)
	}
	if !strings.Contains(out, "the walkie daemon is unavailable or unlinked") {
		t.Fatalf("send without a daemon should say so, got %q", out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("nothing may go out without a daemon, got %q", wa.sent)
	}
}

func TestSendCommandRefusesAnEmptyDocumentPath(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", "", "here is the file")
	if code != 1 {
		t.Fatalf("--doc \"\": exit %d, want 1 (out %q)", code, out)
	}
	if !strings.Contains(out, "NOT SENT: cannot read ''") {
		t.Fatalf("--doc \"\" should refuse the empty path, got %q", out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("nothing may go out when the file cannot be read, got %q", wa.sent)
	}
}

func TestSendCommandRefusesEmptyText(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, out, errOut := runTestCLI(t, dir, "send", "1", "")
	if code != 2 {
		t.Fatalf("empty text: exit %d, want 2 (out %q err %q)", code, out, errOut)
	}
	if !strings.Contains(errOut, "usage: walkie send") {
		t.Fatalf("empty text should print the usage, got %q", errOut)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("empty text must send nothing, got %q", wa.sent)
	}
}

func TestSendCommandSendsTheTextBeforeAPicture(t *testing.T) {
	_, wa, dir, group := sendTestSession(t)
	for _, c := range []struct{ name, format, mime string }{{"shot.png", "png", "image/png"}, {"photo.jpg", "jpeg", "image/jpeg"}} {
		wa.sent = nil
		pic := filepath.Join(dir, c.name)
		writePicture(t, pic, c.format, 3, 2)
		code, out, errOut := runTestCLI(t, dir, "send", "1", "--image", pic, "see the screen")
		if code != 0 {
			t.Fatalf("send with %s: exit %d (%q %q)", c.name, code, out, errOut)
		}
		if len(wa.sent) != 2 || !strings.HasSuffix(wa.sent[0], "see the screen") || wa.sent[1] != "image "+group+" "+c.mime+" 3x2" {
			t.Fatalf("sent %q, want the text and then %s", wa.sent, c.name)
		}
	}
}

func TestSendCommandRefusesABadPicture(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	// Names relative to the work folder: the CLI checks the file as typed, before the daemon
	// ever sees its full path.
	t.Chdir(dir)
	note := "note.png"
	os.WriteFile(note, []byte("hello"), 0o600)
	writePicture(t, "shot.png", "png", 3, 2)
	full, _ := os.ReadFile("shot.png")
	os.WriteFile("cut.png", full[:len(full)-12], 0o600)
	// A whole PNG the CLI cannot open is unreadable, not a wrong kind of file.
	writePicture(t, "locked.png", "png", 3, 2)
	os.Chmod("locked.png", 0)
	if err := syscall.Mkfifo("pipe.png", 0o600); err != nil {
		t.Fatal(err)
	}
	os.Mkdir("folder.png", 0o700)
	writePNGHeader(t, "huge.png", 20000, 20000)
	cases := []struct{ file, want string }{
		{note, "NOT SENT: " + note + " is not a PNG or JPEG picture"},
		{"huge.png", "NOT SENT: huge.png is over 50 megapixels; send it with --doc"},
		// The CLI decodes the picture whole before the text goes, so a cut file is refused here
		// and the text never goes out without its picture.
		{"cut.png", "NOT SENT: cut.png is not a PNG or JPEG picture"},
		{"gone.png", "NOT SENT: cannot read gone.png"},
		{"pipe.png", "NOT SENT: cannot read pipe.png"},
		{"folder.png", "NOT SENT: cannot read folder.png"},
		{"", "NOT SENT: cannot read ''"},
	}
	// Root reads a file of mode 0, so the locked row only means something for other users.
	if os.Getuid() != 0 {
		cases = append(cases, struct{ file, want string }{"locked.png", "NOT SENT: cannot read locked.png"})
	}
	for _, c := range cases {
		code, out, _ := runTestCLI(t, dir, "send", "1", "--image", c.file, "text")
		if code != 1 || strings.TrimSpace(out) != c.want {
			t.Errorf("--image %q: exit %d, out %q, want %q", c.file, code, out, c.want)
		}
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a refused picture must send nothing, got %q", wa.sent)
	}
}

func TestSendCommandSendsNoPictureWhenTheTextFails(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	// WhatsApp takes the picture and refuses the text.
	wa.mu.Lock()
	wa.sendErr = errors.New("refused")
	wa.mu.Unlock()
	pic := filepath.Join(dir, "shot.png")
	writePicture(t, pic, "png", 3, 2)
	code, out, _ := runTestCLI(t, dir, "send", "1", "--image", pic, "see the screen")
	if code != 1 || !strings.HasPrefix(out, "NOT SENT: refused") || strings.Contains(out, "went out") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	// The fake lists the refused text; the picture never went out.
	if len(wa.sent) != 1 || strings.HasPrefix(wa.sent[0], "image ") {
		t.Fatalf("sent %q", wa.sent)
	}
}

func TestSendCommandSaysASendIsQueued(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	before := len(wa.sent)
	// A blocker is important, so a full limit queues it instead of dropping it.
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--blocker", "later please")
	if code != 0 || !regexp.MustCompile(`^queued meow \S+, goes out about [0-2][0-9]:[0-5][0-9]; next progress after [0-2][0-9]:[0-5][0-9]\n$`).MatchString(out) {
		t.Fatalf("exit %d, out %q (%q)", code, out, errOut)
	}
	if len(wa.sent) != before {
		t.Fatalf("a queued send went out: %q", wa.sent)
	}
	// The id is listed for the session, so a reaction on the message once it lands comes back here.
	id := strings.Fields(out)[2]
	id = strings.TrimSuffix(id, ",")
	if !strings.Contains(readSessionFile(t, dir, 1, "sent-ids"), id) {
		t.Fatalf("sent-ids lacks %q", id)
	}
	// A send that goes at once still says sent.
	s.limit = delivery.NewLimiter(60, 60, 60)
	waiting, _ := s.out.Items(strings.TrimSpace(readSessionFile(t, dir, 1, "group")))
	for _, it := range waiting {
		s.out.Remove(it)
	}
	if _, out, _ := runTestCLI(t, dir, "send", "1", "now"); !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("direct send printed %q", out)
	}
}

func TestSendMovesThinkingOntoItsText(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	for _, args := range [][]string{{"send", "1", "working"}, {"send", "1", "--doc", doc, "the note"}, {"send", "1", "--keep-thinking", "may I?"}} {
		clearReactions(wa)
		s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
		reactionsSoon(t, wa, 1)
		clearReactions(wa)
		if code, out, errOut := runTestCLI(t, dir, args...); code != 0 {
			t.Fatalf("%q: exit %d (%q %q)", args, code, out, errOut)
		}
		open := s.orders.Open(s.dir, 1)
		if len(open) != 1 || open[0].Mark == "" || slices.Contains(wa.docIDs, open[0].Mark) || open[0].Mark != wa.ids[len(wa.ids)-1] {
			t.Fatalf("%q: open orders %+v, want the mark on the text %q", args, open, wa.ids)
		}
		want := []string{group + " O1 ", group + " " + open[0].Mark + " 💭"}
		if r := quietReactions(t, wa, 2); !slices.Equal(r, want) {
			t.Fatalf("%q: reactions %q, want %q", args, r, want)
		}
		s.closeOrders(1, "✅", open)
		reactionsSoon(t, wa, 3)
		os.Remove(orderbook.OrdersPath(s.dir, 1))
	}
}

func TestWalkieOwnNoticesLeaveTheThinkingEmojiAlone(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "K1", Text: "still working"}})
	reactionsSoon(t, wa, 1)
	clearReactions(wa)
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	if !watching.SendNotice(&c.Env, 1, "WATCHER PARKED: a reply", true) {
		t.Fatal("the watcher notice did not go out")
	}
	watching.RetryReached(&c.Env, 1, &watching.RetryState{Alarmed: true})
	if code := outbound.SendOpt(&c.Env, context.Background(), outbound.SendOptions{N: 1, Ask: true, KeepThinking: true, Text: "Allow Bash?"}); code != 0 {
		t.Fatalf("the permission prompt did not go out: exit %d", code)
	}
	// All three went out, so each one had its chance to move the emoji.
	if len(wa.sent) != 3 {
		t.Fatalf("sent %q, want the parked notice, the retry notice and the prompt", wa.sent)
	}
	if r := quietReactions(t, wa, 0); len(r) != 0 {
		t.Fatalf("reactions %q, a walkie notice moved the thinking emoji", r)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].Mark != "" {
		t.Fatalf("open %+v, want K1 open with no mark", open)
	}
}

func TestSendCommandListsTheMessageIDOnce(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, out, errOut := runTestCLI(t, dir, "send", "1", "hello there")
	if code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.ids) != 1 {
		t.Fatalf("want one sent id, got %q", wa.ids)
	}
	if n := strings.Count(readSessionFile(t, dir, 1, "sent-ids"), wa.ids[0]); n != 1 {
		t.Fatalf("sent-ids lists the id %d times, want once: %q", n, readSessionFile(t, dir, 1, "sent-ids"))
	}
}

// sendLogDaemon is a fake daemon for the send command. It records each command it was asked
// and answers a send the way the table says.
type sendLogDaemon struct {
	mu   sync.Mutex
	cmds []string
	reqs []wire.Request
}

func (d *sendLogDaemon) requests() []wire.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.reqs)
}

func (d *sendLogDaemon) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.cmds)
}

// serveSendLog starts a fake daemon whose sends answer with refuse, and a session #1 with a
// group for the CLI to send to.
func serveSendLog(t *testing.T, refuse daemonapi.Response) (*sendLogDaemon, string) {
	t.Helper()
	return serveSendLogWith(t, refuse, refuse)
}

// serveSendLogWith refuses a file with refuseFile and a text with refuseText. An empty
// response takes the request.
func serveSendLogWith(t *testing.T, refuseFile, refuseText daemonapi.Response) (*sendLogDaemon, string) {
	t.Helper()
	d := &sendLogDaemon{}
	dir := servePlain(t, &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		d.mu.Lock()
		d.cmds = append(d.cmds, r.Cmd)
		d.reqs = append(d.reqs, r)
		d.mu.Unlock()
		switch r.Cmd {
		case "status":
			return daemonapi.Response{OK: true, Status: "linked"}
		case "send", "senddoc", "sendimage":
			refuse := refuseText
			if r.Cmd != "send" {
				refuse = refuseFile
			}
			if refuse.Error != "" {
				return refuse
			}
			return daemonapi.Response{OK: true, ID: "3EB0AAAA"}
		}
		return daemonapi.Response{OK: true}
	}})
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "group"), []byte("120363000000000001@g.us\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return d, dir
}

func TestSendMakesNoStatusRequest(t *testing.T) {
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	d, dir := serveSendLog(t, daemonapi.Response{})
	code, out, errOut := runTestCLI(t, dir, "send", "1", "hello")
	if code != 0 || !strings.Contains(out, "sent meow 3EB0AAAA") {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if slices.Contains(d.asked(), "status") {
		t.Fatalf("send asked the daemon for its status first: %v", d.asked())
	}
	if len(d.asked()) == 0 || d.asked()[0] != "send" {
		t.Fatalf("the first request should be the send itself, got %v", d.asked())
	}
}

// Whatever way the daemon cannot take a send, the user reads one line and gets one push.
func TestSendUnavailableDaemonPrintsOneLineAndPushes(t *testing.T) {
	line := "NOT SENT: the walkie daemon is unavailable or unlinked; run /walkie setup <phone>"
	linkRefusals := []struct {
		name   string
		status string
	}{{"unlinked", "unlinked"}, {"wrong account", "wrongaccount"}}
	for _, tc := range linkRefusals {
		for _, kind := range []string{"text", "doc", "image"} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				noPushEnv(t)
				t.Setenv("WALKIE_HARNESS", "Claude Code")
				n := newNoticeServer(t)
				d, dir := serveSendLog(t, daemonapi.Response{Error: "NOT SENT: linked to another account", Status: tc.status})
				topicState(t, dir, "walkie-abc")
				if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				args := []string{"send", "1", "hello"}
				switch kind {
				case "doc":
					doc := filepath.Join(dir, "note.md")
					os.WriteFile(doc, []byte("x"), 0o600)
					args = []string{"send", "1", "--doc", doc, "hello"}
				case "image":
					pic := filepath.Join(dir, "shot.png")
					writePicture(t, pic, "png", 3, 2)
					args = []string{"send", "1", "--image", pic, "hello"}
				}
				code, out, _ := runTestCLI(t, dir, args...)
				if code != 1 || strings.TrimSpace(out) != line {
					t.Fatalf("exit %d, out %q, want exit 1 and only %q", code, out, line)
				}
				pushes := n.got()
				if len(pushes) != 1 || !strings.Contains(pushes[0].body, "WhatsApp is unavailable") || pushes[0].priority != "high" {
					t.Fatalf("pushes %+v, want one high push saying WhatsApp is unavailable", pushes)
				}
				if slices.Contains(d.asked(), "status") {
					t.Fatalf("send asked for status: %v", d.asked())
				}
			})
		}
	}
	t.Run("not running", func(t *testing.T) {
		noPushEnv(t)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		n := newNoticeServer(t)
		_, dir := serveSendLog(t, daemonapi.Response{})
		topicState(t, dir, "walkie-abc")
		if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := platform.SpawnDaemon
		platform.SpawnDaemon = func(string) error { return daemonapi.ErrNoDaemon }
		t.Cleanup(func() { platform.SpawnDaemon = old })
		if err := os.Remove(filepath.Join(dir, "meow.sock")); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runTestCLI(t, dir, "send", "1", "hello")
		if code != 1 || strings.TrimSpace(out) != line {
			t.Fatalf("exit %d, out %q, want exit 1 and only %q", code, out, line)
		}
		if pushes := n.got(); len(pushes) != 1 || !strings.Contains(pushes[0].body, "WhatsApp is unavailable") {
			t.Fatalf("pushes %+v, want one unavailable push", pushes)
		}
	})
}

// A text send is one daemon request. The mark and the push ride it, so the sender makes no
// second call and opens no connection to the push server.
func TestSendIsOneRequest(t *testing.T) {
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	d, dir := serveSendLog(t, daemonapi.Response{})
	code, out, errOut := runTestCLI(t, dir, "send", "1", "hello")
	if code != 0 || out != "sent meow 3EB0AAAA\n" {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if !slices.Equal(d.asked(), []string{"send"}) {
		t.Fatalf("a text send asked %v, want only send", d.asked())
	}
	reqs := d.requests()
	if !reqs[0].Unread {
		t.Fatalf("the send should ask for the unread mark: %+v", reqs[0])
	}
	if reqs[0].Push != nil {
		t.Fatalf("no topic and no flag, so no push: %+v", reqs[0].Push)
	}
}

// The text goes first and carries the mark. When the file then fails, the CLI says the text
// went out, and nothing more is asked.
func TestDocumentCarriesItsQuietMark(t *testing.T) {
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	for _, kind := range []string{"--doc", "--image"} {
		t.Run(kind, func(t *testing.T) {
			d, dir := serveSendLogWith(t, daemonapi.Response{Error: "NOT SENT: rate limit (too many)"}, daemonapi.Response{})
			file := filepath.Join(dir, "note.md")
			if kind == "--image" {
				file = filepath.Join(dir, "shot.png")
				writePicture(t, file, "png", 3, 2)
			} else if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, _ := runTestCLI(t, dir, "send", "1", kind, file, "hello")
			if code != 1 || !strings.HasPrefix(out, "sent meow ") || !strings.HasSuffix(out, "the text went out; NOT SENT: rate limit (too many)\n") {
				t.Fatalf("exit %d, out %q", code, out)
			}
			want := "senddoc"
			if kind == "--image" {
				want = "sendimage"
			}
			if got := d.asked(); !slices.Equal(got, []string{"send", want}) {
				t.Fatalf("asked %v, want the text and the file only", got)
			}
			reqs := d.requests()
			if !reqs[0].Unread || !reqs[1].Unread {
				t.Fatalf("the text and the file should both carry the mark: %+v", reqs)
			}
		})
	}
}

// A file that may have gone out after its text keeps its id, so a reaction on it still finds
// this session.
func TestFileThatMayHaveGoneOutKeepsItsID(t *testing.T) {
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	_, dir := serveSendLogWith(t, daemonapi.Response{Error: "no answer from WhatsApp in time; the message may have gone out", ID: "3EB0BBBB"}, daemonapi.Response{})
	file := filepath.Join(dir, "note.md")
	statedir.WriteFile(file, "x")
	code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", file, "hello")
	if code != 1 || !strings.Contains(out, "the text went out; ") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	if got := readSessionFile(t, dir, 1, "sent-ids"); !strings.Contains(got, "3EB0BBBB") {
		t.Fatalf("sent-ids %q, want the id of the file that may have gone out", got)
	}
}

// linkDownRig is a state folder whose daemon refuses every send as unlinked, with a push topic
// and a push server, and a session #1 with a group.
func linkDownRig(t *testing.T) (*sendLogDaemon, *noticeServer, string) {
	t.Helper()
	noPushEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	n := newNoticeServer(t)
	d, dir := serveSendLog(t, daemonapi.Response{Error: "NOT SENT: no account is linked", Status: "unlinked"})
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return d, n, dir
}

// A send that asks for the emergency push gets one push when the link is down: the unavailable
// news, as before the status request went away. Not that and the emergency push together.
func TestSendEmergencyOnALinkDownSendPushesOnce(t *testing.T) {
	for _, kind := range []string{"text", "doc"} {
		t.Run(kind, func(t *testing.T) {
			_, n, dir := linkDownRig(t)
			args := []string{"send", "1", "--notify-emergency", "watcher stopped"}
			if kind == "doc" {
				doc := filepath.Join(dir, "note.md")
				os.WriteFile(doc, []byte("x"), 0o600)
				args = []string{"send", "1", "--notify-emergency", "--doc", doc, "watcher stopped"}
			}
			code, out, _ := runTestCLI(t, dir, args...)
			if code != 1 || !strings.Contains(out, "the walkie daemon is unavailable or unlinked") {
				t.Fatalf("exit %d, out %q, want the unavailable line", code, out)
			}
			pushes := n.got()
			if len(pushes) != 1 || !strings.Contains(pushes[0].body, "WhatsApp is unavailable") {
				t.Fatalf("pushes %+v, want only the unavailable push", pushes)
			}
		})
	}
}

// progressClockAt pins the cadence clock for one test, and returns a function that moves it,
// so a test reaches the five-minute boundary without waiting.
func progressClockAt(t *testing.T, at time.Time) func(time.Time) {
	t.Helper()
	old := orderbook.ProgressClock
	orderbook.ProgressClock = func() time.Time { return at }
	t.Cleanup(func() { orderbook.ProgressClock = old })
	return func(next time.Time) { orderbook.ProgressClock = func() time.Time { return next } }
}

// A plain agent text is routine progress: after one reaches the group, the next waits five
// minutes. A held-back one is a success that sends, queues, charges, marks and pushes nothing.
func TestSendProgressHeldBackWithinFiveMinutes(t *testing.T) {
	noPushEnv(t)
	s, wa, dir, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	n := newNoticeServer(t)
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "--notify", "started on the plan"); code != 0 {
		t.Fatalf("the first progress: exit %d (%q)", code, errOut)
	}
	pushesBefore := len(n.got())
	hourBefore, groupBefore := s.limit.Used(time.Now(), group)
	idsBefore := readSessionFile(t, dir, 1, "sent-ids")
	wa.sent, wa.ids = nil, nil
	for len(wa.marks) > 0 {
		<-wa.marks
	}

	code, out, errOut := runTestCLI(t, dir, "send", "1", "--notify", "still running the tests")
	if code != 0 {
		t.Fatalf("held-back progress is a success: exit %d (%q %q)", code, out, errOut)
	}
	if !strings.Contains(out, "held back") || strings.Contains(out, "sent meow") || strings.Contains(out, "queued meow") {
		t.Fatalf("held-back progress prints one line and no receipt: %q", out)
	}
	if !regexp.MustCompile(`may go after [0-2][0-9]:[0-5][0-9];`).MatchString(out) {
		t.Fatalf("the next update should name a local time: %q", out)
	}
	if len(wa.sent) != 0 || len(wa.ids) != 0 {
		t.Fatalf("nothing should reach WhatsApp: sent %q ids %q", wa.sent, wa.ids)
	}
	if len(wa.marks) != 0 {
		t.Fatalf("a held-back progress must not mark the phone unread")
	}
	if len(n.got()) != pushesBefore {
		t.Fatalf("a held-back progress must not push: %+v", n.got())
	}
	if hour, inGroup := s.limit.Used(time.Now(), group); hour != hourBefore || inGroup != groupBefore {
		t.Fatalf("a held-back progress took a slot: hour %d group %d, want %d %d", hour, inGroup, hourBefore, groupBefore)
	}
	if items, _ := s.out.Items(group); len(items) != 0 {
		t.Fatalf("a held-back progress must not queue: %+v", items)
	}
	if got := readSessionFile(t, dir, 1, "sent-ids"); got != idsBefore {
		t.Fatalf("a held-back progress registered an id: %q, want %q", got, idsBefore)
	}
}

func TestSendProgressGoesOutAfterFiveMinutes(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	move := progressClockAt(t, progressBase)
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "first update"); code != 0 {
		t.Fatalf("first progress: exit %d (%q)", code, errOut)
	}
	wa.sent = nil
	move(progressBase.Add(orderbook.ProgressWindow))
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "second update"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("five minutes later: exit %d, out %q (%q)", code, out, errOut)
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "second update") {
		t.Fatalf("sent %q", wa.sent)
	}
}

// Routine progress never waits in the outbox: a message the user would read later is not
// progress. An answer still queues the way it always did.
func TestSendProgressIsSuppressedInsteadOfQueued(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	s.limit = delivery.NewLimiter(1, 10, 60)
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "started"); code != 0 {
		t.Fatalf("first progress: exit %d (%q)", code, errOut)
	}
	wa.sent = nil
	// Cadence must pass while the real hourly cap remains exhausted.
	progressClockAt(t, progressBase.Add(orderbook.ProgressWindow))
	code, out, _ := runTestCLI(t, dir, "send", "1", "more progress")
	if code != 0 || !strings.Contains(out, "held back") {
		t.Fatalf("a full limit holds progress back: exit %d, out %q", code, out)
	}
	if items, _ := s.out.Items(group); len(items) != 0 {
		t.Fatalf("held-back progress queued: %+v", items)
	}
	code, out, _ = runTestCLI(t, dir, "send", "1", "--done", "the answer")
	if code != 0 || !strings.HasPrefix(out, "queued meow ") {
		t.Fatalf("an answer still queues: exit %d, out %q", code, out)
	}
	if items, _ := s.out.Items(group); len(items) != 1 {
		t.Fatalf("the answer should wait in the outbox, got %+v", items)
	}
}

func TestSendStartReportsOncePerOrder(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	progressClockAt(t, progressBase)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "build it"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("the order's start: exit %d, out %q (%q)", code, out, errOut)
	}
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q", wa.sent)
	}
	wa.sent = nil
	code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it")
	if code != 0 || !strings.Contains(out, "already reported") {
		t.Fatalf("a repeated start: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a repeated start went out: %q", wa.sent)
	}
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "and this too"}})
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on the new order"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("a new order's start: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q, want the new order's start", wa.sent)
	}
}

// A start that WhatsApp refused must not count as reported, or the user never hears it began.
func TestSendStartRetriedAfterAKnownFailure(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	progressClockAt(t, progressBase)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "build it"}})
	wa.sendErr = errors.New("refused")
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 1 || !strings.Contains(out, "NOT SENT") {
		t.Fatalf("a refused start: exit %d, out %q", code, out)
	}
	wa.sendErr = nil
	wa.sent = nil
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("the retried start: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q", wa.sent)
	}
}

func TestSendBlockerGoesOutImmediately(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	progressClockAt(t, progressBase)
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "started"); code != 0 {
		t.Fatalf("first progress: exit %d (%q)", code, errOut)
	}
	wa.sent = nil
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--notify", "a plain update"); code != 0 || !strings.Contains(out, "held back") {
		t.Fatalf("--notify alone must not bypass: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("--notify alone went out: %q", wa.sent)
	}
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--blocker", "need the API key"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("a blocker: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "need the API key") {
		t.Fatalf("sent %q, want the blocker at once", wa.sent)
	}
}

func TestSendDoneBypassesAndResetsTheTimer(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	move := progressClockAt(t, progressBase)
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "started"); code != 0 {
		t.Fatalf("first progress: exit %d (%q)", code, errOut)
	}
	wa.sent = nil
	move(progressBase.Add(time.Minute))
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--done", "the answer"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("the final answer: exit %d, out %q", code, out)
	}
	wa.sent = nil
	if code, out, _ := runTestCLI(t, dir, "send", "1", "one more thought"); code != 0 || !strings.Contains(out, "held back") {
		t.Fatalf("the answer should reset the timer: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("sent %q", wa.sent)
	}
}

// A file the user asked for carries its caption at once, even inside the window.
func TestSendMediaCaptionBypassesTheProgressGuard(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	progressClockAt(t, progressBase)
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "started"); code != 0 {
		t.Fatalf("first progress: exit %d (%q)", code, errOut)
	}
	wa.sent = nil
	doc := filepath.Join(dir, "note.md")
	if err := os.WriteFile(doc, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--doc", doc, "the file you asked for"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("the caption: exit %d, out %q (%q)", code, out, errOut)
	}
	if len(wa.sent) != 2 || !strings.HasSuffix(wa.sent[0], "the file you asked for") || !strings.HasPrefix(wa.sent[1], "doc ") {
		t.Fatalf("sent %q, want the text and then the file", wa.sent)
	}
}

// A send that may have gone out counts as activity, so the next progress waits.
func TestSendProgressCountsAnUncertainSend(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	old := sendBudget
	sendBudget = 0
	t.Cleanup(func() { sendBudget = old })
	wa.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	got := s.handleCtx(ctx, wire.Request{Cmd: "send", To: group, Text: "on it", Parts: map[string]string{"progress": "move"}})
	cancel()
	wa.hang = false
	if got.ID == "" || !strings.Contains(got.Error, "may have gone out") {
		t.Fatalf("send %+v, want an uncertain send", got)
	}
	if ok, _, err := orderbook.ProgressAllowed(s.dir, group, progressBase.Add(time.Minute)); ok || err != nil {
		t.Fatalf("an uncertain send should count as activity: ok=%v err=%v", ok, err)
	}
	_ = dir
}

// A send WhatsApp refused is no activity: the next progress still passes as the first one.
func TestSendProgressIgnoresAKnownFailure(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	wa.sendErr = errors.New("refused")
	if code, out, _ := runTestCLI(t, dir, "send", "1", "started"); code != 1 || !strings.Contains(out, "NOT SENT") {
		t.Fatalf("a refused progress: exit %d, out %q", code, out)
	}
	wa.sendErr = nil
	wa.sent = nil
	if ok, _, err := orderbook.ProgressAllowed(s.dir, group, progressBase); !ok || err != nil {
		t.Fatalf("a refused send must not start the window: ok=%v err=%v", ok, err)
	}
}

// Two routine sends that start from the same observation admit only one: the daemon answers
// one request at a time, and the first records its five minutes before the second is read.
func TestSendProgressAdmitsOneOfTwoAtOnce(t *testing.T) {
	s, wa, _, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(wire.Request{Cmd: "send", To: group, Text: "progress", Parts: map[string]string{"progress": "move"}})
		}()
	}
	wg.Wait()
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q, want one admission", wa.sent)
	}
}

// A start that waited in the outbox and was then set aside never reached the chat, so its order
// still owes the user a start report.
func TestSendStartQueuedAndSetAsideStaysOwed(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	s.limit = delivery.NewLimiter(0, 0, 0)
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 || !strings.HasPrefix(out, "queued meow ") {
		t.Fatalf("the start should queue: exit %d, out %q", code, out)
	}
	items, _ := s.out.Items(group)
	if len(items) != 1 {
		t.Fatalf("queued %+v", items)
	}
	// Three refusals set the item aside: nothing reached the group, so the start is owed again.
	outbound.SetAside(s.dir, &s.orders, s.out, items[0], delivery.ReadSessions(dir, time.Now()), "refused")
	wa.sent = nil
	s.limit = delivery.NewLimiter(60, 60, 60)
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("the start should be owed again: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "on it") {
		t.Fatalf("sent %q", wa.sent)
	}
}

// A final answer that happens to carry --start still goes: the start gate covers a start report
// alone, never a message that answers the user.
func TestSendStartWithDoneStillSendsTheAnswer(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	progressClockAt(t, progressBase)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	if code, _, errOut := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 {
		t.Fatalf("start: exit %d (%q)", code, errOut)
	}
	wa.sent = nil
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "--done", "all done"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("start and done: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "all done") {
		t.Fatalf("sent %q, want the answer at once", wa.sent)
	}
}

// /new sets a group's whole backlog aside, so a start that waited there is owed again too.
func TestSendStartQueuedAndClearedStaysOwed(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	progressClockAt(t, progressBase)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	s.limit = delivery.NewLimiter(0, 0, 0)
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 || !strings.HasPrefix(out, "queued meow ") {
		t.Fatalf("the start should queue: exit %d, out %q", code, out)
	}
	outbound.SetAsideGroup(s.dir, &s.orders, s.out, 1, group, "the chat was cleared")
	wa.sent = nil
	s.limit = delivery.NewLimiter(60, 60, 60)
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "on it"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
		t.Fatalf("the start should be owed again: exit %d, out %q", code, out)
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "on it") {
		t.Fatalf("sent %q", wa.sent)
	}
}

func TestSendProgressInvalidStateBlocksOnlyRoutine(t *testing.T) {
	noPushEnv(t)
	s, wa, dir, group := sendTestSession(t)
	if err := orderbook.NoteProgress(s.dir, group, progressBase); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orderbook.ProgressPath(s.dir, group), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	idsBefore := readSessionFile(t, dir, 1, "sent-ids")
	idCount := wa.idCount
	sentBefore, slotsBefore, queuedBefore := len(wa.sent), len(s.limit.Sent), s.out.Count(group)
	code, out, _ := runTestCLI(t, dir, "send", "1", "routine update")
	if code != 1 || !strings.Contains(out, "progress cadence") {
		t.Fatalf("invalid state admitted routine progress: exit %d %q", code, out)
	}
	if len(wa.sent) != sentBefore || wa.idCount != idCount || len(s.limit.Sent) != slotsBefore || s.out.Count(group) != queuedBefore || readSessionFile(t, dir, 1, "sent-ids") != idsBefore {
		t.Fatal("rejected routine progress changed send state")
	}
	for _, flag := range []string{"--done", "--ask", "--start", "--blocker"} {
		if code, out, errOut := runTestCLI(t, dir, "send", "1", flag, "important"); code != 0 || !strings.HasPrefix(out, "sent meow ") {
			t.Fatalf("%s blocked: exit %d %q %q", flag, code, out, errOut)
		}
	}
	if len(wa.sent) != sentBefore+4 {
		t.Fatalf("important sends: %q", wa.sent)
	}
}

// A text that starts the five-minute window says when the next routine update may go, so
// the agent never has to work the time out itself.
func TestSendPrintsTheNextProgressTime(t *testing.T) {
	noPushEnv(t)
	_, _, dir, _ := sendTestSession(t)
	move := progressClockAt(t, progressBase)
	next := progressBase.Add(orderbook.ProgressWindow).Format("15:04")
	code, out, errOut := runTestCLI(t, dir, "send", "1", "plain update")
	if code != 0 || !strings.Contains(out, "sent meow ") || !strings.HasSuffix(strings.TrimSpace(out), "; next progress after "+next) {
		t.Fatalf("plain send: exit %d %q %q, want the next progress time %s", code, out, errOut, next)
	}
	// An answer skips the window, but it starts it again, so it says the time too.
	move(progressBase.Add(time.Minute))
	nextAfterDone := progressBase.Add(time.Minute + orderbook.ProgressWindow).Format("15:04")
	if _, out, _ := runTestCLI(t, dir, "send", "1", "--done", "all done"); !strings.HasSuffix(strings.TrimSpace(out), "; next progress after "+nextAfterDone) {
		t.Fatalf("--done send printed %q, want the next progress time %s", out, nextAfterDone)
	}
	// A held-back text prints what it always printed.
	move(progressBase.Add(2 * time.Minute))
	if _, out, _ := runTestCLI(t, dir, "send", "1", "too soon"); !strings.HasPrefix(out, "progress held back; the next update may go after ") || strings.Contains(out, "next progress after") {
		t.Fatalf("held-back send printed %q", out)
	}
}

// A closing send says how many orders it closed; no other send line changes.
func TestClosingSendSaysWhatItClosed(t *testing.T) {
	orders := func(k int) string {
		var b strings.Builder
		for i := 1; i <= k; i++ {
			fmt.Fprintf(&b, `{"id":"O%d","chat":"c","text":"x"}`+"\n", i)
		}
		return b.String()
	}
	cases := []struct {
		name   string
		open   int
		args   []string
		suffix string
	}{
		{"--done over two", 2, []string{"--done", "all done"}, "; closed 2 orders"},
		{"--done over one", 1, []string{"--done", "all done"}, "; closed 1 order"},
		{"--done over none", 0, []string{"--done", "all done"}, "; closed no order"},
		{"--ask over two", 2, []string{"--ask", "which one?"}, "; closed 2 orders"},
		{"plain", 2, []string{"progress"}, ""},
		{"--start", 2, []string{"--start", "starting"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			d := doctorSession(t, s, dir, 1)
			if tc.open > 0 {
				statedir.WriteFile(filepath.Join(d, "open-orders"), orders(tc.open))
				for i := 1; i <= tc.open; i++ {
					putDelivery(t, dir, 1, fmt.Sprintf("O%d", i), delivery.AdmissionConfirmed)
				}
			}
			code, out, errOut := runTestCLI(t, dir, append([]string{"send", "1"}, tc.args...)...)
			if code != 0 {
				t.Fatalf("exit %d %q %q", code, out, errOut)
			}
			line := strings.TrimSpace(out)
			if tc.suffix == "" && strings.Contains(line, "closed") {
				t.Fatalf("line %q, want no count", line)
			}
			if tc.suffix != "" && !strings.Contains(line, tc.suffix) {
				t.Fatalf("line %q, want %q", line, tc.suffix)
			}
		})
	}
}

// useFakeReviewBrowser points send --review at a fake browser, so no test starts Chromium.
func useFakeReviewBrowser(t *testing.T, b *fakeBrowser, onPath ...string) {
	t.Helper()
	old := outbound.NewReviewTools
	outbound.NewReviewTools = func() delivery.ReviewTools { return linuxTools(b, onPath...) }
	t.Cleanup(func() { outbound.NewReviewTools = old })
}

func TestSendReview(t *testing.T) {
	spec := func(t *testing.T, dir string) string {
		p := filepath.Join(dir, "design.md")
		statedir.WriteFile(p, "# Design\n")
		return p
	}
	t.Run("on: the text goes first, then the PDF, and the temp dir is gone", func(t *testing.T) {
		_, wa, dir, group := sendTestSession(t)
		b := &fakeBrowser{mode: "ok"}
		useFakeReviewBrowser(t, b, "chromium")
		code, out, errOut := runTestCLI(t, dir, "send", "1", "--review", spec(t, dir), "--ask", "ok?")
		if code != 0 || strings.Contains(out, "review:") {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
		if len(wa.sent) != 2 || wa.sent[1] != "doc "+group+" design.pdf" {
			t.Fatalf("sent %q, want the text then the PDF", wa.sent)
		}
		var pdf string
		for _, a := range b.args {
			if strings.HasPrefix(a, "--print-to-pdf=") {
				pdf = strings.TrimPrefix(a, "--print-to-pdf=")
			}
		}
		if _, err := os.Stat(filepath.Dir(pdf)); pdf == "" || !os.IsNotExist(err) {
			t.Fatalf("the temp dir of %q stayed: %v", pdf, err)
		}
	})
	t.Run("a review file carries the id of its spec, or its file name", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"---\ntitle: X\nid: SPC-0001\nhash: abc1234\n---\n\n# Design\n", "`SPC-0001`"},
			{"# Design\n", "`design.md`"},
			{"---\ntitle: X\nid: \"\"\n---\n\n# Design\n", "`design.md`"},
		} {
			_, wa, dir, _ := sendTestSession(t)
			useFakeReviewBrowser(t, &fakeBrowser{mode: "ok"}, "chromium")
			p := filepath.Join(dir, "design.md")
			statedir.WriteFile(p, c.src)
			if code, out, _ := runTestCLI(t, dir, "send", "1", "--review", p, "ok?"); code != 0 {
				t.Fatalf("exit %d out %q", code, out)
			}
			if len(wa.captions) != 1 || wa.captions[0] != c.want {
				t.Fatalf("captions %q, want [%q]", wa.captions, c.want)
			}
		}
	})
	t.Run("a fallback says why before the send result and sends the markdown", func(t *testing.T) {
		_, wa, dir, group := sendTestSession(t)
		useFakeReviewBrowser(t, &fakeBrowser{mode: "ok"})
		code, out, _ := runTestCLI(t, dir, "send", "1", "--review", spec(t, dir), "ok?")
		review, sent := strings.Index(out, "review: "), strings.Index(out, "sent meow")
		if code != 0 || review < 0 || sent < review || !strings.Contains(out, "no Chromium browser found") {
			t.Fatalf("exit %d out %q", code, out)
		}
		if len(wa.sent) != 2 || wa.sent[1] != "doc "+group+" design.md" {
			t.Fatalf("sent %q, want the text then the markdown", wa.sent)
		}
	})
	t.Run("off: only the text goes, and --doc still sends its file", func(t *testing.T) {
		_, wa, dir, group := sendTestSession(t)
		b := &fakeBrowser{mode: "ok"}
		useFakeReviewBrowser(t, b, "chromium")
		runTestCLI(t, dir, "review", "1", "off")
		code, out, _ := runTestCLI(t, dir, "send", "1", "--review", spec(t, dir), "ok?")
		if code != 0 || !strings.Contains(out, "skipped: review sends are off") || b.name != "" {
			t.Fatalf("exit %d out %q browser %q", code, out, b.name)
		}
		if len(wa.sent) != 1 || strings.HasPrefix(wa.sent[0], "doc ") {
			t.Fatalf("sent %q, want only the text", wa.sent)
		}
		wa.sent = nil
		if code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", spec(t, dir), "asked"); code != 0 || len(wa.sent) != 2 || wa.sent[1] != "doc "+group+" design.md" {
			t.Fatalf("--doc while off: exit %d out %q sent %q", code, out, wa.sent)
		}
		// On again, a review document goes out as a PDF once more.
		runTestCLI(t, dir, "review", "1", "on")
		wa.sent = nil
		if code, out, _ := runTestCLI(t, dir, "send", "1", "--review", spec(t, dir), "ok?"); code != 0 || len(wa.sent) != 2 || wa.sent[1] != "doc "+group+" design.pdf" {
			t.Fatalf("--review after on: exit %d out %q sent %q", code, out, wa.sent)
		}
	})
}

// fakeBrowser stands in for Chromium. It records the arguments and the page it was given,
// then does what the case asks: write a PDF, write an empty one, fail, or hang.
type fakeBrowser struct {
	mode string // "ok", "empty", "none", "fail" or "hang"
	name string
	args []string
	page string
}

func (b *fakeBrowser) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	b.name, b.args = name, args
	var out string
	for _, a := range args {
		if strings.HasPrefix(a, "--print-to-pdf=") {
			out = strings.TrimPrefix(a, "--print-to-pdf=")
		}
		if strings.HasPrefix(a, "file://") {
			page, _ := os.ReadFile(strings.TrimPrefix(a, "file://"))
			b.page = string(page)
		}
	}
	switch b.mode {
	case "ok":
		return nil, os.WriteFile(out, []byte("%PDF-1.4 fake"), 0o600)
	case "empty":
		return nil, os.WriteFile(out, nil, 0o600)
	case "fail":
		return nil, errors.New("exit status 1")
	case "hang":
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

// linuxTools says which browser names are on PATH, the way platform.LookProgram would.
func linuxTools(b *fakeBrowser, onPath ...string) delivery.ReviewTools {
	return delivery.ReviewTools{
		Goos:   "linux",
		IsFile: func(string) bool { return false },
		LookPath: func(name string) (string, error) {
			for _, p := range onPath {
				if p == name {
					return "/usr/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		Run: b.run,
	}
}
