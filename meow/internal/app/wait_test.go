package app

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/platform"
	"walkie/internal/wire"
)

// serveTest runs the server on a socket in a temp folder, the way the daemon does.
func serveTest(t *testing.T, s *server, dir string) string {
	t.Helper()
	// The socket lives in the state folder, where the daemon and the CLI both look for it.
	sock := filepath.Join(dir, "meow.sock")
	ln, err := platform.ListenSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	go s.serve(ln)
	t.Cleanup(func() { ln.Close() })
	return sock
}

// waitConn opens a wait or peek for session n and returns a reader for the server's lines.
func waitConn(t *testing.T, sock, cmd string, n int) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	json.NewEncoder(c).Encode(wire.Request{Cmd: cmd, To: strconv.Itoa(n)})
	return c, bufio.NewReader(c)
}

// nextLine reads the next non-keepalive line within a short time, or fails.
func nextLine(t *testing.T, c net.Conn, r *bufio.Reader) daemonapi.Response {
	t.Helper()
	for {
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		var resp daemonapi.Response
		if json.Unmarshal(line, &resp) != nil {
			t.Fatalf("bad line %q", line)
		}
		if !resp.Keepalive {
			return resp
		}
	}
}

func queueIDs(t *testing.T, dir string, n int) string {
	t.Helper()
	var ids []string
	for _, r := range readQueue(t, dir, n) {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ",")
}

func TestWaitHandsOutQueuedItemsAndAckTrimsThem(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M1", Text: "halo"})

	c, r := waitConn(t, sock, "wait", 1)
	got := nextLine(t, c, r)
	if !got.OK || len(got.Items) != 1 || got.Items[0].ID != "M1" {
		t.Fatalf("wait %+v", got)
	}
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	if a := nextLine(t, c, r); !a.OK {
		t.Fatalf("ack %+v", a)
	}
	if q := queueIDs(t, dir, 1); q != "" {
		t.Fatalf("queue after ack %q", q)
	}
}

func TestWaitBlocksUntilAnItemComes(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	c, r := waitConn(t, sock, "wait", 1)
	// While a session waits, a send and an incoming message go through: wait holds no lock.
	time.Sleep(50 * time.Millisecond)
	if resp := s.handle(wire.Request{Cmd: "send", To: firstGroup, Text: "x"}); !resp.OK {
		t.Fatalf("send while waiting %+v", resp)
	}
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M2", Text: "lanjut"})
	if got := nextLine(t, c, r); len(got.Items) != 1 || got.Items[0].ID != "M2" {
		t.Fatalf("wait %+v", got)
	}
}

func TestDroppedConnectionHandsItemsOutAgain(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M1", Text: "halo"})
	c, r := waitConn(t, sock, "wait", 1)
	nextLine(t, c, r)
	c.Close() // no ack
	// The next wait gets the same item: it never left the queue. The daemon frees the closed
	// wait's slot on its own goroutine, so a dial that lands in the same instant is refused
	// once; a second wait that is genuinely concurrent stays refused.
	var got daemonapi.Response
	deadline := time.Now().Add(time.Second)
	for {
		c2, r2 := waitConn(t, sock, "wait", 1)
		got = nextLine(t, c2, r2)
		if got.OK || !strings.Contains(got.Error, "already has a wait open") || time.Now().After(deadline) {
			c2.Close()
			break
		}
		c2.Close()
		time.Sleep(10 * time.Millisecond)
	}
	if len(got.Items) != 1 || got.Items[0].ID != "M1" {
		t.Fatalf("second wait %+v", got)
	}
}

func TestSecondWaitIsRefusedAndPeekStillWorks(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	c1, r1 := waitConn(t, sock, "wait", 1)
	time.Sleep(50 * time.Millisecond)
	c2, r2 := waitConn(t, sock, "wait", 1)
	if got := nextLine(t, c2, r2); got.OK {
		t.Fatalf("second wait %+v", got)
	}
	// peek answers at once, with nothing, while the wait is open.
	c3, r3 := waitConn(t, sock, "peek", 1)
	if got := nextLine(t, c3, r3); !got.OK || len(got.Items) != 0 {
		t.Fatalf("empty peek %+v", got)
	}
	// An item the open wait holds is not handed to a peek as well.
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M3", Text: "x"})
	if got := nextLine(t, c1, r1); len(got.Items) != 1 || got.Items[0].ID != "M3" {
		t.Fatalf("wait %+v", got)
	}
	c4, r4 := waitConn(t, sock, "peek", 1)
	if got := nextLine(t, c4, r4); len(got.Items) != 0 {
		t.Fatalf("peek took a held item %+v", got)
	}
}

func TestWaitRefusesABadSessionAndRefreshesSeen(t *testing.T) {
	s, _, dir := newTestServer(t)
	sock := serveTest(t, s, dir)
	for _, bad := range []string{"0", "100", "07", "x", "", "../1"} {
		c, _ := net.Dial("unix", sock)
		json.NewEncoder(c).Encode(wire.Request{Cmd: "wait", To: bad})
		var resp daemonapi.Response
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		json.NewDecoder(c).Decode(&resp)
		c.Close()
		if resp.OK {
			t.Fatalf("wait %q %+v", bad, resp)
		}
	}
	liveSession(t, dir, 4, ownGroup(t, s))
	seen := filepath.Join(dir, "sessions", "4", "seen")
	os.WriteFile(seen, []byte("1"), 0o600)
	waitConn(t, sock, "wait", 4)
	time.Sleep(100 * time.Millisecond)
	b, _ := os.ReadFile(seen)
	if at, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); time.Since(time.Unix(at, 0)) > time.Minute {
		t.Fatalf("seen not refreshed: %q", b)
	}
}

func TestAnIdleWaitGetsKeepalives(t *testing.T) {
	s, _, dir := newTestServer(t)
	s.keepalive = 20 * time.Millisecond
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	c, r := waitConn(t, sock, "wait", 1)
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := r.ReadBytes('\n')
	if err != nil || !strings.Contains(string(line), `"keepalive":true`) {
		t.Fatalf("keepalive %q %v", line, err)
	}
}

func TestAckNeverDropsWhatItDidNotHand(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	g := firstGroup
	s.onMessage(wire.InMsg{Chat: g, ID: "M1", Text: "a"})
	c, r := waitConn(t, sock, "wait", 1)
	nextLine(t, c, r)
	// M2 comes after the hand-out: the ack of M1 must keep it.
	s.onMessage(wire.InMsg{Chat: g, ID: "M2", Text: "b"})
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	nextLine(t, c, r)
	if q := queueIDs(t, dir, 1); q != "M2" {
		t.Fatalf("after ack %q", q)
	}

	// A queue that cannot be read at ack time refuses the ack and keeps every line.
	c2, r2 := waitConn(t, sock, "wait", 1)
	if got := nextLine(t, c2, r2); !got.OK {
		t.Fatalf("second wait %+v", got)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "M3", Text: "c"})
	p := filepath.Join(dir, "sessions", "1", "queue.jsonl")
	os.Chmod(p, 0)
	json.NewEncoder(c2).Encode(wire.Request{Cmd: "ack"})
	if a := nextLine(t, c2, r2); a.OK {
		t.Fatalf("ack on an unreadable queue %+v", a)
	}
	os.Chmod(p, 0o600)
	if q := queueIDs(t, dir, 1); q != "M2,M3" {
		t.Fatalf("queue after a refused ack %q", q)
	}
}

// holdAfterAck keeps every connection's goroutine parked right after its ack answer, the
// moment a fast watcher already opens its next wait. The returned func lets them go; cleanup
// does too, for a test that never calls it.
func holdAfterAck(t *testing.T, s *server) func() {
	hold := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(hold) }) }
	s.afterAck = func() { <-hold }
	t.Cleanup(let)
	return let
}

func TestAWaitRightAfterAnAckIsAccepted(t *testing.T) {
	s, _, dir := newTestServer(t)
	let := holdAfterAck(t, s)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M1", Text: "a"})
	c, r := waitConn(t, sock, "wait", 1)
	nextLine(t, c, r)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M2", Text: "b"})
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	if a := nextLine(t, c, r); !a.OK {
		t.Fatalf("ack %+v", a)
	}
	c2, r2 := waitConn(t, sock, "wait", 1)
	if got := nextLine(t, c2, r2); !got.OK || len(got.Items) != 1 || got.Items[0].ID != "M2" {
		t.Fatalf("wait after the ack %+v", got)
	}
	// The first connection now ends for good; the daemon closes it only after its deferred
	// cleanup ran. That late cleanup must not free the slot the second wait holds.
	let()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := r.ReadBytes('\n'); err == nil {
		t.Fatal("first connection still open")
	}
	c3, r3 := waitConn(t, sock, "wait", 1)
	if got := nextLine(t, c3, r3); got.OK || !strings.Contains(got.Error, daemonapi.WaitOpenText) {
		t.Fatalf("third wait while the second is open %+v", got)
	}
}

func TestAWaitRightAfterAFailedAckGetsTheItemsBack(t *testing.T) {
	s, _, dir := newTestServer(t)
	holdAfterAck(t, s)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M1", Text: "a"})
	c, r := waitConn(t, sock, "wait", 1)
	nextLine(t, c, r)
	p := filepath.Join(dir, "sessions", "1", "queue.jsonl")
	os.Chmod(p, 0)
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	if a := nextLine(t, c, r); a.OK {
		t.Fatalf("ack on an unreadable queue %+v", a)
	}
	os.Chmod(p, 0o600)
	c2, r2 := waitConn(t, sock, "wait", 1)
	if got := nextLine(t, c2, r2); !got.OK || len(got.Items) != 1 || got.Items[0].ID != "M1" {
		t.Fatalf("wait after the failed ack %+v", got)
	}
}

func TestReleasedItemsReachAnOpenWaitAtOnce(t *testing.T) {
	s, _, dir := newTestServer(t)
	s.keepalive = time.Hour // so only a wake can bring the item
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "M1", Text: "a"})
	p, pr := waitConn(t, sock, "peek", 1)
	nextLine(t, p, pr) // the peek holds M1
	c, r := waitConn(t, sock, "wait", 1)
	time.Sleep(50 * time.Millisecond)
	p.Close() // the peek ends with no ack
	if got := nextLine(t, c, r); len(got.Items) != 1 || got.Items[0].ID != "M1" {
		t.Fatalf("wait %+v", got)
	}
}

func TestTwoLinesWithOneIDGoTogether(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	g := firstGroup
	// WhatsApp can deliver one message twice.
	s.onMessage(wire.InMsg{Chat: g, ID: "M1", Text: "a"})
	s.onMessage(wire.InMsg{Chat: g, ID: "M1", Text: "a"})
	c, r := waitConn(t, sock, "wait", 1)
	nextLine(t, c, r)
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	nextLine(t, c, r)
	if q := queueIDs(t, dir, 1); q != "" {
		t.Fatalf("twin left after ack %q", q)
	}
}
