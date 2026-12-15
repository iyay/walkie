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

func TestWatcherAckTimesOut(t *testing.T) {
	old := WatchAckWait
	WatchAckWait = 50 * time.Millisecond
	t.Cleanup(func() { WatchAckWait = old })
	w, _ := silentWaiter(t)

	done := make(chan error, 1)
	go func() { done <- w.Ack() }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("ack error = %v, want watching.ErrNoAnswer", err)
		}
		if !IsWalkieSideFailure(err) {
			t.Fatalf("ack error %v would not be retried", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ack still blocked on a silent daemon")
	}
}

func TestWaitItemsEndsOnKeepaliveGap(t *testing.T) {
	old := WatchSilenceAfter
	WatchSilenceAfter = 80 * time.Millisecond
	t.Cleanup(func() { WatchSilenceAfter = old })
	w, _ := silentWaiter(t)
	c := &clienv.Env{Dir: t.TempDir()}

	done := make(chan error, 1)
	go func() {
		_, err := WaitItems(c, context.Background(), w, 1, false)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("WaitItems error = %v, want watching.ErrNoAnswer", err)
		}
		if !IsWalkieSideFailure(err) {
			t.Fatalf("WaitItems error %v would not be retried", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitItems still blocked on a silent daemon")
	}
}

func TestWaitItemsSurvivesALongWaitWithKeepalives(t *testing.T) {
	old := WatchSilenceAfter
	WatchSilenceAfter = 100 * time.Millisecond
	t.Cleanup(func() { WatchSilenceAfter = old })
	w, server := silentWaiter(t)
	c := &clienv.Env{Dir: t.TempDir()}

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
	done := make(chan error, 1)
	var got []delivery.Routed
	go func() {
		var err error
		got, err = WaitItems(c, context.Background(), w, 1, false)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitItems error = %v, want the item", err)
		}
		if len(got) != 1 || got[0].ID != "m1" {
			t.Fatalf("items = %+v, want m1", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitItems never returned")
	}
}
