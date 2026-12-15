package resumeall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// claimNow claims session n and lets go of the lock at once, as a caller that decided
// not to launch would.
func claimNow(r *recoverRig, n int, checks RecoveryChecks) RecoveryResult {
	res, release := ClaimSessionRecovery(context.Background(), r.state, n, checks)
	release()
	return res
}

// stateChecks answers ownership from a map and terminal liveness from one value, so a test
// decides every fact recovery may not guess.
func stateChecks(owners map[int]harnessrt.OwnerLive, terminal harnessrt.OwnerLive) RecoveryChecks {
	return RecoveryChecks{
		Owner:    func(n int) harnessrt.OwnerLive { return owners[n] },
		Terminal: func(context.Context, RecoveryClaim) harnessrt.OwnerLive { return terminal },
	}
}

// claimFile reads the claim saved on session n, failing the test when there is none.
func claimFile(t *testing.T, r *recoverRig, n int) RecoveryClaim {
	t.Helper()
	claim, err := LoadRecoveryClaim(r.c.SessionDir(n))
	if err != nil {
		t.Fatalf("session #%d claim: %v", n, err)
	}
	return claim
}

func noClaimFile(t *testing.T, r *recoverRig, n int) {
	t.Helper()
	if _, err := os.Stat(RecoveryClaimPath(r.c.SessionDir(n))); !os.IsNotExist(err) {
		t.Fatalf("session #%d has a claim file (%v); want none", n, err)
	}
}

// A dead session is claimed before anything opens: the claim names its conversation and a token.
func TestRecoverStateClaimsADeadSession(t *testing.T) {
	r := newRecoverRig(t)
	r.session(t, 2, "Claude Code", recClaudeID)
	got := claimNow(r, 2, stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone}, harnessrt.OwnerUnknown))
	if got.State != RecoveryLaunchable {
		t.Fatalf("result %+v, want launchable", got)
	}
	claim := claimFile(t, r, 2)
	if claim.Session != 2 || claim.Harness != "Claude Code" || claim.HarnessID != recClaudeID || claim.Stage != RecoveryClaimed || !RecoveryToken.MatchString(claim.Token) {
		t.Fatalf("claim %+v", claim)
	}
	if got.Claim != claim {
		t.Fatalf("result claim %+v, saved %+v", got.Claim, claim)
	}
}

// A live owner needs no launch, and an owner nobody can prove gone is left alone. Neither claims.
func TestRecoverStateLeavesLiveAndUnknownOwners(t *testing.T) {
	for owner, want := range map[harnessrt.OwnerLive]RecoveryOutcome{harnessrt.OwnerAlive: RecoveryRunning, harnessrt.OwnerUnknown: RecoveryPending} {
		r := newRecoverRig(t)
		r.session(t, 2, "Claude Code", recClaudeID)
		got := claimNow(r, 2, stateChecks(map[int]harnessrt.OwnerLive{2: owner}, harnessrt.OwnerUnknown))
		if got.State != want || got.Reason == "" {
			t.Fatalf("owner %v: result %+v, want %s with a reason", owner, got, want)
		}
		noClaimFile(t, r, 2)
	}
}

// Two records name one conversation. A verified live owner wins over a lower number; with no
// live owner the lowest number wins, and only once every owner is proved gone.
func TestRecoverStateDuplicateRecords(t *testing.T) {
	t.Run("higher-numbered live owner", func(t *testing.T) {
		r := newRecoverRig(t)
		r.session(t, 2, "Claude Code", recClaudeID)
		r.session(t, 5, "Claude Code", recClaudeID)
		checks := stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone, 5: harnessrt.OwnerAlive}, harnessrt.OwnerUnknown)
		if got := claimNow(r, 2, checks); got.State != RecoveryFailed || !strings.Contains(got.Reason, "conversation already claimed by session 5") {
			t.Fatalf("session 2: %+v", got)
		}
		if got := claimNow(r, 5, checks); got.State != RecoveryRunning {
			t.Fatalf("session 5: %+v", got)
		}
		noClaimFile(t, r, 2)
		noClaimFile(t, r, 5)
	})
	t.Run("no live owner", func(t *testing.T) {
		r := newRecoverRig(t)
		r.session(t, 2, "Claude Code", recClaudeID)
		r.session(t, 5, "Claude Code", recClaudeID)
		checks := stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone, 5: harnessrt.OwnerGone}, harnessrt.OwnerUnknown)
		if got := claimNow(r, 5, checks); got.State != RecoveryFailed || !strings.Contains(got.Reason, "conversation already claimed by session 2") {
			t.Fatalf("session 5 first: %+v", got)
		}
		if got := claimNow(r, 2, checks); got.State != RecoveryLaunchable {
			t.Fatalf("session 2: %+v", got)
		}
		if got := claimNow(r, 5, checks); got.State != RecoveryFailed || !strings.Contains(got.Reason, "conversation already claimed by session 2") {
			t.Fatalf("session 5 after: %+v", got)
		}
		noClaimFile(t, r, 5)
	})
	t.Run("a duplicate owner nobody can prove gone", func(t *testing.T) {
		r := newRecoverRig(t)
		r.session(t, 2, "Claude Code", recClaudeID)
		r.session(t, 5, "Claude Code", recClaudeID)
		got := claimNow(r, 2, stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone, 5: harnessrt.OwnerUnknown}, harnessrt.OwnerUnknown))
		if got.State != RecoveryPending || !strings.Contains(got.Reason, "session 5") {
			t.Fatalf("result %+v, want pending naming session 5", got)
		}
		noClaimFile(t, r, 2)
	})
	t.Run("one Codex thread id in two homes is two conversations", func(t *testing.T) {
		r := newRecoverRig(t)
		for _, n := range []int{2, 5} {
			d := r.session(t, n, "Codex", recCodexID)
			statedir.WriteFile(filepath.Join(d, "codex-home"), filepath.Join(r.home, "home-"+string(rune('0'+n)))+"\n")
		}
		checks := stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone, 5: harnessrt.OwnerGone}, harnessrt.OwnerUnknown)
		for _, n := range []int{5, 2} {
			if got := claimNow(r, n, checks); got.State != RecoveryLaunchable {
				t.Fatalf("session %d: %+v", n, got)
			}
		}
	})
}

// Two calls that both read the owner as gone still launch once: the claim is taken under the
// conversation's lock, and the owner and claims are read again there.
func TestRecoverStateConcurrentCallsClaimOnce(t *testing.T) {
	for name, sessions := range map[string][2]int{"same session": {2, 2}, "two records": {5, 2}} {
		t.Run(name, func(t *testing.T) {
			r := newRecoverRig(t)
			r.session(t, 2, "Claude Code", recClaudeID)
			r.session(t, 5, "Claude Code", recClaudeID)
			arrived := make(chan struct{}, 2)
			release := make(chan struct{})
			checks := stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone, 5: harnessrt.OwnerGone}, harnessrt.OwnerUnknown)
			// Each claimant stops after reading ownership until its competitor got there too.
			checks.AfterRead = func() {
				arrived <- struct{}{}
				<-release
			}
			results := make([]RecoveryResult, 2)
			var wg sync.WaitGroup
			for i, n := range sessions {
				wg.Add(1)
				go func() {
					defer wg.Done()
					res, release := ClaimSessionRecovery(context.Background(), r.state, n, checks)
					defer release()
					// The winner saves the launching stage before it lets go, as a launch does.
					if res.State == RecoveryLaunchable {
						res.Claim.Stage = RecoveryLaunching
						if err := SaveRecoveryClaim(r.c.SessionDir(n), res.Claim); err != nil {
							t.Error(err)
						}
					}
					results[i] = res
				}()
			}
			<-arrived
			<-arrived
			close(release)
			wg.Wait()
			launchable := 0
			for _, res := range results {
				if res.State == RecoveryLaunchable {
					launchable++
					if res.Session != 2 {
						t.Fatalf("session %d launchable; the lowest number must win", res.Session)
					}
				}
			}
			if launchable != 1 {
				t.Fatalf("results %+v, want exactly one launchable", results)
			}
		})
	}
}

// A later call reconciles a saved claim before anything else: it never launches on a guess.
func TestRecoverStateReconcilesAPendingClaim(t *testing.T) {
	launched := RecoveryClaim{Session: 2, Harness: "Claude Code", HarnessID: recClaudeID, Token: recoverToken, Stage: RecoveryLaunched,
		Place: workspaces.TerminalPlace{Workspace: "ws_a1b2c3d4e5f6a7b8", Backend: "rex", Container: "space-1"}, Terminal: "tab-7", PID: 4242, Start: 99}
	registered := launched
	registered.Registered = true
	launching := launched
	launching.Stage = RecoveryLaunching
	launching.Terminal, launching.PID, launching.Start = "", 0, 0
	cases := []struct {
		name            string
		claim           RecoveryClaim
		owner, terminal harnessrt.OwnerLive
		want            RecoveryOutcome
		reason          string
	}{
		{"registered since", registered, harnessrt.OwnerAlive, harnessrt.OwnerAlive, RecoveryRunning, ""},
		{"terminal still open", launched, harnessrt.OwnerGone, harnessrt.OwnerAlive, RecoveryPending, "tab-7"},
		{"terminal unknown", launched, harnessrt.OwnerGone, harnessrt.OwnerUnknown, RecoveryPending, "tab-7"},
		{"terminal gone, owner unknown", launched, harnessrt.OwnerUnknown, harnessrt.OwnerGone, RecoveryPending, "tab-7"},
		{"terminal gone, owner came back", launched, harnessrt.OwnerAlive, harnessrt.OwnerGone, RecoveryRunning, ""},
		{"crash during the launch", launching, harnessrt.OwnerGone, harnessrt.OwnerGone, RecoveryPending, "space-1"},
		{"terminal gone, no owner", launched, harnessrt.OwnerGone, harnessrt.OwnerGone, RecoveryLaunchable, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverRig(t)
			d := r.session(t, 2, "Claude Code", recClaudeID)
			if err := SaveRecoveryClaim(d, tc.claim); err != nil {
				t.Fatal(err)
			}
			got := claimNow(r, 2, stateChecks(map[int]harnessrt.OwnerLive{2: tc.owner}, tc.terminal))
			if got.State != tc.want || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("result %+v, want %s naming %q", got, tc.want, tc.reason)
			}
			saved := claimFile(t, r, 2)
			switch tc.want {
			case RecoveryLaunchable:
				// The old terminal is proved gone, so its evidence goes and the claim starts over.
				if saved.Stage != RecoveryClaimed || saved.Terminal != "" || saved.PID != 0 || got.Claim != saved {
					t.Fatalf("saved %+v, result %+v", saved, got.Claim)
				}
			default:
				// Every uncertain answer keeps the claim and its evidence exactly.
				if saved != tc.claim {
					t.Fatalf("claim changed to %+v", saved)
				}
			}
		})
	}
}

// A record walkie cannot trust never authorizes a launch, and its files stay as they were.
func TestRecoverStateRefusesUntrustedRecords(t *testing.T) {
	cases := map[string]func(t *testing.T, r *recoverRig, d string){
		"corrupt claim": func(t *testing.T, r *recoverRig, d string) {
			statedir.WriteFile(RecoveryClaimPath(d), "{not json\n")
		},
		"claim of another session": func(t *testing.T, r *recoverRig, d string) {
			SaveRecoveryClaim(d, RecoveryClaim{Session: 9, Harness: "Claude Code", HarnessID: recClaudeID, Token: recoverToken, Stage: RecoveryClaimed})
		},
		"claim of another conversation": func(t *testing.T, r *recoverRig, d string) {
			SaveRecoveryClaim(d, RecoveryClaim{Session: 2, Harness: "Claude Code", HarnessID: recOmpID, Token: recoverToken, Stage: RecoveryClaimed})
		},
		"unreadable claim": func(t *testing.T, r *recoverRig, d string) {
			SaveRecoveryClaim(d, RecoveryClaim{Session: 2, Harness: "Claude Code", HarnessID: recClaudeID, Token: recoverToken, Stage: RecoveryClaimed})
			os.Chmod(RecoveryClaimPath(d), 0)
			t.Cleanup(func() { os.Chmod(RecoveryClaimPath(d), 0o600) })
		},
		"traversal id": func(t *testing.T, r *recoverRig, d string) {
			statedir.WriteFile(filepath.Join(d, "harness-id"), "../../etc\n")
		},
		"no harness walkie can resume": func(t *testing.T, r *recoverRig, d string) {
			statedir.WriteFile(filepath.Join(d, "harness"), "Agent\n")
		},
		"no session record": func(t *testing.T, r *recoverRig, d string) {
			os.RemoveAll(d)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRecoverRig(t)
			d := r.session(t, 2, "Claude Code", recClaudeID)
			change(t, r, d)
			before, beforeErr := os.ReadFile(RecoveryClaimPath(d))
			got := claimNow(r, 2, stateChecks(map[int]harnessrt.OwnerLive{2: harnessrt.OwnerGone}, harnessrt.OwnerGone))
			if got.State != RecoveryFailed || got.Reason == "" {
				t.Fatalf("result %+v, want failed with a reason", got)
			}
			after, afterErr := os.ReadFile(RecoveryClaimPath(d))
			if string(before) != string(after) || (beforeErr == nil) != (afterErr == nil) {
				t.Fatalf("claim file changed from %q to %q", before, after)
			}
		})
	}
}

// recoverRig is one saved session after a restart: its records, a fake home with the harness's
// history, and a folder of fake harness programs that is the session's recorded PATH.
type recoverRig struct {
	state, home, bin, project string
	c                         clienv.Env
}

// session saves session n as the harness left it: name, id, folder and PATH.
func (r *recoverRig) session(t *testing.T, n int, harness, id string) string {
	t.Helper()
	d := r.c.SessionDir(n)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"harness": harness, "harness-id": id, "start-dir": r.project, "path": r.bin,
		"group": "120363@g.us", workspaces.File: "ws_a1b2c3d4e5f6a7b8", statedir.RoleFile: "worker",
	} {
		if err := statedir.WriteFile(filepath.Join(d, name), data+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func newRecoverRig(t *testing.T) *recoverRig {
	t.Helper()
	r := &recoverRig{state: t.TempDir(), home: t.TempDir(), bin: t.TempDir(), project: t.TempDir()}
	t.Setenv("HOME", r.home)
	// The test may reach a terminal check. No real terminal answers in a test: the TestMain of
	// internal/app made sure of that before this test moved here.
	oldRun := terminals.RealTermRun
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		return "", errors.New("no real terminal in tests")
	}
	t.Cleanup(func() { terminals.RealTermRun = oldRun })
	r.c = clienv.Env{Dir: r.state}
	for _, program := range []string{"claude", "codex", "omp", "pi", "opencode"} {
		if err := os.WriteFile(filepath.Join(r.bin, program), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

const recoverToken = "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"

const (
	recClaudeID = "5c3281c0-1b0b-4ca0-a290-f59712f1b04b"
	recCodexID  = "01a1a655-454b-7a10-8a62-5f415b5b9fd0"
	recOmpID    = "01a1abea-cb23-728a-821f-1104f47b22fb"
)
