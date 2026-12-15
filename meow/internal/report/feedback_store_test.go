package report

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const feedbackTestEndpoint = "https://collector.example.workers.dev/"
const feedbackTestToken = "test-only-feedback-token-not-a-secret"

func feedbackTestOrigin() FeedbackOrigin {
	return FeedbackOrigin{Account: "local-account", Chat: "120363000000000001@g.us", Session: 1, Binding: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
}

func TestFeedbackStoreDurableAcceptance(t *testing.T) {
	dir := t.TempDir()
	s := NewFeedbackStore(dir)
	ctx := context.Background()
	if err := s.Configure(ctx, feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	first, err := s.Accept(ctx, feedbackTestOrigin(), "source-a", "Keep my text\n=1+1", "Codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewFeedbackStore(dir).Accept(ctx, feedbackTestOrigin(), "source-a", "Keep my text\n=1+1", "Codex", "test")
	if err != nil || first.ID != second.ID {
		t.Fatalf("duplicate identity: %q %q %v", first.ID, second.ID, err)
	}
	upgraded, err := s.Accept(ctx, feedbackTestOrigin(), "source-a", "Keep my text\n=1+1", "OpenCode", "test-updated")
	if err != nil || upgraded.ID != first.ID || upgraded.Version != "test" || upgraded.Harness != "Codex" {
		t.Fatalf("redelivery changed original metadata: %+v %v", upgraded, err)
	}
	items, err := s.Items()
	if err != nil || len(items) != 1 || items[0].Text != "Keep my text\n=1+1" || items[0].State != "pending" {
		t.Fatalf("items %+v: %v", items, err)
	}
	for _, p := range []string{filepath.Join(s.Root, "config.json"), filepath.Join(s.Root, "items", first.ID+".json"), filepath.Join(s.Root, "credentials", first.Credential+".json")} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatalf("private state %s: %v", p, err)
		}
	}
}

func TestFeedbackStoreConcurrentSource(t *testing.T) {
	s := NewFeedbackStore(t.TempDir())
	ctx := context.Background()
	if err := s.Configure(ctx, feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ids := make(chan string, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, err := s.Accept(ctx, feedbackTestOrigin(), "source-a", "one thought", "pi", "test")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- rec.ID
		}()
	}
	wg.Wait()
	close(ids)
	first := ""
	for id := range ids {
		if first != "" && first != id {
			t.Fatal("duplicate feedback IDs")
		}
		first = id
	}
}

func TestFeedbackStoreRetryConfiguration(t *testing.T) {
	s := NewFeedbackStore(t.TempDir())
	ctx := context.Background()
	if err := s.Configure(ctx, feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Accept(ctx, feedbackTestOrigin(), "source-a", "original", "Codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	original := rec.Credential
	replacement := feedbackTestToken + "-replacement"
	if err := s.Configure(ctx, feedbackTestEndpoint, replacement); err != nil {
		t.Fatal(err)
	}
	saved, _ := s.Load(rec.ID)
	cfg, err := s.Credential(saved)
	if err != nil || cfg.Token != feedbackTestToken {
		t.Fatal("configuration changed an old credential")
	}
	retried, err := s.Retry(ctx, rec.ID)
	if err != nil || retried.Credential == original || retried.ID != rec.ID {
		t.Fatalf("same-endpoint retry: %+v %v", retried, err)
	}
	if err := s.Configure(ctx, "https://other.example.workers.dev/", replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Retry(ctx, rec.ID); err == nil {
		t.Fatal("migrated old feedback")
	}
	after, _ := s.Load(rec.ID)
	if after.Endpoint != feedbackTestEndpoint || after.Credential != retried.Credential {
		t.Fatal("refused retry modified old feedback")
	}
}

func TestFeedbackStoreRejectsInvalidOrUnavailableState(t *testing.T) {
	ctx := context.Background()
	s := NewFeedbackStore(t.TempDir())
	if _, err := s.Accept(ctx, feedbackTestOrigin(), "source", "text", "Codex", "test"); err == nil {
		t.Fatal("accepted without config")
	}
	// A token goes only to a workers.dev collector. Each of these could send it somewhere else.
	for _, endpoint := range []string{"https://script.google.com/macros/s/test/exec", "http://collector.example.workers.dev/",
		"https://collector.example.workers.dev:8443/", feedbackTestEndpoint + "?token=value", feedbackTestEndpoint + "#top",
		"https://user@collector.example.workers.dev/", feedbackTestEndpoint + "feedback", "https://Collector.example.workers.dev/",
		"https://workers.dev/", "https://x.workers.dev.evil.example/", "https://evil.example/x.workers.dev"} {
		if err := s.Configure(ctx, endpoint, feedbackTestToken); err == nil {
			t.Fatalf("accepted unsafe endpoint %q", endpoint)
		}
		builtIn := NewFeedbackStore(t.TempDir())
		builtIn.builtIn = FeedbackConfig{endpoint, feedbackTestToken}
		if _, source, err := builtIn.Resolve(); err == nil {
			t.Fatalf("built-in endpoint %q used as %q", endpoint, source)
		}
	}
	for _, endpoint := range []string{"https://collector.example.workers.dev", feedbackTestEndpoint} {
		if err := s.Configure(ctx, endpoint, feedbackTestToken); err != nil {
			t.Fatalf("refused %q: %v", endpoint, err)
		}
	}
	if _, err := s.Accept(ctx, feedbackTestOrigin(), "source", " ", "Codex", "test"); err == nil {
		t.Fatal("accepted blank text")
	}
	if err := os.WriteFile(filepath.Join(s.Root, "items", "bad.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(ctx, feedbackTestOrigin(), "source", "text", "Codex", "test"); err == nil {
		t.Fatal("ignored corrupt state")
	}
}

const feedbackOldEndpoint = "https://script.google.com/macros/s/old-collector/exec"

// writeAppsScriptState saves what walkie left on disk before the Worker: a config, its
// credential and one item per state, all naming the old Apps Script collector.
func writeAppsScriptState(t *testing.T, root string, states ...string) []FeedbackItem {
	t.Helper()
	for _, dir := range []string{"items", "credentials"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	old := FeedbackConfig{feedbackOldEndpoint, feedbackTestToken}
	for _, path := range []string{filepath.Join(root, "config.json"), filepath.Join(root, "credentials", old.reference()+".json")} {
		if err := feedbackWrite(path, old); err != nil {
			t.Fatal(err)
		}
	}
	var items []FeedbackItem
	for i, state := range states {
		item := FeedbackItem{ID: FeedbackHash(state)[:32], Source: FeedbackHash(state), Endpoint: old.Endpoint, Credential: old.reference(),
			Text: "old note " + state, Harness: "Codex", Version: "test", Origin: feedbackTestOrigin(), State: state,
			Next: time.Unix(int64(i), 0).UTC()}
		if err := feedbackWrite(filepath.Join(root, "items", item.ID+".json"), item); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	return items
}

func TestFeedbackStoreKeepsOldAppsScriptItems(t *testing.T) {
	ctx := context.Background()
	s := NewFeedbackStore(t.TempDir())
	old := writeAppsScriptState(t, s.Root, "sent", "pending")
	if _, err := s.Config(); err == nil {
		t.Fatal("a saved Apps Script config still counts as set up")
	}
	items, err := s.Items()
	if err != nil || len(items) != 2 {
		t.Fatalf("old items %+v: %v", items, err)
	}
	if _, err := s.Credential(old[1]); err == nil {
		t.Fatal("an old item still gets a credential, so it would be sent to Apps Script")
	}
	if err := s.Configure(ctx, feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(ctx, feedbackTestOrigin(), "new-source", "new note", "Codex", "test"); err != nil {
		t.Fatalf("old items stopped new feedback: %v", err)
	}
}
