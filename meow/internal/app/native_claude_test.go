package app

import (
	"os"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
)

// The Claude source hears one LAUNCH item that tells it to start the child with the app's own
// session tool, for this exact request and folder, and the child's start line with the claim.
func TestNativeAppClaudeQueuesTheSourceLaunch(t *testing.T) {
	s, _, dir, w, p := nativeClaimRig(t)
	// With no reachable source nothing is queued, and the claim stays free for the call below.
	if err := s.launchNativeClaude(p, func(int) harnessrt.OwnerLive { return harnessrt.OwnerGone }); err == nil {
		t.Fatal("launched with no source")
	}
	if items, _ := delivery.ReadQueueFile(s.dir, 3); len(items) != 0 {
		t.Fatalf("queued %+v", items)
	}
	if err := s.launchNativeClaude(p, alive); err != nil {
		t.Fatal(err)
	}
	items, _ := delivery.ReadQueueFile(s.dir, 3)
	if len(items) != 1 || items[0].Kind != harnessrt.KindLaunch {
		t.Fatalf("source queue %+v", items)
	}
	for _, want := range []string{"mcp__ccd_session__start_session", "user_asked", "fresh", w.Root, "walkie start --launch " + adoptGroup + "/" + p.Launch, "worktree"} {
		if !strings.Contains(items[0].Text, want) {
			t.Fatalf("launch text %q does not name %q", items[0].Text, want)
		}
	}
	if cur, _ := chatgroups.LoadPendingGroup(dir, adoptGroup); cur.Native == nil || cur.Native.Harness != "Claude Code" {
		t.Fatalf("pending %+v", cur)
	}
}

// A LAUNCH item that cannot be queued gives the claim back, so the user can answer again.
func TestNativeAppClaudeGivesTheClaimBackWhenTheQueueFails(t *testing.T) {
	s, _, dir, _, p := nativeClaimRig(t)
	if err := os.MkdirAll(delivery.QueuePath(s.dir, 3), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.launchNativeClaude(p, alive); err == nil {
		t.Fatal("launched with no queue")
	}
	if cur, _ := chatgroups.LoadPendingGroup(dir, adoptGroup); cur.Native != nil || cur.Launch != p.Launch {
		t.Fatalf("pending %+v", cur)
	}
}
