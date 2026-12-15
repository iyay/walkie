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

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// announcementRig is a workspace with a bound dispatcher, one worker session and the worker
// group in the owned set, so a send and a reaction have a channel to land in.
func announcementRig(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace) {
	t.Helper()
	const (
		community  = "120363000000000001@g.us"
		worker     = "120363000000000002@g.us"
		announce   = "120363000000000003@g.us"
		coordGroup = "120363000000000005@g.us"
	)
	s, wa, dir := newTestServer(t)
	wa.joined = map[string]string{announce: "Announcement", worker: "#1 cc • shop-api"}
	ws := savedWorkspace(t, dir, "shop-api")
	ws.Community = community
	ws.Announcement = announce
	ws.Stage = wsops.StageAnnouncement
	ws.Groups = []string{worker}
	ws.DispatcherSession = 2
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	for n, group := range map[int]string{1: worker, 2: coordGroup} {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n"); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(d, "group"), group+"\n"); err != nil {
			t.Fatal(err)
		}
		// Session 2 is the dispatcher, as a real launch records it.
		if n == 2 {
			statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
		}
		clienv.TouchSeen(d)
	}
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "2", "sent-ids"), ""); err != nil {
		t.Fatal(err)
	}
	if err := clienv.SaveGroups(s.dir, map[string]bool{worker: true}, ""); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, ws
}

// announcementGroupRig is the usual setup: the dispatcher's group file holds the
// Announcement, as joinAnnouncement writes it, so the Announcement is the dispatcher's group.
func announcementGroupRig(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace) {
	t.Helper()
	s, wa, dir, ws := announcementRig(t)
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "2", "group"), ws.Announcement+"\n"); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, ws
}

// fakeDecoder stands in for WhatsApp's own reaction decryption.
type fakeDecoder struct {
	reaction *waE2E.ReactionMessage
	err      error
}

func (f fakeDecoder) DecryptReaction(context.Context, *events.Message) (*waE2E.ReactionMessage, error) {
	return f.reaction, f.err
}

// encrypted builds the envelope WhatsApp hands the daemon for an encrypted reaction. The id of
// the message it answers rides outside the encrypted part, as WhatsApp sends it.
func encrypted(chat, id, target string) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID(chat, types.GroupServer),
				Sender:   types.NewJID("62800000001", types.DefaultUserServer),
				IsFromMe: true,
			},
			ID:        id,
			Timestamp: time.Now(),
		},
		Message: &waE2E.Message{EncReactionMessage: &waE2E.EncReactionMessage{TargetMessageKey: &waCommon.MessageKey{ID: proto.String(target)}}},
	}
}

func TestAnnouncementMessages(t *testing.T) {
	t.Run("dispatcher text carries a fresh secret and a recorded id", func(t *testing.T) {
		s, wa, dir, _ := announcementRig(t)
		var seenDuring []string
		wa.onSend = func(id string) {
			seenDuring = append(seenDuring, statedir.SessionFile(filepath.Join(dir, "sessions", "2"), "sent-ids"))
		}
		r := s.handle(wire.Request{Cmd: "send", To: "120363000000000003@g.us", Text: "plan the release"})
		if !r.OK || r.ID == "" {
			t.Fatalf("send to Announcement: %+v", r)
		}
		if len(wa.secrets) != 1 || len(wa.secrets[0]) != 32 {
			t.Fatalf("secrets %v, want one 32-byte secret", wa.secrets)
		}
		if len(seenDuring) != 1 || !strings.Contains(seenDuring[0], r.ID) {
			t.Fatalf("the sent id was not recorded before dispatch: %q", seenDuring)
		}
		// A fresh secret every time: reusing one would let an old message's key decrypt another.
		if r := s.handle(wire.Request{Cmd: "send", To: "120363000000000003@g.us", Text: "second"}); !r.OK {
			t.Fatalf("second send: %+v", r)
		}
		if len(wa.secrets) != 2 || string(wa.secrets[0]) == string(wa.secrets[1]) {
			t.Fatalf("secrets are not fresh: %v", wa.secrets)
		}
		if len(wa.secrets[0]) != 32 || allZero(wa.secrets[0]) {
			t.Fatalf("secret %v is not random", wa.secrets[0])
		}
		// A worker group send keeps its plain shape.
		if r := s.handle(wire.Request{Cmd: "send", To: "120363000000000002@g.us", Text: "worker text"}); !r.OK {
			t.Fatalf("worker send: %+v", r)
		}
		if len(wa.secrets) != 2 {
			t.Fatalf("a worker send carried a secret: %v", wa.secrets)
		}
		// Nothing renames Announcement: its subject stays WhatsApp's own.
		if len(wa.renamed) != 0 {
			t.Fatalf("Announcement was renamed: %v", wa.renamed)
		}
	})

	t.Run("an encrypted reaction becomes the dispatcher's reaction", func(t *testing.T) {
		s, _, dir, _ := announcementRig(t)
		if err := statedir.WriteFile(filepath.Join(dir, "sessions", "2", "sent-ids"), "OWN1\n"); err != nil {
			t.Fatal(err)
		}
		// The decoded part holds no key: the sender clears it before it encrypts.
		decoder := fakeDecoder{reaction: &waE2E.ReactionMessage{Text: proto.String("👍")}}
		m, ok := chatgroups.EncryptedReaction(context.Background(), s.wa, s.dir, decoder, encrypted("120363000000000003", "RX1", "OWN1"))
		if !ok {
			t.Fatal("a good encrypted reaction was refused")
		}
		if m.Target != "OWN1" || m.Text != "👍" || m.Chat != "120363000000000003@g.us" {
			t.Fatalf("reaction %+v", m)
		}
		s.onReaction(m)
		if !strings.Contains(statedir.SessionFile(filepath.Join(dir, "sessions", "2"), "queue.jsonl"), "👍") {
			t.Fatalf("the dispatcher got no reaction: %q", statedir.SessionFile(filepath.Join(dir, "sessions", "2"), "queue.jsonl"))
		}
		// A reaction from another community member is never the user's answer.
		fromOther := encrypted("120363000000000003", "RX9", "OWN1")
		fromOther.Info.Sender = types.NewJID("628111111111", types.DefaultUserServer)
		fromOther.Info.IsFromMe = false
		other, ok := chatgroups.EncryptedReaction(context.Background(), s.wa, s.dir, decoder, fromOther)
		if !ok {
			t.Fatal("a decodable foreign reaction was refused before routing")
		}
		s.onReaction(other)
		if got := statedir.SessionFile(filepath.Join(dir, "sessions", "2"), "queue.jsonl"); strings.Count(got, "👍") != 1 {
			t.Fatalf("a foreign reaction reached the dispatcher: %q", got)
		}
	})

	t.Run("undecryptable reactions execute nothing", func(t *testing.T) {
		s, _, dir, _ := announcementRig(t)
		decoder := fakeDecoder{err: errors.New("secret not found")}
		if _, ok := chatgroups.EncryptedReaction(context.Background(), s.wa, s.dir, decoder, encrypted("120363000000000003", "RX2", "OWN1")); ok {
			t.Fatal("a broken reaction was accepted")
		}
		if got := statedir.SessionFile(filepath.Join(dir, "sessions", "2"), "queue.jsonl"); strings.Contains(got, "RX2") {
			t.Fatalf("a broken reaction reached the session: %q", got)
		}
		// A decoded reaction whose target is no recorded message goes nowhere either.
		decoder = fakeDecoder{reaction: &waE2E.ReactionMessage{Text: proto.String("👍")}}
		m, ok := chatgroups.EncryptedReaction(context.Background(), s.wa, s.dir, decoder, encrypted("120363000000000003", "RX3", "UNKNOWN"))
		if !ok {
			t.Fatal("a decodable reaction was refused before routing")
		}
		s.onReaction(m)
		if got := statedir.SessionFile(filepath.Join(dir, "sessions", "2"), "queue.jsonl"); strings.Contains(got, "UNKNOWN") || strings.Contains(got, "👍") {
			t.Fatalf("an unknown target reached a session: %q", got)
		}
	})

	// The same message gets the same answer in both setups: the usual one, where the
	// dispatcher's group file holds the Announcement, and a bound dispatcher with no group file.
	const announce = "120363000000000003@g.us"
	fetch := func(context.Context) ([]byte, error) { return nil, nil }
	setups := map[string]func(*testing.T) (*server, *fakeWA, string, workspaces.Workspace){
		"group file holds the Announcement": announcementGroupRig,
		"no group file":                     announcementRig,
	}
	for setup, rig := range setups {
		t.Run(setup, func(t *testing.T) {
			s, _, dir, ws := rig(t)
			// Words answer in the background; run them at once so a check after a word sees it.
			s.background = func(f func()) { f() }
			if setup == "no group file" {
				// The shared rig gives the dispatcher a group of its own. A start that failed half
				// way leaves no group file at all.
				if err := os.Remove(filepath.Join(dir, "sessions", "2", "group")); err != nil {
					t.Fatal(err)
				}
			}
			st := delivery.ReadSessions(dir, time.Now())
			one := []wire.InMsg{
				{Kind: "message", Chat: announce, ID: "M21", Text: "carry on"},
				{Kind: "message", Chat: announce, ID: "M22", Text: "[image /tmp/a.jpg] look", Image: fetch},
				{Kind: "message", Chat: announce, ID: "M23", Text: "[voice /tmp/a.ogg]", Voice: fetch},
				{Kind: "message", Chat: announce, ID: "M24", Text: "[document /tmp/a.pdf]", Attachment: &wire.Attachment{Kind: "document", Name: "a.pdf"}, Media: fetch},
				{Kind: "message", Chat: announce, ID: "M25", Text: "[video /tmp/a.mp4]", Attachment: &wire.Attachment{Kind: "video", Name: "a.mp4"}, Media: fetch},
			}
			for _, m := range one {
				if got := delivery.Route(st, m); len(got) != 1 || got[0].N != ws.DispatcherSession || got[0].Kind != "ORDER" {
					t.Errorf("%s: routed %+v, want one order for the dispatcher", m.ID, got)
				}
			}
			if got := delivery.Route(st, wire.InMsg{Kind: "message", Chat: announce, ID: "M26", Text: "  "}); len(got) != 0 {
				t.Errorf("empty text routed %+v", got)
			}
			if setup == "no group file" {
				quoted := wire.InMsg{Kind: "message", Chat: announce, ID: "M27", Text: "reply", Quoted: "OWN9"}
				if got := delivery.Route(st, quoted); len(got) != 0 {
					t.Errorf("threaded Announcement message routed %+v", got)
				}
			}
			// A second workspace that names the same Announcement makes the chat refused. The
			// records are read in name order, so one id sorts before the rig's and one after. Each
			// kind of second record reaches another refusal in Channels: its own bound dispatcher
			// (session 3), the rig's dispatcher that is not bound to it, no dispatcher, or the
			// Announcement listed as one of its worker groups. In each case the refused chat must
			// name no dispatcher, or a word sent there could still act on one.
			if !("ws_00aaaaaaaaaaaaaa" < ws.ID && ws.ID < "ws_ffaaaaaaaaaaaaaa") {
				t.Fatalf("rig id %s does not sort between the two test ids", ws.ID)
			}
			const before, after = "ws_00aaaaaaaaaaaaaa", "ws_ffaaaaaaaaaaaaaa"
			cases := []struct{ id, kind string }{
				{before, "own dispatcher"}, {after, "own dispatcher"},
				{before, "dispatcher bound elsewhere"}, {after, "dispatcher bound elsewhere"},
				{before, "no dispatcher"}, {after, "no dispatcher"},
			}
			// Only a chat that is a session's group can be refused as a worker group.
			if setup == "group file holds the Announcement" {
				cases = append(cases, struct{ id, kind string }{before, "worker group"}, struct{ id, kind string }{after, "worker group"})
			}
			for _, c := range cases {
				other := ws
				other.ID = c.id
				switch c.kind {
				case "own dispatcher":
					d := filepath.Join(dir, "sessions", "3")
					if err := os.MkdirAll(d, 0o700); err != nil {
						t.Fatal(err)
					}
					for name, v := range map[string]string{"workspace": c.id + "\n", "role": "dispatcher\n"} {
						if err := statedir.WriteFile(filepath.Join(d, name), v); err != nil {
							t.Fatal(err)
						}
					}
					clienv.TouchSeen(d)
					other.DispatcherSession = 3
				case "no dispatcher":
					other.DispatcherSession = 0
				case "worker group":
					other.Announcement, other.DispatcherSession, other.Groups = "", 0, []string{announce}
				}
				if err := workspaces.SaveIn(dir, other); err != nil {
					t.Fatal(err)
				}
				st := delivery.ReadSessions(dir, time.Now())
				if !st.Refused[announce] || st.Channel[announce] != 0 || st.Announcement[announce] != 0 {
					t.Errorf("second record %s (%s): refused %v channel %d dispatcher %d, want refused with neither",
						c.id, c.kind, st.Refused[announce], st.Channel[announce], st.Announcement[announce])
				}
				for _, m := range one {
					if got := delivery.Route(st, m); len(got) != 0 {
						t.Errorf("refused chat: %s routed %+v", m.ID, got)
					}
				}
				// Even a chat state/groups keeps must not pause the dispatcher by its /stop.
				if err := clienv.SaveGroups(s.dir, map[string]bool{announce: true}, ""); err != nil {
					t.Fatal(err)
				}
				s.onMessage(wire.InMsg{Chat: announce, ID: "S" + c.id, Text: "/stop"})
				s.wakes.Wait()
				for _, n := range []string{"2", "3"} {
					if _, err := os.Stat(filepath.Join(dir, "sessions", n, "stop")); err == nil {
						t.Errorf("second record %s (%s): /stop in the refused chat paused session %s", c.id, c.kind, n)
						os.Remove(filepath.Join(dir, "sessions", n, "stop"))
					}
				}
				if err := clienv.SaveGroups(s.dir, map[string]bool{}, ""); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(dir, workspaces.DirName, other.ID+".json")); err != nil {
					t.Fatal(err)
				}
			}
			// With no bound dispatcher the Announcement executes nothing.
			ws.DispatcherSession = 0
			if err := workspaces.SaveIn(dir, ws); err != nil {
				t.Fatal(err)
			}
			for _, m := range one {
				if got := delivery.Route(delivery.ReadSessions(dir, time.Now()), m); len(got) != 0 {
					t.Errorf("no bound dispatcher: %s routed %+v", m.ID, got)
				}
			}
		})
	}
}

// allZero says whether every byte of b is zero, which no real secret should be.
func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
