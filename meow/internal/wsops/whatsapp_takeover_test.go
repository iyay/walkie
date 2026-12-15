package wsops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/harnessrt"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
)

func TestOwnerRefusalTakesOnlyAGoneOrIdleOwner(t *testing.T) {
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 1)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	live := harnessrt.OwnerUnknown
	old := TakeoverLiveness
	TakeoverLiveness = func(string, int) harnessrt.OwnerLive { return live }
	t.Cleanup(func() { TakeoverLiveness = old })
	var orders orderbook.OrderBook

	if _, why := OwnerRefusal(dir, &orders, 1); !strings.Contains(why, "cannot tell whether the old agent lives") {
		t.Fatalf("unknown owner: %q", why)
	}
	live = harnessrt.OwnerGone
	if got, why := OwnerRefusal(dir, &orders, 1); got != harnessrt.OwnerGone || why != "" {
		t.Fatalf("gone owner: %v %q", got, why)
	}
	live = harnessrt.OwnerAlive
	if _, why := OwnerRefusal(dir, &orders, 1); !strings.Contains(why, "has no pane on record") {
		t.Fatalf("live owner with no pane: %q", why)
	}
	statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"tmux","pane":"%1"}`)
	statedir.WriteFile(filepath.Join(d, "open-orders"), `{"id":"O1","chat":"g1@g.us","text":"build it"}`+"\n")
	if _, why := OwnerRefusal(dir, &orders, 1); why != "the old agent is busy: an order is open." {
		t.Fatalf("live owner with an open order: %q", why)
	}
}
