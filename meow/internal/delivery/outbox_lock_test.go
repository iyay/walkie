package delivery

import (
	"strconv"
	"sync"
	"testing"

	"walkie/internal/wire"
)

// runAtOnce starts n goroutines together and waits for all of them. Each gets its own number.
func runAtOnce(n int, job func(i int)) {
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start
			job(i)
		}(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
}

func TestOutboxAddsAtOnceKeepTheirOrder(t *testing.T) {
	o := NewOutbox(t.TempDir())
	const n = 50
	got := make([]OutboxItem, n)
	errs := make([]error, n)
	runAtOnce(n, func(i int) {
		got[i], errs[i] = o.Add(OutboxItem{
			ID: "m" + strconv.Itoa(i), Kind: OutboxText,
			Req: wire.Request{Cmd: "send", To: outboxGroup, Text: "text"},
		})
	})
	seen := map[int]bool{}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("add %d: %v", i, errs[i])
		}
		if seen[got[i].Seq] {
			t.Fatalf("queue number %d was given twice", got[i].Seq)
		}
		seen[got[i].Seq] = true
	}
	items, err := o.Items(outboxGroup)
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	if len(items) != n {
		t.Fatalf("%d items on disk, want %d", len(items), n)
	}
	for i, it := range items {
		if it.Seq != i+1 {
			t.Fatalf("item %d has queue number %d, want %d", i, it.Seq, i+1)
		}
	}
}
