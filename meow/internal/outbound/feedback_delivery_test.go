package outbound

import (
	"context"
	"testing"

	"walkie/internal/orderbook"
	"walkie/internal/report"
	"walkie/internal/wire"
)

func TestFeedbackQuote(t *testing.T) {
	dir := t.TempDir()
	store := report.NewFeedbackStore(dir)
	if err := store.Configure(context.Background(), "https://collector.example.workers.dev/", "test-only-feedback-token-not-a-secret"); err != nil {
		t.Fatal(err)
	}
	binding, _ := report.FeedbackRandomID()
	item, err := store.Accept(context.Background(), report.FeedbackOrigin{Account: "me", Chat: "123-456@g.us", Session: 1, Binding: binding}, "F1", "keep this", "Codex", "0.1")
	if err != nil {
		t.Fatal(err)
	}
	unknown, _ := report.FeedbackRandomID()
	const sender = "me@s.whatsapp.net"
	cases := []struct {
		name  string
		parts map[string]string
		want  wire.QuoteRef
		ok    bool
	}{
		{"no feedback id", nil, wire.QuoteRef{}, false},
		{"id the store does not hold", map[string]string{"feedback-sent": unknown}, wire.QuoteRef{}, false},
		{"held item", map[string]string{"feedback-sent": item.ID}, wire.QuoteRef{ID: "F1", Text: orderbook.QuoteText("keep this"), Sender: sender}, true},
	}
	for _, c := range cases {
		got, ok := FeedbackQuote(dir, sender, wire.Request{Parts: c.parts})
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
