package watching

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
)

// silentWaiter is a daemon connection whose far end reads what the watcher sends and never
// answers. The far end is returned so a test can also make it talk.
func silentWaiter(t *testing.T) (*QueueWaiter, net.Conn) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	go io.Copy(io.Discard, server)
	w := &QueueWaiter{Conn: client, Dec: json.NewDecoder(bufio.NewReader(client)), Frame: make(chan struct{}, 1)}
	return w, server
}

// within runs call and fails the test when it is still running after 5 seconds.
func within(t *testing.T, stuck string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		call()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(stuck)
	}
}

func TestWaitItemsEndsOnKeepaliveGap(t *testing.T) {
	old := WatchSilenceAfter
	WatchSilenceAfter = 80 * time.Millisecond
	t.Cleanup(func() { WatchSilenceAfter = old })
	w, _ := silentWaiter(t)
	c := &clienv.Env{Dir: t.TempDir()}

	var err error
	within(t, "WaitItems still blocked on a silent daemon", func() {
		_, err = WaitItems(c, context.Background(), w, 1, false)
	})
	if !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("WaitItems error = %v, want watching.ErrNoAnswer", err)
	}
	if !IsWalkieSideFailure(err) {
		t.Fatalf("WaitItems error %v would not be retried", err)
	}

	t.Run("an ack on a silent daemon ends", func(t *testing.T) {
		old := WatchAckWait
		WatchAckWait = 50 * time.Millisecond
		t.Cleanup(func() { WatchAckWait = old })
		w, _ := silentWaiter(t)

		var err error
		within(t, "ack still blocked on a silent daemon", func() { err = w.Ack() })
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("ack error = %v, want watching.ErrNoAnswer", err)
		}
	})

	t.Run("signs of life keep a long wait", func(t *testing.T) {
		WatchSilenceAfter = 100 * time.Millisecond
		w, server := silentWaiter(t)

		// Keepalives arrive well inside the gap, for three times the gap, then an item comes.
		go func() {
			enc := json.NewEncoder(server)
			for i := 0; i < 15; i++ {
				time.Sleep(20 * time.Millisecond)
				if enc.Encode(daemonapi.Response{OK: true, Keepalive: true}) != nil {
					return
				}
			}
			enc.Encode(daemonapi.Response{OK: true, Items: []delivery.Routed{{ID: "m1"}}})
		}()
		var got []delivery.Routed
		var err error
		within(t, "WaitItems never returned", func() {
			got, err = WaitItems(c, context.Background(), w, 1, false)
		})
		if err != nil {
			t.Fatalf("WaitItems error = %v, want the item", err)
		}
		if len(got) != 1 || got[0].ID != "m1" {
			t.Fatalf("items = %+v, want m1", got)
		}
	})
}
