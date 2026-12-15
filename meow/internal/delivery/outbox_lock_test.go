package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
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

func TestOutboxAddsAtOnceNeverPassTheCap(t *testing.T) {
	o := NewOutbox(t.TempDir())
	for i := 0; i < OutboxCap-1; i++ {
		queueText(t, o, outboxGroup, "seed"+strconv.Itoa(i), "text")
	}
	const n = 20
	errs := make([]error, n)
	runAtOnce(n, func(i int) {
		_, errs[i] = o.Add(OutboxItem{
			ID: "late" + strconv.Itoa(i), Kind: OutboxText,
			Req: wire.Request{Cmd: "send", To: outboxGroup, Text: "text"},
		})
	})
	through, full := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			through++
		case errors.Is(err, ErrQueueFull):
			full++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if through != 1 || full != n-1 {
		t.Fatalf("%d adds got through and %d were refused, want 1 and %d", through, full, n-1)
	}
	if c := o.Count(outboxGroup); c != OutboxCap {
		t.Fatalf("%d items wait, want %d", c, OutboxCap)
	}
}

func TestOutboxAddRacingRemoveAndFailLeavesEveryItemWhole(t *testing.T) {
	o := NewOutbox(t.TempDir())
	var seeded []OutboxItem
	for i := 0; i < 10; i++ {
		seeded = append(seeded, queueText(t, o, outboxGroup, "seed"+strconv.Itoa(i), "text"))
	}
	const adds = 20
	runAtOnce(adds+8, func(i int) {
		switch {
		case i < adds:
			if _, err := o.Add(OutboxItem{
				ID: "new" + strconv.Itoa(i), Kind: OutboxText,
				Req: wire.Request{Cmd: "send", To: outboxGroup, Text: "text"},
			}); err != nil {
				t.Errorf("add %d: %v", i, err)
			}
		case i < adds+5:
			if err := o.Remove(seeded[i-adds]); err != nil {
				t.Errorf("remove: %v", err)
			}
		default:
			if err := o.Fail(seeded[5+i-adds-5]); err != nil {
				t.Errorf("fail: %v", err)
			}
		}
	})
	items, err := o.Items(outboxGroup)
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	if want := 10 + adds - 8; len(items) != want {
		t.Fatalf("%d items left, want %d", len(items), want)
	}
	var seqs []int
	for _, it := range items {
		seqs = append(seqs, it.Seq)
	}
	if !sort.IntsAreSorted(seqs) {
		t.Fatalf("queue numbers are not in order: %v", seqs)
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] == seqs[i-1] {
			t.Fatalf("queue number %d was given twice", seqs[i])
		}
	}
	// Only the three failed items sit in failed/. A broken read would have moved more.
	moved, err := os.ReadDir(filepath.Join(o.Root, outboxGroup, FailedDir))
	if err != nil {
		t.Fatalf("read failed/: %v", err)
	}
	if len(moved) != 3 {
		t.Fatalf("%d files in failed/, want 3", len(moved))
	}
}
