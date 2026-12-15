package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/phonestart"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
)

// A description picks an app only for a harness that has one; every terminal word keeps its
// meaning, and a bare app word picks nothing.
func TestNativeAppGroupWiringParsesAppChoices(t *testing.T) {
	harnesses := []string{"Claude Code", "Codex", "OMP"}
	terminals := []string{"herdr", "rex", "tmux"}
	for text, want := range map[string]phonestart.GroupChoice{
		"codex app":     {Harness: "Codex", Terminal: harnesskit.NativeTerminal},
		"Native Claude": {Harness: "Claude Code", Terminal: harnesskit.NativeTerminal},
		"codex herdr":   {Harness: "Codex", Terminal: "herdr"},
		"claude rex":    {Harness: "Claude Code", Terminal: "rex"},
		"omp app":       {},
		"app":           {},
		"codex app rex": {},
	} {
		got, _, ok := launchWords(text, harnesses, terminals)
		if ok != (want != phonestart.GroupChoice{}) || got != want {
			t.Fatalf("%q: got %+v, %v; want %+v", text, got, ok, want)
		}
	}
}

// One launcher success and one pending error pass through the group launch unchanged: the Claude
// source gets its LAUNCH item, and a Codex app with no registration leaves the group waiting with
// that reason.
func TestNativeAppGroupWiringReachesTheLaunchers(t *testing.T) {
	s, wa, dir, _, p := nativeClaimRig(t)
	old := nativeOwner
	nativeOwner = func(string) func(int) harnessrt.OwnerLive { return alive }
	t.Cleanup(func() { nativeOwner = old })
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Claude Code", Terminal: harnesskit.NativeTerminal})
	if items, _ := delivery.ReadQueueFile(s.dir, 3); len(items) != 1 || items[0].Kind != harnessrt.KindLaunch {
		t.Fatalf("source queue %+v, sent %q", items, wa.sent)
	}

	s2, wa2, dir2, _, p2 := nativeClaimRig(t)
	s2.runPendingLaunch(p2, phonestart.GroupChoice{Harness: "Codex", Terminal: harnesskit.NativeTerminal})
	if len(wa2.sent) != 1 || !strings.Contains(strings.Join(wa2.sent, "\n"), "no Codex app") {
		t.Fatalf("sent %q", wa2.sent)
	}
	if cur, _ := chatgroups.LoadPendingGroup(dir2, adoptGroup); cur.Launch != "" || cur.Native != nil || cur.Dead {
		t.Fatalf("pending %+v, want it free for another answer", cur)
	}
	_ = dir
}

// nativeRecoveryRig is the launch rig with Codex session #6 saved in the Codex app, its thread's
// history on disk, and fakes for the app opener and codex queue.
func nativeRecoveryRig(t *testing.T, harness, id string) (*recLaunchRig, *[]string, *[]string) {
	t.Helper()
	r := newRecLaunchRig(t, "rex", "rex")
	r.term.onLaunch = nil
	d := r.session(t, 6, harness, id)
	app := harnessrt.NativeApp{BundleID: harnesskit.NativeAppIDs[harness], Path: t.TempDir()}
	if err := harnessrt.SaveSessionNativeApp(d, app); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(r.home, "codex-home")
	statedir.WriteFile(filepath.Join(d, "codex-home"), codexHome+"\n")
	r.history(t, "codex-home/sessions/2026/11/05/rollout-x-"+id+".jsonl")
	var opened, queued []string
	oldOpen, oldQueue := harnessrt.OpenNativeURL, harnessrt.QueueCodexThread
	t.Cleanup(func() { harnessrt.OpenNativeURL, harnessrt.QueueCodexThread = oldOpen, oldQueue })
	harnessrt.OpenNativeURL = func(_ context.Context, appPath, url string) error {
		opened = append(opened, appPath+" "+url)
		return nil
	}
	harnessrt.QueueCodexThread = func(_ context.Context, home, thread, message string) error {
		queued = append(queued, thread+" "+message)
		return nil
	}
	return r, &opened, &queued
}

// A Codex session saved in the Codex app comes back there: the same thread opens in the same
// app and is asked to resume its own session number; no terminal opens.
func TestNativeAppRecoveryRestoresCodexInItsApp(t *testing.T) {
	r, opened, queued := nativeRecoveryRig(t, "Codex", recCodexID)
	rec := r.recovery()
	rec.CodexAlive = func(_, thread string) (bool, error) { return len(*queued) == 1 && thread == recCodexID, nil }
	rec.Handoff = func(_ context.Context, n int, _, _ string) error {
		r.mu.Lock()
		r.watched[n] = true
		r.mu.Unlock()
		return nil
	}
	checks := resumeall.RecoveryChecks{Owner: func(int) harnessrt.OwnerLive { return harnessrt.OwnerGone }, Terminal: resumeall.RecoveryTerminal(r.term)}
	claimed, release := resumeall.ClaimSessionRecovery(context.Background(), r.state, 6, checks)
	got, moved := rec.RecoverSession(context.Background(), claimed, release)
	if got.State != resumeall.RecoveryRestored || moved != "" || r.term.launched() != 0 {
		t.Fatalf("result %+v, moved %q, terminal launches %d", got, moved, r.term.launched())
	}
	app, _ := harnessrt.SessionNativeApp(r.c.SessionDir(6))
	if !slices.Equal(*opened, []string{app.Path + " codex://threads/" + recCodexID}) || len(*queued) != 1 || !strings.Contains((*queued)[0], "walkie resume 6") {
		t.Fatalf("opened %v, queued %v", *opened, *queued)
	}
	if got := strings.TrimSpace(statedir.SessionFile(r.c.SessionDir(6), "group")); got != "120363@g.us" {
		t.Fatalf("group %q", got)
	}
}

// A saved Codex thread with no history is never opened or replaced; a Claude app conversation,
// which walkie has no proven way to reopen, stays pending with that reason. Neither opens a
// terminal.
func TestNativeAppRecoveryKeepsWhatItCannotRestorePending(t *testing.T) {
	t.Run("codex without history", func(t *testing.T) {
		r, opened, _ := nativeRecoveryRig(t, "Codex", recCodexID)
		os.RemoveAll(filepath.Join(r.home, "codex-home"))
		got, _ := r.recover(t, 6)
		if got.State != resumeall.RecoveryFailed || !strings.Contains(got.Reason, "history") || len(*opened) != 0 || r.term.launched() != 0 {
			t.Fatalf("result %+v, opened %v", got, *opened)
		}
	})
	t.Run("claude app", func(t *testing.T) {
		r, opened, _ := nativeRecoveryRig(t, "Claude Code", "9c3281c0-1b0b-4ca0-a290-f59712f1b04b")
		got, _ := r.recover(t, 6)
		if got.State != resumeall.RecoveryPending || !strings.Contains(got.Reason, "Claude app") || len(*opened) != 0 || r.term.launched() != 0 {
			t.Fatalf("result %+v, opened %v", got, *opened)
		}
		noClaimFile(t, r.recoverRig, 6)
	})
}
