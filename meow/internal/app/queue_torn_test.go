package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/peers"
)

// tornLine is half of a queue line, the way a crash in the middle of a write leaves it.
const tornLine = `{"n":1,"kind":"ORDER","id":"TORN","text":"half wri`

// queueLine is one whole queue line for id.
func queueLine(t *testing.T, id string) string {
	t.Helper()
	line, err := json.Marshal(delivery.Routed{N: 1, Kind: "ORDER", ID: id, Time: time.Now().Unix(), Text: "order " + id})
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

// daemonQueueIDs is what the daemon reads back from session 1's queue.
func daemonQueueIDs(t *testing.T, s *server) []string {
	t.Helper()
	s.q.Mu.Lock()
	defer s.q.Mu.Unlock()
	items, err := delivery.ReadQueueFile(s.dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range items {
		ids = append(ids, r.ID)
	}
	return ids
}

func readBad(t *testing.T, s *server) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(delivery.QueuePath(s.dir, 1)), "queue.bad"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func TestAppendQueueHealsATornLineFirst(t *testing.T) {
	cases := []struct {
		name    string
		file    *string // nil means no queue file at all
		want    []string
		wantBad string
	}{
		{"ends in a line break", queueFile("A"), []string{"A", "NEW"}, ""},
		{"ends in half a line", queueFile("A", tornLine), []string{"A", "NEW"}, tornLine + "\n"},
		{"broken line in the middle", queueFile("A", "not json\n", "B"), []string{"A", "B", "NEW"}, "not json\n"},
		{"lone torn line", queueFile(tornLine), []string{"NEW"}, tornLine + "\n"},
		{"empty", queueFile(), []string{"NEW"}, ""},
		{"missing", nil, []string{"NEW"}, ""},
	}
	for _, tc := range cases {
		for _, how := range []string{"order", "held package", "peer item"} {
			name := tc.name + "/" + how
			t.Run(name, func(t *testing.T) {
				s, _, dir := newTestServer(t)
				liveSession(t, dir, 1, "")
				if tc.file != nil {
					if err := os.WriteFile(delivery.QueuePath(s.dir, 1), []byte(expand(t, *tc.file)), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				item := delivery.Routed{N: 1, Kind: "ORDER", ID: "NEW", Time: time.Now().Unix(), Text: "the next order"}
				var err error
				switch how {
				case "held package":
					item.Members = []delivery.Routed{{N: 1, Kind: "ORDER", ID: "m1", Text: "part one"}}
					err = s.q.Append(s.dir, item)
				case "peer item":
					item.Kind = peers.KindPeer
					err = s.q.AppendPeer(s.dir, item)
				default:
					err = s.q.Append(s.dir, item)
				}
				if err != nil {
					t.Fatalf("append: %v", err)
				}
				// Two reads in a row change nothing: the reader only reads.
				for range 2 {
					if got := strings.Join(daemonQueueIDs(t, s), ","); got != strings.Join(tc.want, ",") {
						t.Fatalf("queue holds %s, want %s", got, strings.Join(tc.want, ","))
					}
				}
				if got := readBad(t, s); got != tc.wantBad {
					t.Fatalf("queue.bad holds %q, want %q", got, tc.wantBad)
				}
				// An ack of what was handed over keeps the rest, and the bad line is not copied twice.
				items, _ := s.q.Take(s.dir, 1, 7)
				if len(items) != len(tc.want) {
					t.Fatalf("take handed %d items, want %d", len(items), len(tc.want))
				}
				if err := s.q.Ack(s.dir, 1, 7); err != nil {
					t.Fatal(err)
				}
				if left := daemonQueueIDs(t, s); len(left) != 0 {
					t.Fatalf("queue holds %v after the ack, want none", left)
				}
				if err := s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "LATER", Time: time.Now().Unix(), Text: "x"}); err != nil {
					t.Fatal(err)
				}
				if got := readBad(t, s); got != tc.wantBad {
					t.Fatalf("queue.bad holds %q after one more append, want it unchanged", got)
				}
			})
		}
	}
}

// queueFile builds a queue file from ids and raw lines: a short word is an id, anything else is
// written as it is.
func queueFile(parts ...string) *string {
	s := strings.Join(parts, "\x00")
	return &s
}

func expand(t *testing.T, file string) string {
	t.Helper()
	if file == "" {
		return ""
	}
	var b strings.Builder
	for _, part := range strings.Split(file, "\x00") {
		if len(part) == 1 {
			b.WriteString(queueLine(t, part))
			continue
		}
		b.WriteString(part)
	}
	return b.String()
}
