package outbound

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/orderbook"
	"walkie/internal/statedir"
)

// quietSession is session 1 with a group, one open order and its last user item at itemAt.
func quietSession(t *testing.T, itemAt time.Time) string {
	t.Helper()
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 1)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := strconv.FormatFloat(float64(itemAt.UnixMilli())/1000, 'f', 3, 64)
	for name, text := range map[string]string{filepath.Join(dir, "topic"): "test-topic", filepath.Join(d, "group"): "123-456@g.us", filepath.Join(d, "last-item"): stamp} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := orderbook.WriteOrders(dir, 1, []orderbook.OpenOrder{{ID: "O1", Chat: "123-456@g.us", Text: "go"}}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The pushes are only counted, never posted, so no test reaches a push server.
func TestQuietAlarmCheck(t *testing.T) {
	start := time.Now().Add(-2 * time.Hour)
	asleep := start.Add(-time.Hour)
	cases := []struct {
		name  string
		setup func(dir string)
		now   time.Time
		awake time.Time
		want  int
	}{
		{"quiet past the alarm time", nil, start.Add(quietAlarm), asleep, 1},
		{"quiet inside the alarm time", nil, start.Add(quietAlarm - time.Minute), asleep, 0},
		{"pushes turned off", func(dir string) {
			os.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), NotifyOffFile), nil, 0o600)
		}, start.Add(quietAlarm), asleep, 0},
		{"no push topic", func(dir string) { os.WriteFile(filepath.Join(dir, "topic"), []byte("off"), 0o600) }, start.Add(quietAlarm), asleep, 0},
		{"no open order", func(dir string) { orderbook.WriteOrders(dir, 1, nil) }, start.Add(quietAlarm), asleep, 0},
		{"the machine just woke", nil, start.Add(quietAlarm), start.Add(quietAlarm - time.Minute), 0},
	}
	for _, c := range cases {
		dir := quietSession(t, start)
		var orders orderbook.OrderBook
		if c.setup != nil {
			c.setup(dir)
		}
		if got := len(QuietAlarmCheck(dir, &orders, c.now, c.awake)); got != c.want {
			t.Errorf("%s: %d pushes, want %d", c.name, got, c.want)
		}
	}
	// The alarm stamp stops a second push for the same silence.
	dir := quietSession(t, start)
	var orders orderbook.OrderBook
	now := start.Add(quietAlarm)
	if got := len(QuietAlarmCheck(dir, &orders, now, asleep)); got != 1 {
		t.Fatalf("first look: %d pushes, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(statedir.SessionDir(dir, 1), QuietAlarmFile)); err != nil {
		t.Fatalf("no alarm stamp: %v", err)
	}
	if got := len(QuietAlarmCheck(dir, &orders, now.Add(time.Hour), asleep)); got != 0 {
		t.Fatalf("second look: %d pushes, want 0", got)
	}
}
