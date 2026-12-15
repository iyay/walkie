package app

import (
	"os"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/wsops"
)

// The Claude source hears one LAUNCH item that tells it to start the child with the app's own
// session tool, for this exact request and folder, and the child's start line with the claim.
func TestNativeAppClaudeQueuesTheSourceLaunch(t *testing.T) {
	s, _, dir, w, p := nativeClaimRig(t)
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

// With no reachable source nothing is queued, the claim stays free, and no other way runs.
func TestNativeAppClaudeNeedsItsSource(t *testing.T) {
	s, _, dir, _, p := nativeClaimRig(t)
	if err := s.launchNativeClaude(p, func(int) harnessrt.OwnerLive { return harnessrt.OwnerGone }); err == nil {
		t.Fatal("launched with no source")
	}
	if items, _ := delivery.ReadQueueFile(s.dir, 3); len(items) != 0 {
		t.Fatalf("queued %+v", items)
	}
	if cur, _ := chatgroups.LoadPendingGroup(dir, adoptGroup); cur.Native != nil {
		t.Fatalf("claim spent: %+v", cur.Native)
	}
}

// Only a child that really bound marks the app ready: before that the registration says no.
func TestNativeAppClaudeReadyOnlyAfterTheChildBinds(t *testing.T) {
	s, wa, dir, w, p := nativeClaimRig(t)
	serveTest(t, s, dir)
	wa.facts = map[string]wsops.GroupFacts{}
	if err := s.launchNativeClaude(p, alive); err != nil {
		t.Fatal(err)
	}
	if reg, _ := harnessrt.LoadNativeRegistration(dir, w.ID, "Claude Code"); reg.Ready {
		t.Fatal("ready before any child bound")
	}
	if code, out, errOut := childStart(t, dir, w.Root, "Claude Code", "claude-child", adoptGroup+"/"+p.Launch, claudeApp+"/Contents/MacOS/Claude"); code != 0 {
		t.Fatalf("child start %d %q %q", code, out, errOut)
	}
	if reg, _ := harnessrt.LoadNativeRegistration(dir, w.ID, "Claude Code"); !reg.Ready {
		t.Fatalf("registration %+v not ready after the child bound", reg)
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
