package phonestart

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// The hooks hold back an agent only while NotJoined says yes, so every state it cannot be sure
// about must say no: a wrong yes would keep a question from the user.
func TestNotJoinedOnlyForALaunchedAgentWithNoSession(t *testing.T) {
	const group, token = "120363000000000822@g.us", "tok"
	const takeover, usedTakeover = "a1b2c3d4e5f6", "b1b2c3d4e5f6"
	// An agent opened to replace another one carries a claim's token and no launch token.
	replaces := func(role, claimToken string) map[string]string {
		return map[string]string{"WALKIE_ROLE": role, "WALKIE_LAUNCH": "", "WALKIE_GROUP": "", "WALKIE_TAKEOVER": claimToken}
	}
	started := workspaces.WorkerEntry{Launch: token, Stage: "started"}
	claim := chatgroups.PendingGroup{Group: group, Launch: token}
	for _, tc := range []struct {
		name  string
		entry workspaces.WorkerEntry
		claim chatgroups.PendingGroup // no Group saves no claim
		env   map[string]string       // over the variables of a phone launch
		// broken writes a workspace record nobody can read.
		broken bool
		want   bool
	}{
		{name: "a phone launch", entry: started, claim: claim, want: true},
		{name: "a launch with no group", entry: started, env: map[string]string{"WALKIE_GROUP": ""}, want: true},
		{name: "a session on the entry", entry: workspaces.WorkerEntry{Launch: token, Stage: "started", Session: 3}, claim: claim},
		{name: "its session was closed", entry: workspaces.WorkerEntry{Launch: token, Stage: "registered"}, claim: claim},
		{name: "an uncertain launch", entry: workspaces.WorkerEntry{Launch: token, Stage: "uncertain"}, claim: claim},
		{name: "a token not on the record", entry: workspaces.WorkerEntry{Launch: "other", Stage: "started"}, claim: claim},
		{name: "a token set by hand", entry: workspaces.WorkerEntry{Launch: "session-3", Stage: "started"}, env: map[string]string{"WALKIE_LAUNCH": "session-3", "WALKIE_GROUP": ""}},
		{name: "no launch variables", entry: started, claim: claim, env: map[string]string{"WALKIE_WORKSPACE": "", "WALKIE_ROLE": "", "WALKIE_LAUNCH": "", "WALKIE_GROUP": ""}},
		{name: "a dispatcher", entry: started, claim: claim, env: map[string]string{"WALKIE_ROLE": "dispatcher"}},
		{name: "a dead claim", entry: started, claim: chatgroups.PendingGroup{Group: group, Launch: token, Dead: true}},
		{name: "a claim of another launch", entry: started, claim: chatgroups.PendingGroup{Group: group, Launch: "other"}},
		{name: "a claim that is gone", entry: started},
		{name: "a record nobody can read", entry: started, claim: claim, broken: true},
		{name: "a pending takeover by a worker", entry: started, env: replaces("worker", takeover), want: true},
		{name: "a pending takeover by a dispatcher", entry: started, env: replaces("dispatcher", takeover), want: true},
		{name: "a takeover that is done", entry: started, env: replaces("worker", usedTakeover)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, root := t.TempDir(), t.TempDir()
			w, err := workspaces.New(root, root, "dir")
			if err != nil {
				t.Fatal(err)
			}
			w.Workers = []workspaces.WorkerEntry{tc.entry}
			if err := workspaces.SaveIn(dir, w); err != nil {
				t.Fatal(err)
			}
			if tc.broken {
				path, err := workspaces.PathIn(dir, w.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{oops"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.claim.Group != "" {
				p := tc.claim
				p.Workspace = w.ID
				if err := chatgroups.SavePendingGroup(dir, p); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(statedir.SessionDir(dir, 4), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 4), "harness-id"), "old-id\n"); err != nil {
				t.Fatal(err)
			}
			for tok, used := range map[string]bool{takeover: false, usedTakeover: true} {
				if err := wsops.SaveTakeoverClaim(dir, wsops.TakeoverClaim{Token: tok, Session: 4, HarnessID: "old-id", MadeAt: time.Now(), Used: used}); err != nil {
					t.Fatal(err)
				}
			}
			for name, value := range map[string]string{"WALKIE_WORKSPACE": w.ID, "WALKIE_ROLE": "worker", "WALKIE_LAUNCH": token, "WALKIE_GROUP": group, "WALKIE_TAKEOVER": ""} {
				if over, ok := tc.env[name]; ok {
					value = over
				}
				t.Setenv(name, value)
			}
			if got := NotJoined(&clienv.Env{Dir: dir}); got != tc.want {
				t.Fatalf("NotJoined = %v, want %v", got, tc.want)
			}
		})
	}
}
