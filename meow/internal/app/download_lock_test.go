package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/wire"
)

func TestDownloadLockHeldFetchDoesNotHoldBackRequests(t *testing.T) {
	for _, kind := range []string{"image", "voice", "attachment"} {
		t.Run(kind, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			g := makeGroup(t, s, "@1")
			started, release := make(chan struct{}), make(chan struct{})
			fetch := func(ctx context.Context) ([]byte, error) {
				close(started)
				select {
				case <-release:
					return []byte("abc"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			m := wire.InMsg{Chat: g, ID: "D1", Text: "look"}
			switch kind {
			case "image":
				m.Image = fetch
			case "voice":
				m.Voice = fetch
			case "attachment":
				m.Attachment = &wire.Attachment{Kind: "document", Name: "a.txt", MIME: "text/plain"}
				m.MediaSize, m.Media = 3, fetch
			}
			done := make(chan struct{})
			go func() { s.onMessage(m); close(done) }()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("the download never started")
			}

			if r := answerSoon(t, s, wire.Request{Cmd: "status"}); !r.OK {
				t.Fatalf("status behind a held download: %+v", r)
			}
			if r := answerSoon(t, s, wire.Request{Cmd: "send", To: g, Text: "hi"}); !r.OK {
				t.Fatalf("send behind a held download: %+v", r)
			}

			close(release)
			<-done
			data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
			if !strings.Contains(string(data), `"id":"D1"`) {
				t.Fatalf("inbox after the download = %q", data)
			}
		})
	}
}
