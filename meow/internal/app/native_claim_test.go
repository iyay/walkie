package app

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

var claudeNative = harnessrt.NativeApp{BundleID: "com.anthropic.claudefordesktop", Path: claudeApp}

// nativeClaimRig is a daemon with a phone group whose launch is claimed, and a Claude session #3
// in the Claude app that the workspace registered as its source.
func nativeClaimRig(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace, chatgroups.PendingGroup) {
	t.Helper()
	s, wa, dir, w := adoptRig(t)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID}); err != nil {
		t.Fatal(err)
	}
	p, ok := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{})
	if !ok {
		t.Fatal("no claim")
	}
	d := statedir.SessionDir(dir, 3)
	os.MkdirAll(d, 0o700)
	for name, data := range map[string]string{"harness": "Claude Code", "harness-id": "claude-src", workspaces.File: w.ID, "group": "120363000000000093@g.us"} {
		statedir.WriteFile(filepath.Join(d, name), data+"\n")
	}
	if _, _, err := harnessrt.RegisterNativeOrigin(dir, w.ID, "Claude Code", claudeNative, 3, "claude-src", false); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, w, p
}

func alive(int) harnessrt.OwnerLive { return harnessrt.OwnerAlive }

// Two deliveries that both read the claim before either writes it still start one native launch.
func TestNativeAppClaimIsConsumedOnce(t *testing.T) {
	s, _, dir, _, p := nativeClaimRig(t)
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	old := nativeClaimAfterRead
	nativeClaimAfterRead = func() { arrived <- struct{}{}; <-release }
	t.Cleanup(func() { nativeClaimAfterRead = old })
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.claimNativeLaunch(adoptGroup, p.Launch, "Claude Code", alive)
		}()
	}
	<-arrived
	<-arrived
	close(release)
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("errors %v, want exactly one claim", errs)
	}
	cur, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || cur.Native == nil || cur.Native.Source != 3 || cur.Native.Stage != nativeRequested || cur.Native.App != claudeNative {
		t.Fatalf("pending %+v, %v", cur, err)
	}
}

// Only a live, unexpired claim of a group the user made, in a workspace that stays, with a
// reachable source, starts a native launch. Nothing else writes the claim.
func TestNativeAppClaimRefuses(t *testing.T) {
	cases := map[string]func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (group, launch, harness string, owner func(int) harnessrt.OwnerLive){
		"stale claim": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			p.ClaimedAt = time.Now().Add(-2 * chatgroups.PendingGrace)
			chatgroups.SavePendingGroup(dir, *p)
			return adoptGroup, p.Launch, "Claude Code", alive
		},
		"dead launch": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			p.Dead = true
			chatgroups.SavePendingGroup(dir, *p)
			return adoptGroup, p.Launch, "Claude Code", alive
		},
		"wrong token": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			return adoptGroup, "ffffffffffff", "Claude Code", alive
		},
		"workspace being removed": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Removing = true })
			return adoptGroup, p.Launch, "Claude Code", alive
		},
		"source not running": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			return adoptGroup, p.Launch, "Claude Code", func(int) harnessrt.OwnerLive { return harnessrt.OwnerGone }
		},
		"no app for the harness": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			return adoptGroup, p.Launch, "Codex", alive
		},
		"malformed group": func(t *testing.T, s *server, dir string, w workspaces.Workspace, p *chatgroups.PendingGroup) (string, string, string, func(int) harnessrt.OwnerLive) {
			return "../x", p.Launch, "Claude Code", alive
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s, _, dir, w, p := nativeClaimRig(t)
			group, launch, harness, owner := setup(t, s, dir, w, &p)
			if _, err := s.claimNativeLaunch(group, launch, harness, owner); err == nil {
				t.Fatal("claimed")
			}
			if cur, err := chatgroups.LoadPendingGroup(dir, adoptGroup); err == nil && cur.Native != nil {
				t.Fatalf("claim written: %+v", cur.Native)
			}
		})
	}
}

// The source hears the launch as its own kind of item, which is never a user order or a peer
// message, so its text alone can authorize nothing.
func TestNativeAppClaimQueuesALaunchItemToTheSource(t *testing.T) {
	s, _, _, _, p := nativeClaimRig(t)
	claimed, err := s.claimNativeLaunch(adoptGroup, p.Launch, "Claude Code", alive)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.q.LaunchControl(s.dir, claimed, "start the child"); err != nil {
		t.Fatal(err)
	}
	items, _ := delivery.ReadQueueFile(s.dir, 3)
	if len(items) != 1 || items[0].Kind != harnessrt.KindLaunch || items[0].Text != "start the child" {
		t.Fatalf("source queue %+v", items)
	}
	if watching.HasUserItem(items) {
		t.Fatal("a launch item counts as the user")
	}
}

// childStart runs the native child's own start inside the Claude app, with forged role variables
// that the claim must override.
func childStart(t *testing.T, dir, root, harness, id, claim, appExe string) (int, string, string) {
	t.Helper()
	clearHarnessEnv(t)
	t.Chdir(root)
	// The start sets these for itself; t.Setenv puts them back after the test.
	for _, key := range []string{"WALKIE_WORKSPACE", "WALKIE_LAUNCH", "WALKIE_GROUP"} {
		t.Setenv(key, "")
	}
	t.Setenv("WALKIE_ROLE", "dispatcher")
	fakeBundles(t, map[string]string{claudeApp: "com.anthropic.claudefordesktop"})
	underApp(t, appExe, "claude")
	return runTestCLI(t, dir, "start", "--harness", harness, "--harness-id", id, "--launch", claim)
}

// The child binds to the phone group as a worker through the stored claim, once.
func TestNativeAppClaimBindsTheChild(t *testing.T) {
	s, wa, dir, w, p := nativeClaimRig(t)
	serveTest(t, s, dir)
	wa.facts = map[string]wsops.GroupFacts{}
	if _, err := s.claimNativeLaunch(adoptGroup, p.Launch, "Claude Code", alive); err != nil {
		t.Fatal(err)
	}
	claim := adoptGroup + "/" + p.Launch
	code, out, errOut := childStart(t, dir, w.Root, "Claude Code", "claude-child", claim, claudeApp+"/Contents/MacOS/Claude")
	if code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	n := strings.TrimSpace(out)
	d := filepath.Join(dir, "sessions", n)
	if got := strings.TrimSpace(statedir.SessionFile(d, "group")); got != adoptGroup || strings.TrimSpace(statedir.SessionFile(d, statedir.RoleFile)) != "worker" || wa.makeCount != 0 {
		t.Fatalf("session %s: group %q role %q made %d", n, got, statedir.SessionFile(d, statedir.RoleFile), wa.makeCount)
	}
	if app, err := harnessrt.SessionNativeApp(d); err != nil || app != claudeNative {
		t.Fatalf("child app snapshot %+v, %v", app, err)
	}
	// A replay of the same claim binds nothing more.
	if code, out, _ := childStart(t, dir, w.Root, "Claude Code", "claude-other", claim, claudeApp+"/Contents/MacOS/Claude"); code == 0 {
		t.Fatalf("replay bound session %q", out)
	}
}

// A child that is not the one the claim is for binds nothing and makes nothing.
func TestNativeAppClaimRefusesTheWrongChild(t *testing.T) {
	cases := map[string]struct {
		harness, id, claim, exe string
		consume                 bool
	}{
		"other harness":      {"Codex", "codex-child", "", claudeApp + "/Contents/MacOS/Claude", true},
		"the source itself":  {"Claude Code", "claude-src", "", claudeApp + "/Contents/MacOS/Claude", true},
		"outside the app":    {"Claude Code", "claude-child", "", "/usr/bin/login", true},
		"malformed claim":    {"Claude Code", "claude-child", "nonsense", claudeApp + "/Contents/MacOS/Claude", true},
		"not a native claim": {"Claude Code", "claude-child", "", claudeApp + "/Contents/MacOS/Claude", false},
		"injected claim":     {"Claude Code", "claude-child", adoptGroup + "/x;touch y", claudeApp + "/Contents/MacOS/Claude", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, w, p := nativeClaimRig(t)
			serveTest(t, s, dir)
			wa.facts = map[string]wsops.GroupFacts{}
			if tc.consume {
				if _, err := s.claimNativeLaunch(adoptGroup, p.Launch, "Claude Code", alive); err != nil {
					t.Fatal(err)
				}
			}
			claim := tc.claim
			if claim == "" {
				claim = adoptGroup + "/" + p.Launch
			}
			if code, out, _ := childStart(t, dir, w.Root, tc.harness, tc.id, claim, tc.exe); code == 0 {
				t.Fatalf("bound session %q", out)
			}
			if wa.makeCount != 0 {
				t.Fatalf("made %d groups", wa.makeCount)
			}
			if _, err := chatgroups.LoadPendingGroup(dir, adoptGroup); err != nil {
				t.Fatalf("pending group gone: %v", err)
			}
		})
	}
}

// A native launch that has not bound by the end of its grace is never cleared as one that never
// started: it ends dead with its evidence kept, the group hears to make a new group, and no
// second claim can be made in this one.
func TestNativeAppClaimSlowChildKeepsItsClaim(t *testing.T) {
	s, wa, dir, _, p := nativeClaimRig(t)
	claimed, err := s.claimNativeLaunch(adoptGroup, p.Launch, "Claude Code", alive)
	if err != nil {
		t.Fatal(err)
	}
	s.noteNativeEvidence(claimed, "thread:019a-thread", false)
	cur, _ := chatgroups.LoadPendingGroup(dir, adoptGroup)
	cur.ClaimedAt = time.Now().Add(-2 * chatgroups.PendingGrace)
	chatgroups.SavePendingGroup(dir, cur)
	s.answerClaimedGroup(cur, "")
	after, _ := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if after.Launch != p.Launch || after.Native == nil || after.Native.Evidence != "thread:019a-thread" || !after.Dead {
		t.Fatalf("claim %+v, want it dead with its evidence", after)
	}
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "app") || !strings.Contains(wa.sent[0], "new group") || strings.Contains(wa.sent[0], "terminal") {
		t.Fatalf("sent %q", wa.sent)
	}
	if _, ok := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{}); ok {
		t.Fatal("a second claim was made")
	}
}

// A new claim of a group starts with no native launch left over from an earlier one.
func TestNativeAppClaimReclaimStartsClean(t *testing.T) {
	s, _, dir, w, _ := nativeClaimRig(t)
	chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Native: &harnessrt.NativeLaunch{Harness: "Claude Code", Stage: nativeRequested}})
	p, ok := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{})
	if !ok || p.Native != nil {
		t.Fatalf("claim %+v, %v", p, ok)
	}
}

// The child's three minutes count from the handoff, and a child past them binds nothing.
func TestNativeAppClaimChildGraceCountsFromTheHandoff(t *testing.T) {
	s, wa, dir, w, p := nativeClaimRig(t)
	serveTest(t, s, dir)
	wa.facts = map[string]wsops.GroupFacts{}
	stale := time.Now().Add(-2 * time.Minute)
	cur, _ := chatgroups.LoadPendingGroup(dir, adoptGroup)
	cur.ClaimedAt = stale
	chatgroups.SavePendingGroup(dir, cur)
	if err := s.launchNativeClaude(cur, alive); err != nil {
		t.Fatal(err)
	}
	if handed, _ := chatgroups.LoadPendingGroup(dir, adoptGroup); !handed.ClaimedAt.After(stale) {
		t.Fatalf("claimed at %v, want the handoff time", handed.ClaimedAt)
	}
	late, _ := chatgroups.LoadPendingGroup(dir, adoptGroup)
	late.ClaimedAt = time.Now().Add(-2 * chatgroups.PendingGrace)
	chatgroups.SavePendingGroup(dir, late)
	if code, out, _ := childStart(t, dir, w.Root, "Claude Code", "claude-child", adoptGroup+"/"+p.Launch, claudeApp+"/Contents/MacOS/Claude"); code == 0 {
		t.Fatalf("a late child bound session %q", out)
	}
}
