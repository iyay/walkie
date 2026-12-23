package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"walkie/internal/wire"
)

// chatRig is a test server with two session groups, A and B, each with a live session, and one
// real inbound worker in front of it. Downloads are fakes that wait for the test.
type chatRig struct {
	t    *testing.T
	s    *server
	in   *inbound
	dir  string
	a, b string
	// handle is the real event handler, for the events that carry no download.
	handle func(interface{})
}

func newChatRig(t *testing.T) *chatRig {
	t.Helper()
	s, _, dir := newTestServer(t)
	r := &chatRig{t: t, s: s, in: newInbound(), dir: dir}
	r.a, r.b = makeGroup(t, s, "@1"), makeGroup(t, s, "@2")
	liveSession(t, dir, 1, r.a)
	liveSession(t, dir, 2, r.b)
	r.handle = eventHandler(s, nil, r.in, newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
	return r
}

// download is a fake photo download. It says it started, then waits until the test lets it go.
type download struct {
	started chan struct{}
	release chan struct{}
	err     error
}

func newDownload() *download {
	return &download{started: make(chan struct{}), release: make(chan struct{})}
}

func (d *download) fetch(ctx context.Context) ([]byte, error) {
	close(d.started)
	select {
	case <-d.release:
		return []byte("bytes"), d.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// photo puts a photo message with the given download on the inbound worker.
func (r *chatRig) photo(chat, id string, d *download) {
	r.in.putMessage(r.s, wire.InMsg{Chat: chat, ID: id, Text: id, Image: d.fetch})
}

func (r *chatRig) from(chat string) types.MessageSource {
	group, _ := types.ParseJID(chat)
	me := types.NewJID("62800000001", types.DefaultUserServer)
	return types.MessageSource{Chat: group, IsGroup: true, Sender: me, IsFromMe: true}
}

// text and react send an event through the real event handler.
func (r *chatRig) text(chat, id string) {
	r.handle(&events.Message{Info: types.MessageInfo{MessageSource: r.from(chat), ID: id, Timestamp: time.Now()}, Message: &waE2E.Message{Conversation: proto.String(id)}})
}

func (r *chatRig) react(chat, id, target string) {
	r.handle(&events.Message{Info: types.MessageInfo{MessageSource: r.from(chat), ID: id, Timestamp: time.Now()}, Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍"), Key: &waCommon.MessageKey{ID: proto.String(target)}}}})
}

// reached waits until the inbound worker has run everything put before this call. Whatever it
// can finish itself is finished by then; only work handed to a chat worker may still wait.
func (r *chatRig) reached() {
	r.t.Helper()
	done := make(chan struct{})
	r.in.put(func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the inbound worker is stuck")
	}
}

// idle waits until every event put so far is finished, chat workers included.
func (r *chatRig) idle() {
	r.t.Helper()
	waitIdle(r.t, r.in)
}

func waitIdle(t *testing.T, in *inbound) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		in.mu.Lock()
		left, lines := in.pending, len(in.lines)
		in.mu.Unlock()
		if left == 0 && lines == 0 {
			return
		}
		select {
		case <-in.changed:
		case <-deadline:
			t.Fatalf("events still pending: %d, chat lines %d", left, lines)
		}
	}
}

// queue is a session's queue as "kind:id" strings, in order.
func (r *chatRig) queue(n int) []string {
	r.t.Helper()
	var out []string
	for _, it := range readQueue(r.t, r.dir, n) {
		out = append(out, it.Kind+":"+it.ID)
	}
	return out
}

func (r *chatRig) want(n int, want ...string) {
	r.t.Helper()
	if got := r.queue(n); !reflect.DeepEqual(got, want) {
		r.t.Fatalf("session %d queue %v, want %v", n, got, want)
	}
}

func started(t *testing.T, d *download) {
	t.Helper()
	select {
	case <-d.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the download never started")
	}
}

func TestInboundMediaInOneChatDoesNotHoldAnotherChat(t *testing.T) {
	r := newChatRig(t)
	a := newDownload()
	r.photo(r.a, "pic-a", a)
	started(t, a)
	r.text(r.b, "text-b")
	r.reached()
	r.want(2, "ORDER:text-b")
	r.want(1)
	close(a.release)
	r.idle()
	r.want(1, "ORDER:pic-a")
	r.want(2, "ORDER:text-b")
}

func TestInboundTextBehindMediaWaitsInItsChat(t *testing.T) {
	r := newChatRig(t)
	a := newDownload()
	r.photo(r.a, "pic-a", a)
	started(t, a)
	r.text(r.a, "text-a")
	r.text(r.b, "text-b")
	r.reached()
	r.want(1)
	r.want(2, "ORDER:text-b")
	close(a.release)
	r.idle()
	r.want(1, "ORDER:pic-a", "ORDER:text-a")
}

func TestInboundReactionBehindMediaWaitsInItsChat(t *testing.T) {
	r := newChatRig(t)
	a := newDownload()
	r.photo(r.a, "pic-a", a)
	started(t, a)
	r.react(r.a, "react-a", "SENT1")
	r.reached()
	r.want(1)
	close(a.release)
	r.idle()
	r.want(1, "ORDER:pic-a", "REACTION:react-a")
}

func TestInboundTwoMediaInOneChatKeepTheirOrder(t *testing.T) {
	r := newChatRig(t)
	first, second := newDownload(), newDownload()
	r.photo(r.a, "pic-1", first)
	started(t, first)
	r.photo(r.a, "pic-2", second)
	r.text(r.a, "text-a")
	r.reached()
	select {
	case <-second.started:
		t.Fatal("the second download started before the first one ended")
	default:
	}
	r.want(1)
	close(first.release)
	started(t, second)
	close(second.release)
	r.idle()
	r.want(1, "ORDER:pic-1", "ORDER:pic-2", "ORDER:text-a")
}

func TestInboundFailedDownloadStillQueuesAndFreesTheChat(t *testing.T) {
	r := newChatRig(t)
	a := newDownload()
	a.err = errors.New("gone")
	r.photo(r.a, "pic-a", a)
	started(t, a)
	r.text(r.a, "text-a")
	r.reached()
	r.want(1)
	close(a.release)
	r.idle()
	r.want(1, "ORDER:pic-a", "ORDER:text-a")
	if got := readQueue(t, r.dir, 1)[0].Text; got != "[image (not downloaded)] pic-a" {
		t.Fatalf("a failed download left %q", got)
	}
	// The line is gone, so the next event of the chat is handled on the inbound worker again.
	r.text(r.a, "text-later")
	r.reached()
	r.want(1, "ORDER:pic-a", "ORDER:text-a", "ORDER:text-later")
}

func TestInboundChatWithNothingInFlightStaysOnTheInboundWorker(t *testing.T) {
	r := newChatRig(t)
	r.text(r.a, "text-1")
	r.react(r.a, "react-1", "SENT1")
	r.reached()
	// Nothing waited for a chat worker: it is all queued once the inbound worker is past it.
	r.want(1, "ORDER:text-1", "REACTION:react-1")
	r.in.mu.Lock()
	lines := len(r.in.lines)
	r.in.mu.Unlock()
	if lines != 0 {
		t.Fatalf("%d chat lines for a chat with no media", lines)
	}
}

func TestExitWaitsForEventsOnAChatWorker(t *testing.T) {
	r := newChatRig(t)
	rig, d := newDaemonExitRig(t, 5*time.Second)
	d.in = r.in
	a := newDownload()
	r.photo(r.a, "pic-a", a)
	started(t, a)
	r.text(r.a, "text-a")
	r.reached()
	go d.quit(1, false)
	select {
	case <-rig.intake:
	case <-time.After(5 * time.Second):
		t.Fatal("the exit never began")
	}
	select {
	case code := <-rig.exited:
		t.Fatalf("exit %d came while a chat worker held events", code)
	case <-time.After(200 * time.Millisecond):
	}
	close(a.release)
	rig.waitExit(t)
	// The exit came only after both events reached the queue, in order.
	r.want(1, "ORDER:pic-a", "ORDER:text-a")
}

// A chat worker writes the inbox under s.mu, so the logout writes its line under s.mu too:
// two writers, one lock.
func TestLogoutWritesItsInboxLineUnderTheStateLock(t *testing.T) {
	s, _, dir := newTestServer(t)
	exited := make(chan int, 1)
	s.exit = func(code int) { exited <- code }
	s.mu.Lock()
	go s.onLoggedOut()
	select {
	case <-exited:
		t.Fatal("the logout went on while the state lock was held")
	case <-time.After(200 * time.Millisecond):
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl")); len(b) != 0 {
		t.Fatalf("the inbox line came without the state lock: %s", b)
	}
	s.mu.Unlock()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the logout never ended")
	}
	if b := mustRead(t, filepath.Join(dir, "inbox.jsonl")); !strings.Contains(string(b), `"linkdropped"`) {
		t.Fatalf("no linkdropped line: %s", b)
	}
}
