package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

func TestInboundMediaEvents(t *testing.T) {
	for _, kind := range []string{"video", "document"} {
		t.Run(kind, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			ownGroup(t, s)
			ci := &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
			msg := &waE2E.Message{}
			if kind == "video" {
				msg.VideoMessage = &waE2E.VideoMessage{Caption: proto.String("look"), ContextInfo: ci}
			} else {
				msg.DocumentMessage = &waE2E.DocumentMessage{FileName: proto.String("../../a.txt"), Mimetype: proto.String("text/plain"), ContextInfo: ci}
			}
			evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: types.NewJID("120363000000000001", types.GroupServer), IsFromMe: true}, ID: "MEDIA", Timestamp: time.Now()}, Message: msg}
			eventHandler(s, nil, newInbound(), newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))(evt)
			deadline := time.Now().Add(2 * time.Second)
			for {
				b, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
				if len(b) > 0 {
					var m map[string]any
					if err := json.Unmarshal(b, &m); err != nil {
						t.Fatal(err)
					}
					a, ok := m["attachment"].(map[string]any)
					if !ok || a["kind"] != kind || a["error"] == nil || m["forwarded"] != true {
						t.Fatalf("missing media outcome: %s", b)
					}
					if kind == "video" && !strings.Contains(m["text"].(string), "look") {
						t.Fatalf("caption lost: %s", b)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("media disappeared")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

func TestInboundMediaStorage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		size     uint64
		data     []byte
		fetchErr error
		wantErr  string
	}{
		{name: "small", data: []byte("hello")},
		{name: "unknown size", data: []byte("hello")},
		{name: "at limit", size: 26214400, data: make([]byte, 26214400)},
		{name: "advertised oversize", size: 26214401, wantErr: "25 MiB"},
		{name: "dishonest size", size: 1, data: make([]byte, 26214401), wantErr: "25 MiB"},
		{name: "no size oversize", data: make([]byte, 26214401), wantErr: "25 MiB"},
		{name: "fetch error", fetchErr: errors.New("network secret"), wantErr: "download failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			ownGroup(t, s)
			calls := 0
			m := wire.InMsg{Chat: firstGroup, ID: "../collision", Text: "caption", Attachment: &wire.Attachment{Kind: "document", Name: "../../evil\n.txt", MIME: "text/plain"}, MediaSize: tc.size, Media: func(ctx context.Context) ([]byte, error) { calls++; return tc.data, tc.fetchErr }}
			s.onMessage(m)
			b, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
			var got wire.InMsg
			json.Unmarshal(b, &got)
			a := got.Attachment
			if a == nil || !strings.Contains(got.Text, "caption") {
				t.Fatalf("lost outcome: %s", b)
			}
			if tc.wantErr != "" {
				if !strings.Contains(a.Error, tc.wantErr) || a.Path != "" {
					t.Fatalf("bad failure: %+v", a)
				}
				if tc.size > 26214400 && calls != 0 {
					t.Fatal("downloaded rejected file")
				}
			} else {
				if a.Error != "" || filepath.Dir(a.Path) != filepath.Join(dir, "media") {
					t.Fatalf("bad storage: %+v", a)
				}
				fi, err := os.Stat(a.Path)
				if err != nil || fi.Size() != int64(len(tc.data)) || fi.Mode().Perm() != 0600 {
					t.Fatalf("file: %v %v", fi, err)
				}
				s.onMessage(m)
				lines := strings.Split(strings.TrimSpace(string(mustRead(t, filepath.Join(dir, "inbox.jsonl")))), "\n")
				var next wire.InMsg
				json.Unmarshal([]byte(lines[1]), &next)
				if next.Attachment.Path == a.Path {
					t.Fatal("collision overwrote first file")
				}
			}
			before := calls
			m.Chat = "123@s.whatsapp.net"
			s.onMessage(m)
			if calls != before {
				t.Fatal("downloaded another chat")
			}
			s.onMessage(wire.InMsg{Chat: firstGroup, ID: "NEXT", Text: "later"})
			if !strings.Contains(string(mustRead(t, filepath.Join(dir, "inbox.jsonl"))), "later") {
				t.Fatal("later message lost")
			}
		})
	}
}
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInboundMediaFailureOutcomes(t *testing.T) {
	old := daemonapi.MediaTimeout
	daemonapi.MediaTimeout = 10 * time.Millisecond
	defer func() { daemonapi.MediaTimeout = old }()
	for _, name := range []string{"timeout", "symlink storage", "storage failure"} {
		t.Run(name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			ownGroup(t, s)
			a := &wire.Attachment{Kind: "document", Name: "a.txt"}
			fetch := func(context.Context) ([]byte, error) { return []byte("text"), nil }
			want := ""
			switch name {
			case "timeout":
				want = "timed out"
				fetch = func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
			case "symlink storage":
				want = "storage"
				if err := os.Symlink(t.TempDir(), filepath.Join(dir, "media")); err != nil {
					t.Fatal(err)
				}
			case "storage failure":
				want = "storage"
				os.WriteFile(filepath.Join(dir, "media"), []byte("keep"), 0600)
			}
			s.onMessage(wire.InMsg{Chat: firstGroup, ID: "BAD", Text: "caption", Attachment: a, Media: fetch})
			var got wire.InMsg
			json.Unmarshal(mustRead(t, filepath.Join(dir, "inbox.jsonl")), &got)
			if got.Attachment == nil || !strings.Contains(got.Attachment.Error, want) || !strings.Contains(got.Text, "caption") {
				t.Fatalf("failure lost: %+v", got)
			}
		})
	}
}

// The agent reads every document, so the watcher keeps each one. The name comes from the sender,
// so only a short plain extension survives, and never the voice note one.
func TestInboundDocumentKeepsASafeExtension(t *testing.T) {
	cases := map[string]string{
		"report.docx": ".docx", "SCAN.PDF": ".pdf", "data.tar.gz": ".gz", "notes": "",
		"trailing.": "", "x.abcdefghijk": "", "x.résumé": "", "a/b.sh;rm": "", "song.opus": "",
		"ten.abcdefghij": ".abcdefghij",
	}
	for name, wantExt := range cases {
		t.Run(name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			ownGroup(t, s)
			a := &wire.Attachment{Kind: "document", Name: name}
			fetch := func(context.Context) ([]byte, error) { return []byte("text"), nil }
			s.onMessage(wire.InMsg{Chat: firstGroup, ID: "DOC", Text: "caption", Attachment: a, Media: fetch})
			var got wire.InMsg
			json.Unmarshal(mustRead(t, filepath.Join(dir, "inbox.jsonl")), &got)
			if got.Attachment == nil || got.Attachment.Error != "" || got.Attachment.Path == "" {
				t.Fatalf("document %q was turned away: %+v", name, got.Attachment)
			}
			path := got.Attachment.Path
			if ext := filepath.Ext(path); ext != wantExt {
				t.Errorf("document %q saved as %q, want extension %q", name, path, wantExt)
			}
			if filepath.Dir(path) != filepath.Join(dir, "media") || !strings.HasPrefix(filepath.Base(path), "attachment-") {
				t.Errorf("document %q saved outside the media folder or under its own name: %q", name, path)
			}
			if !strings.HasPrefix(got.Text, "[document "+path+"] caption") {
				t.Errorf("tag %q does not name the saved path", got.Text)
			}
		})
	}
}
