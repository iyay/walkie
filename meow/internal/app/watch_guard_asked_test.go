package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/watching"
)

// watchedWithAnOrder is a session whose watcher runs and that holds one order the agent read.
func watchedWithAnOrder(t *testing.T) (*cli, string) {
	t.Helper()
	c, dir := guardFixture(t, 3, "c-3")
	if err := watching.WriteLease(&c.Env, 3); err != nil {
		t.Fatal(err)
	}
	writeOpenEntries(t, c, 3, []openEntry{{longOrder, delivery.AdmissionConfirmed}})
	return c, dir
}

// stopsOf runs the guard once for each payload on one state folder, each as a new turn, and
// returns each block reason ("" when the stop went through).
func stopsOf(t *testing.T, dir string, payloads ...string) []string {
	t.Helper()
	var reasons []string
	for _, p := range payloads {
		reasons = append(reasons, guardReason(t, dir, p))
	}
	return reasons
}

func stopAsked(t *testing.T, c *cli) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.SessionDir(3), "stop-asked"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const plainStop = `{"session_id":"c-3"}`

func TestWatchGuardAsksOnceForEachOpenItem(t *testing.T) {
	t.Run("one order blocks once", func(t *testing.T) {
		_, dir := watchedWithAnOrder(t)
		got := stopsOf(t, dir, plainStop, plainStop)
		if !strings.Contains(got[0], "m-1") {
			t.Fatalf("first stop %q, want a block naming m-1", got[0])
		}
		if got[1] != "" {
			t.Fatalf("second stop blocked with %q; want it through", got[1])
		}
	})
	// Background work does not hold the question back: a task that never ends would keep it
	// back for good.
	t.Run("one order blocks once with a shell task running", func(t *testing.T) {
		_, dir := watchedWithAnOrder(t)
		busy := `{"session_id":"c-3","background_tasks":[{"id":"b1","type":"shell","status":"running","command":"npm run dev"}]}`
		got := stopsOf(t, dir, busy, busy)
		if !strings.Contains(got[0], "m-1") {
			t.Fatalf("first stop %q, want a block naming m-1", got[0])
		}
		if got[1] != "" {
			t.Fatalf("second stop blocked with %q; want it through", got[1])
		}
	})
	t.Run("a new order asks again and names both", func(t *testing.T) {
		c, dir := watchedWithAnOrder(t)
		stopsOf(t, dir, plainStop)
		writeOpenEntries(t, c, 3, []openEntry{{longOrder, delivery.AdmissionConfirmed}, {otherOrder, delivery.AdmissionConfirmed}})
		reason := guardReason(t, dir, plainStop)
		if !strings.Contains(reason, "m-1") || !strings.Contains(reason, "m-2") {
			t.Fatalf("reason %q, want a block naming m-1 and m-2", reason)
		}
	})
	t.Run("a closed id leaves the file", func(t *testing.T) {
		c, dir := watchedWithAnOrder(t)
		stopsOf(t, dir, plainStop)
		writeOpenEntries(t, c, 3, []openEntry{{otherOrder, delivery.AdmissionConfirmed}})
		if reason := guardReason(t, dir, plainStop); !strings.Contains(reason, "m-2") {
			t.Fatalf("reason %q, want a block naming m-2", reason)
		}
		if got := stopAsked(t, c); got != "m-2\n" {
			t.Fatalf("stop-asked %q, want only the open id", got)
		}
	})
	t.Run("no watcher still asks for one", func(t *testing.T) {
		c, dir := guardFixture(t, 3, "c-3")
		writeOpenEntries(t, c, 3, []openEntry{{longOrder, delivery.AdmissionConfirmed}})
		if err := os.WriteFile(filepath.Join(c.SessionDir(3), "stop-asked"), []byte("m-1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		reason := guardReason(t, dir, plainStop)
		if !strings.Contains(reason, "walkie watch 3") || strings.Contains(reason, "--done") {
			t.Fatalf("reason %q, want the watcher steps and no closing steps", reason)
		}
	})
	// A lost reminder is worse than a repeated one, so a broken file asks every time.
	t.Run("a stop-asked that cannot be used", func(t *testing.T) {
		c, dir := watchedWithAnOrder(t)
		if err := os.Mkdir(filepath.Join(c.SessionDir(3), "stop-asked"), 0o700); err != nil {
			t.Fatal(err)
		}
		for i, reason := range stopsOf(t, dir, plainStop, plainStop) {
			if reason == "" {
				t.Fatalf("stop %d went through, want a block", i+1)
			}
		}
	})
	// An answer the outbox sets aside opens its order again, and the agent must hear of it,
	// whatever stops came while the answer was queued.
	for name, middle := range map[string]string{
		"a plain stop":     plainStop,
		"a sent-back stop": `{"session_id":"c-3","stop_hook_active":true}`,
	} {
		t.Run("a set-aside answer asks again after "+name, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "c-3")
			if err := watching.WriteLease(&c.Env, 3); err != nil {
				t.Fatal(err)
			}
			owed := `{"id":"m-3","chat":"g","text":"queued one"}`
			writeOpenEntries(t, c, 3, []openEntry{{owed, delivery.AdmissionConfirmed}})
			stopsOf(t, dir, plainStop)
			writeOpenEntries(t, c, 3, []openEntry{{queuedOrder, delivery.AdmissionConfirmed}})
			if reason := guardReason(t, dir, middle); reason != "" {
				t.Fatalf("stop with the answer queued blocked with %q", reason)
			}
			s := &server{dir: dir}
			if err := s.orders.ClearQueuedAnswer(s.dir, 3, "Q1"); err != nil {
				t.Fatal(err)
			}
			if reason := guardReason(t, dir, plainStop); !strings.Contains(reason, "m-3") {
				t.Fatalf("reason %q, want a block naming m-3 once its answer was set aside", reason)
			}
		})
	}
	// A stop-asked that cannot be cleaned must not keep the order shut: the answer is still owed.
	t.Run("a set-aside answer opens its order even when stop-asked cannot be cleaned", func(t *testing.T) {
		c, dir := guardFixture(t, 3, "c-3")
		if err := watching.WriteLease(&c.Env, 3); err != nil {
			t.Fatal(err)
		}
		writeOpenEntries(t, c, 3, []openEntry{{queuedOrder, delivery.AdmissionConfirmed}})
		if err := os.Mkdir(filepath.Join(c.SessionDir(3), "stop-asked"), 0o700); err != nil {
			t.Fatal(err)
		}
		s := &server{dir: dir}
		if err := s.orders.ClearQueuedAnswer(s.dir, 3, "Q1"); err != nil {
			t.Fatalf("ClearQueuedAnswer: %v", err)
		}
		if reason := guardReason(t, dir, plainStop); !strings.Contains(reason, "m-3") {
			t.Fatalf("reason %q, want a block naming m-3 once its answer was set aside", reason)
		}
	})
	// With no reopened order there is nothing to forget, so a broken file is no error.
	t.Run("forgetting no ids touches nothing", func(t *testing.T) {
		c, _ := watchedWithAnOrder(t)
		if err := os.Mkdir(filepath.Join(c.SessionDir(3), "stop-asked"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := clienv.ForgetAsked(&c.Env, 3, nil); err != nil {
			t.Fatalf("ForgetAsked with no ids: %v", err)
		}
	})
	t.Run("a stop-asked that cannot be written", func(t *testing.T) {
		c, dir := watchedWithAnOrder(t)
		sd := c.SessionDir(3)
		if err := os.Chmod(sd, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(sd, 0o700) })
		for i, reason := range stopsOf(t, dir, plainStop, plainStop) {
			if reason == "" {
				t.Fatalf("stop %d went through, want a block", i+1)
			}
		}
	})
}
