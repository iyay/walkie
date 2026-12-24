package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
)

// alarmRig is session 1 with a group, an open order and its last user item at itemAt. Pushes go
// to a test push server.
func alarmRig(t *testing.T, itemAt time.Time) (*server, string, string, *noticeServer) {
	t.Helper()
	s, _, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	writeStampAt(t, dir, "last-item", itemAt)
	return s, dir, group, n
}

func writeStampAt(t *testing.T, dir, name string, at time.Time) {
	t.Helper()
	stamp := strconv.FormatFloat(float64(at.UnixMilli())/1000, 'f', 3, 64)
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", name), []byte(stamp+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// alarmPushes runs one check and waits for its pushes.
func alarmPushes(t *testing.T, s *server, n *noticeServer, now, awake time.Time) int {
	t.Helper()
	before := len(n.got())
	for _, post := range outbound.QuietAlarmCheck(s.dir, &s.orders, now, awake) {
		post()
	}
	return len(n.got()) - before
}

// When the agent itself stops (a crash, a usage limit) nothing sends, so the phone would never
// ring. The daemon pushes once when a session with an open order stays quiet for 30 minutes.
func TestQuietAlarmPushesOncePerSilence(t *testing.T) {
	start := time.Now().Add(-2 * time.Hour)
	s, _, group, n := alarmRig(t, start)
	awake := start.Add(-time.Hour)
	if got := alarmPushes(t, s, n, start.Add(29*time.Minute), awake); got != 0 {
		t.Fatalf("29 quiet minutes pushed %d, want 0", got)
	}
	if got := alarmPushes(t, s, n, start.Add(30*time.Minute), awake); got != 1 {
		t.Fatalf("30 quiet minutes pushed %d, want 1", got)
	}
	p := n.got()[0]
	if !strings.Contains(p.body, "no update for 30 minutes") || p.priority == "high" || p.title != outbound.TitleFor(&clienv.Env{Dir: s.dir}, 1) {
		t.Fatalf("push %+v, want the session title and the quiet note", p)
	}
	if at, ok := clienv.ReadStamp(&(&cli{Env: clienv.Env{Dir: s.dir}}).Env, 1, outbound.LastPushFile); !ok || !at.Equal(start.Add(30*time.Minute).Truncate(time.Millisecond)) {
		t.Fatalf("last-push %v %v, want the alarm to start the quiet gap again", at, ok)
	}
	if got := alarmPushes(t, s, n, start.Add(31*time.Minute), awake); got != 0 {
		t.Fatalf("a second check pushed %d, want 0", got)
	}
	// The agent speaks, then goes quiet again: the next silence gets its own push.
	agentAt := start.Add(40 * time.Minute)
	if err := orderbook.NoteProgress(s.dir, group, agentAt); err != nil {
		t.Fatal(err)
	}
	if got := alarmPushes(t, s, n, agentAt.Add(29*time.Minute), awake); got != 0 {
		t.Fatalf("29 minutes after the agent spoke pushed %d, want 0", got)
	}
	if got := alarmPushes(t, s, n, agentAt.Add(30*time.Minute), awake); got != 1 {
		t.Fatalf("30 minutes after the agent spoke pushed %d, want 1", got)
	}
	// A new order starts a new silence too.
	orderAt := agentAt.Add(45 * time.Minute)
	writeStampAt(t, s.dir, "last-item", orderAt)
	if got := alarmPushes(t, s, n, orderAt.Add(30*time.Minute), awake); got != 1 {
		t.Fatalf("30 minutes after a new order pushed %d, want 1", got)
	}
	// A paused or idle session does not wait on its agent, so its silence gets no push.
	for _, mark := range []string{"stop", "idle"} {
		s, dir, _, n := alarmRig(t, start)
		if err := os.WriteFile(filepath.Join(dir, "sessions", "1", mark), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := alarmPushes(t, s, n, start.Add(45*time.Minute), start); got != 0 {
			t.Fatalf("%s: pushed %d, want 0", mark, got)
		}
	}
}
