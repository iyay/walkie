package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"walkie/internal/harnessrt"
)

func exitStoreRig(t *testing.T) (*codexExitStore, harnessrt.CodexExitTarget) {
	t.Helper()
	r := exitTerminalTestRig(t)
	target, err := codexExitTargetFor(context.Background(), r.dir, 1, "thread-1", r.run)
	if err != nil {
		t.Fatal(err)
	}
	return &codexExitStore{dir: r.dir}, target
}

func TestCodexExitStateAdmission(t *testing.T) {
	store, target := exitStoreRig(t)
	now := time.Now()
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); op, err := store.admit(target, now); ids <- op.ID; errs <- err }()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	id := ""
	for got := range ids {
		if id != "" && got != id {
			t.Fatalf("duplicate operations: %s %s", id, got)
		}
		id = got
	}
	op, err := store.load(id)
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.admit(target, now.Add(time.Hour))
	if err != nil || !again.Deadline.Equal(op.Deadline) {
		t.Fatalf("deadline changed %+v %v", again, err)
	}
	if op.Stage != "pending" || !op.Deadline.Equal(now.Add(120*time.Second)) || op.Resume != "codex resume thread-1" {
		t.Fatalf("operation %+v", op)
	}
	if err := os.RemoveAll(filepath.Join(store.dir, "sessions")); err != nil {
		t.Fatal(err)
	}
	reopened := &codexExitStore{dir: store.dir}
	if got, err := reopened.load(id); err != nil || got.Target != target {
		t.Fatalf("retained %+v %v", got, err)
	}
	target.Thread = "thread-2"
	target.Rollout = strings.ReplaceAll(target.Rollout, "thread-1", "thread-2")
	next, err := store.admit(target, now)
	if err != nil {
		t.Fatal(err)
	}
	if next.ID == id {
		t.Fatal("reused session number inherited an operation")
	}
}

func TestCodexExitStateTransitions(t *testing.T) {
	store, target := exitStoreRig(t)
	op, err := store.admit(target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.move(op.ID, "pending", "completed", "done"); err == nil {
		t.Fatal("skipped cleanup and quit")
	}
	for _, edge := range [][2]string{{"pending", "closing"}, {"closing", "closed"}, {"closed", "quitting"}, {"quitting", "completed"}} {
		op, err = store.move(op.ID, edge[0], edge[1], "confirmed")
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.move(op.ID, "pending", "closing", ""); err == nil {
		t.Fatal("stale worker claimed a completed exit")
	}
	if _, err := store.move(op.ID, "completed", "quitting", ""); err == nil {
		t.Fatal("replayed quit")
	}
}

func TestCodexExitStateRejectsInvalidRecords(t *testing.T) {
	store, target := exitStoreRig(t)
	op, err := store.admit(target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.path(op.ID))
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	json.Unmarshal(raw, &object)
	bad := []string{"null", "{}", "[]", `{"stage":"pending"}`}
	for _, key := range []string{"id", "target", "deadline", "stage", "resume"} {
		copy := map[string]any{}
		json.Unmarshal(raw, &copy)
		delete(copy, key)
		b, _ := json.Marshal(copy)
		bad = append(bad, string(b))
	}
	for _, value := range []string{"../escape", "unknown"} {
		copy := map[string]any{}
		json.Unmarshal(raw, &copy)
		copy["id"] = value
		b, _ := json.Marshal(copy)
		bad = append(bad, string(b))
	}

	for _, change := range []func(map[string]any){
		func(m map[string]any) { m["deadline"] = nil },
		func(m map[string]any) { m["resume"] = "codex resume foreign" },
		func(m map[string]any) { m["target"].(map[string]any)["thread"] = "../foreign" },
		func(m map[string]any) { m["target"].(map[string]any)["rollout"] = "/tmp/foreign.jsonl" },
		func(m map[string]any) { m["target"].(map[string]any)["owner"] = nil },
		func(m map[string]any) { m["target"].(map[string]any)["pane"] = nil },
		func(m map[string]any) { m["target"].(map[string]any)["group"] = "not a group" },
	} {
		copy := map[string]any{}
		json.Unmarshal(raw, &copy)
		change(copy)
		b, _ := json.Marshal(copy)
		bad = append(bad, string(b))
	}

	for _, body := range bad {
		os.WriteFile(store.path(op.ID), []byte(body), 0600)
		if _, err := store.load(op.ID); err == nil {
			t.Fatalf("accepted %s", body)
		}
		if _, err := store.admit(target, time.Now()); err == nil {
			t.Fatalf("admitted over corrupt state %s", body)
		}
	}
	for _, id := range []string{"", "../escape", "null", strings.Repeat("f", 33)} {
		if _, err := store.load(id); err == nil {
			t.Fatalf("accepted id %q", id)
		}
	}
	os.WriteFile(store.path(op.ID), raw, 0600)
	object["stage"] = "invented"
	b, _ := json.Marshal(object)
	os.WriteFile(store.path(op.ID), b, 0600)
	if _, err := store.load(op.ID); err == nil {
		t.Fatal("accepted unknown stage")
	}
}

func TestCodexExitStateWriteFailureKeepsRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	store, target := exitStoreRig(t)
	op, err := store.admit(target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(store.path(op.ID))
	if err := os.Chmod(root, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(root, 0700) })
	if _, err := store.move(op.ID, "pending", "closing", ""); err == nil {
		t.Fatal("write unexpectedly succeeded")
	}
	got, err := store.load(op.ID)
	if err != nil || got.Stage != "pending" {
		t.Fatalf("lost prior record %+v %v", got, err)
	}
}
