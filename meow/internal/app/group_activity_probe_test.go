package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"walkie/internal/chatgroups"
)

// This catches arming for an unowned group or exposing an existing file.
func TestGroupActivityProbeTarget(t *testing.T) {
	for _, tc := range []string{"disabled", "invalid", "missing", "malformed", "unowned", "existing", "symlink", "unwritable", "owned"} {
		t.Run(tc, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			d := newCLI(dir).SessionDir(4)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			group := firstGroup
			if tc == "malformed" {
				group = "not-a-jid"
			}
			if tc != "missing" {
				if err := os.WriteFile(filepath.Join(d, "group"), []byte(group), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc != "unowned" {
				ownGroup(t, s)
			}
			path := filepath.Join(d, "activity-probe.jsonl")
			if tc == "existing" {
				if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "symlink" {
				if err := os.Symlink(filepath.Join(d, "group"), path); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "unwritable" {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			setting := "4"
			if tc == "disabled" {
				setting = ""
			}
			if tc == "invalid" {
				setting = "5"
			}
			p, err := openGroupActivityProbe(s, setting, func(string) {})
			if tc == "disabled" {
				if err != nil || p != nil {
					t.Fatalf("disabled: %v %v", p, err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("disabled created log: %v", err)
				}
			} else if tc == "owned" {
				if err != nil {
					t.Fatal(err)
				}
				p.Close()
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if st.Mode().Perm() != 0600 {
					t.Fatalf("permissions: %v", st.Mode())
				}
			} else {
				if p != nil {
					p.Close()
					t.Fatal("invalid target armed")
				}
				if err == nil {
					t.Fatal("invalid target accepted")
				}
				if strings.Contains(err.Error(), group) {
					t.Fatal("error exposes target")
				}
				if tc == "existing" {
					data, _ := os.ReadFile(path)
					if string(data) != "keep" {
						t.Fatal("existing log overwritten")
					}
				}
			}
		})
	}
}

type probeWriter struct {
	mu      sync.Mutex
	data    []byte
	fail    bool
	block   chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (w *probeWriter) Write(b []byte) (int, error) {
	if w.block != nil {
		w.once.Do(func() { close(w.entered) })
		<-w.block
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fail {
		return 0, errors.New("secret")
	}
	w.data = append(w.data, b...)
	return len(b), nil
}
func (w *probeWriter) Close() error {
	if w.fail {
		return errors.New("secret")
	}
	return nil
}
func (w *probeWriter) size() int { w.mu.Lock(); defer w.mu.Unlock(); return len(w.data) }

// This catches unbounded output, slow event handlers and silently missing evidence.
func TestGroupActivityProbeLossAccounting(t *testing.T) {
	group, _ := types.ParseJID(firstGroup)
	event := &events.ChatPresence{MessageSource: types.MessageSource{Chat: group}, State: types.ChatPresenceComposing}
	for _, failure := range []bool{true, false} {
		name := "deadline"
		if failure {
			name = "write failure"
		}
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			var elapsed atomic.Int64
			w := &probeWriter{fail: failure, block: make(chan struct{}), entered: make(chan struct{})}
			notices := make(chan string, 8)
			p := startGroupActivityProbe(group, types.JID{}, types.JID{}, w, func() time.Time { return base.Add(time.Duration(elapsed.Load())) }, time.Minute, func(s string) { notices <- s })
			p.Observe(event)
			<-w.entered
			for i := 0; i < 3; i++ {
				p.Observe(event)
			}
			if !failure {
				elapsed.Store(int64(time.Minute))
				p.Observe(event)
			}
			close(w.block)
			p.Close()
			close(notices)
			var summary string
			for s := range notices {
				summary += s + "\n"
			}
			want := "dropped 4 records"
			if !failure {
				want = "dropped 3 records"
				w.mu.Lock()
				lines := bytes.Count(w.data, []byte("\n"))
				w.mu.Unlock()
				if lines != 1 {
					t.Fatalf("queued writes continued past deadline: %d records", lines)
				}
			}
			if !strings.Contains(summary, want) {
				t.Fatalf("lost observations missing: want %q; %s", want, summary)
			}
		})
	}
}

func TestGroupActivityProbeLimits(t *testing.T) {
	group, _ := types.ParseJID(firstGroup)
	evt := &events.ChatPresence{MessageSource: types.MessageSource{Chat: group}, State: types.ChatPresenceComposing}
	wait := func(t *testing.T, p *chatgroups.GroupActivityProbe) {
		t.Helper()
		select {
		case <-p.Done:
		case <-time.After(2 * time.Second):
			t.Fatal("probe did not stop")
		}
	}
	t.Run("expiry", func(t *testing.T) {
		w := &probeWriter{}
		p := startGroupActivityProbe(group, types.JID{}, types.JID{}, w, time.Now, 20*time.Millisecond, func(string) {})
		wait(t, p)
		p.Observe(evt)
		p.Close()
		if w.size() != 0 {
			t.Fatal("recorded after expiry")
		}
	})
	t.Run("clock expiry", func(t *testing.T) {
		now := time.Now()
		w := &probeWriter{}
		p := startGroupActivityProbe(group, types.JID{}, types.JID{}, w, func() time.Time { return now }, time.Hour, func(string) {})
		now = now.Add(time.Hour)
		p.Observe(evt)
		p.Close()
		if w.size() != 0 {
			t.Fatal("recorded at deadline")
		}
	})
	t.Run("cap", func(t *testing.T) {
		w := &probeWriter{}
		p := startGroupActivityProbe(group, types.JID{}, types.JID{}, w, time.Now, time.Minute, func(string) {})
		for i := 0; i < 4000; i++ {
			p.Observe(evt)
			time.Sleep(50 * time.Microsecond)
			select {
			case <-p.Done:
				i = 4000
			default:
			}
		}
		select {
		case <-p.Done:
		default:
			p.Close()
			t.Fatal("cap did not stop probe")
		}
		if n := w.size(); n > 256*1024 || n < 255*1024 {
			t.Fatalf("cap size %d", n)
		}
	})
	t.Run("failure", func(t *testing.T) {
		notices := make(chan string, 8)
		p := startGroupActivityProbe(group, types.JID{}, types.JID{}, &probeWriter{fail: true}, time.Now, time.Minute, func(s string) { notices <- s })
		p.Observe(evt)
		wait(t, p)
		p.Close()
		close(notices)
		var all string
		for s := range notices {
			all += s + "\n"
		}
		if !strings.Contains(all, "write failed") || !strings.Contains(all, "close failed") || strings.Contains(all, "secret") {
			t.Fatalf("notices: %s", all)
		}
	})
	t.Run("backpressure", func(t *testing.T) {
		w := &probeWriter{block: make(chan struct{}), entered: make(chan struct{})}
		notices := make(chan string, 8)
		p := startGroupActivityProbe(group, types.JID{}, types.JID{}, w, time.Now, time.Minute, func(s string) { notices <- s })
		p.Observe(evt)
		<-w.entered
		returned := make(chan struct{})
		go func() {
			for i := 0; i < 1000; i++ {
				p.Observe(evt)
			}
			close(returned)
		}()
		select {
		case <-returned:
		case <-time.After(time.Second):
			close(w.block)
			p.Close()
			t.Fatal("observe blocked")
		}
		close(w.block)
		p.Close()
		close(notices)
		var all string
		for s := range notices {
			all += s
		}
		if !strings.Contains(all, "dropped 936") {
			t.Fatalf("missing loss count: %s", all)
		}
	})
}

type probeBuffer struct{ bytes.Buffer }

func (*probeBuffer) Close() error { return nil }

// This catches a disconnected event tap and invalid configuration reaching the network.
func TestGroupActivityProbeWiring(t *testing.T) {
	t.Run("event tap", func(t *testing.T) {
		s, _, _ := newTestServer(t)
		group, _ := types.ParseJID(firstGroup)
		w := &probeBuffer{}
		p := startGroupActivityProbe(group, types.JID{}, types.JID{}, w, time.Now, time.Minute, func(string) {})
		s.activityProbe = p
		handle := eventHandler(s, nil, newInbound(), newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
		handle(&events.MarkChatAsRead{JID: group, Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(true)}})
		p.Close()
		if !strings.Contains(w.String(), `"event":"chat-read"`) {
			t.Fatalf("event not observed: %s", w.String())
		}
	})
	t.Run("invalid startup", func(t *testing.T) {
		t.Setenv("WALKIE_ACTIVITY_PROBE", "5")
		err := ServeMain(t.TempDir(), "62800000001")
		if err == nil || !strings.Contains(err.Error(), "activity probe requires session 4") {
			t.Fatalf("startup: %v", err)
		}
	})
}

// This catches raw event serialization, wrong sender attribution and foreign-chat logging.
func TestGroupActivityProbeRecords(t *testing.T) {
	group, _ := types.ParseJID(firstGroup)
	other := types.NewJID("foreign", types.GroupServer)
	self := types.NewJID("628123", types.DefaultUserServer)
	lid := types.NewJID("991", types.HiddenUserServer)
	stranger := types.NewJID("628999", types.DefaultUserServer)
	at := time.Date(2026, 10, 30, 5, 0, 0, 0, time.UTC)
	source := types.MessageSource{Chat: group, Sender: self}
	for _, tc := range []struct {
		name                         string
		event                        any
		kind, state, read, own, sync string
		stamp                        bool
	}{
		{"read-self", &events.Receipt{MessageSource: source, Type: types.ReceiptTypeReadSelf, Timestamp: at, MessageIDs: []string{"secret"}}, "receipt", "read-self", "true", "true", "unknown", true},
		{"delivered", &events.Receipt{MessageSource: types.MessageSource{Chat: group, Sender: stranger}}, "receipt", "delivered", "unknown", "false", "unknown", false},
		{"unknown receipt", &events.Receipt{MessageSource: source, Type: types.ReceiptType("secret")}, "receipt", "unknown", "unknown", "true", "unknown", false},
		{"typing lid", &events.ChatPresence{MessageSource: types.MessageSource{Chat: group, Sender: lid}, State: types.ChatPresenceComposing}, "typing", "composing", "unknown", "true", "unknown", false},
		{"paused", &events.ChatPresence{MessageSource: types.MessageSource{Chat: group, Sender: stranger}, State: types.ChatPresencePaused}, "typing", "paused", "unknown", "false", "unknown", false},
		{"unknown typing", &events.ChatPresence{MessageSource: types.MessageSource{Chat: group}, State: types.ChatPresence("secret")}, "typing", "unknown", "unknown", "unknown", "unknown", false},
		{"read sync", &events.MarkChatAsRead{JID: group, Timestamp: at, Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(true)}, FromFullSync: true}, "chat-read", "unknown", "true", "unknown", "true", true},
		{"unread sync", &events.MarkChatAsRead{JID: group, Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(false)}}, "chat-read", "unknown", "false", "unknown", "false", false},
		{"absent action", &events.MarkChatAsRead{JID: group}, "chat-read", "unknown", "unknown", "unknown", "false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &probeBuffer{}
			p := startGroupActivityProbe(group, self, lid, w, func() time.Time { return at }, time.Minute, func(string) {})
			p.Observe(&events.ChatPresence{MessageSource: types.MessageSource{Chat: other}, State: types.ChatPresenceComposing})
			p.Observe(&events.Message{Info: types.MessageInfo{MessageSource: source}})
			p.Observe(tc.event)
			p.Close()
			lines := bytes.Split(bytes.TrimSpace(w.Bytes()), []byte("\n"))
			if len(lines) != 1 {
				t.Fatalf("records: %s", w.String())
			}
			var record map[string]any
			if err := json.Unmarshal(lines[0], &record); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"event": tc.kind, "state": tc.state, "read": tc.read, "self": tc.own, "full_sync": tc.sync, "arrival": at.Format(time.RFC3339Nano), "timestamp": "unknown"}
			if tc.stamp {
				want["timestamp"] = at.Format(time.RFC3339Nano)
			}
			got, _ := json.Marshal(record)
			expected, _ := json.Marshal(want)
			if string(got) != string(expected) {
				t.Fatalf("got %s want %s", got, expected)
			}
		})
	}
}
