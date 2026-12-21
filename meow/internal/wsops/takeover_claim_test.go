package wsops

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/statedir"
)

const tkToken = "a1b2c3d4e5f6"

var tkNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// tkClaimRig is a state folder with session #4 owned by "old-id" and one saved claim for it.
func tkClaimRig(t *testing.T) (string, TakeoverClaim) {
	t.Helper()
	state := t.TempDir()
	d := statedir.SessionDir(state, 4)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteFile(filepath.Join(d, "harness-id"), "old-id\n"); err != nil {
		t.Fatal(err)
	}
	claim := TakeoverClaim{Token: tkToken, Session: 4, HarnessID: "old-id", Harness: "Claude Code", Terminal: "tmux", Model: "opus", Effort: "high", MadeAt: tkNow}
	if err := SaveTakeoverClaim(state, claim); err != nil {
		t.Fatal(err)
	}
	return state, claim
}

func tkClaimFile(t *testing.T, state, token string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "takeover-claims", token+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTakeoverClaim(t *testing.T) {
	cases := []struct {
		name   string
		token  string
		at     time.Duration
		change func(t *testing.T, state string)
		want   string
	}{
		{name: "a good claim is used", token: tkToken},
		{name: "a claim exactly ten minutes old is still good", token: tkToken, at: 10 * time.Minute},
		{name: "a claim older than ten minutes expired", token: tkToken, at: 10*time.Minute + time.Second, want: "expired"},
		{name: "an unknown token", token: "ffffffffffff", want: "no takeover claim"},
		{name: "a token that is too short", token: "a1b2c3d4e5f", want: "12 hex"},
		{name: "a token with a path in it", token: "../../etc/passwd", want: "12 hex"},
		{name: "a token with capital letters", token: "A1B2C3D4E5F6", want: "12 hex"},
		{name: "an empty token", token: "", want: "12 hex"},
		{name: "a used claim", token: tkToken, change: func(t *testing.T, state string) {
			if _, err := UseTakeoverClaim(state, tkToken, tkNow); err != nil {
				t.Fatal(err)
			}
		}, want: "already used"},
		{name: "a session that names another harness id", token: tkToken, change: func(t *testing.T, state string) {
			statedir.WriteFile(filepath.Join(statedir.SessionDir(state, 4), "harness-id"), "someone-else\n")
		}, want: "another agent"},
		{name: "a session that lost its harness id", token: tkToken, change: func(t *testing.T, state string) {
			os.Remove(filepath.Join(statedir.SessionDir(state, 4), "harness-id"))
		}, want: "another agent"},
		{name: "a claim nobody can read", token: tkToken, change: func(t *testing.T, state string) {
			statedir.WriteFile(filepath.Join(state, "takeover-claims", tkToken+".json"), "{oops")
		}, want: "cannot read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, claim := tkClaimRig(t)
			if tc.change != nil {
				tc.change(t, state)
			}
			before := tkClaimFile(t, state, tkToken)
			// A claim is pending exactly while a start could still use it, and a look changes nothing.
			if pending := TakeoverPending(state, tc.token, tkNow.Add(tc.at)); pending != (tc.want == "") {
				t.Fatalf("pending = %v, want %v", pending, tc.want == "")
			}
			if after := tkClaimFile(t, state, tkToken); after != before {
				t.Fatalf("a look changed the claim:\nbefore %s\nafter  %s", before, after)
			}
			got, err := UseTakeoverClaim(state, tc.token, tkNow.Add(tc.at))
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want one naming %q", err, tc.want)
				}
				if after := tkClaimFile(t, state, tkToken); after != before {
					t.Fatalf("a refused claim changed:\nbefore %s\nafter  %s", before, after)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Session != claim.Session || got.HarnessID != claim.HarnessID || got.Harness != claim.Harness || got.Terminal != claim.Terminal || got.Model != claim.Model || got.Effort != claim.Effort {
				t.Fatalf("claim = %+v, want %+v", got, claim)
			}
			if after := tkClaimFile(t, state, tkToken); !strings.Contains(after, `"used":true`) {
				t.Fatalf("a good claim was not marked used: %s", after)
			}
			if _, err := UseTakeoverClaim(state, tkToken, tkNow.Add(tc.at)); err == nil || !strings.Contains(err.Error(), "already used") {
				t.Fatalf("second use error = %v, want already used", err)
			}
		})
	}
}

// Two starts that run at the same moment must not both take the claim.
func TestTakeoverClaimGoesToOneOfManyStarts(t *testing.T) {
	state, _ := tkClaimRig(t)
	const runners = 8
	errs := make([]error, runners)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = UseTakeoverClaim(state, tkToken, tkNow)
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("%d starts took the claim, want exactly 1: %v", won, errs)
	}
}

// The lock makes the claims folder, so no folder also proves that a look never waits on it.
func TestABadTokenOrALookMakesNoClaimsFolder(t *testing.T) {
	state := t.TempDir()
	if err := SaveTakeoverClaim(state, TakeoverClaim{Token: "../x", Session: 4, MadeAt: tkNow}); err == nil {
		t.Fatal("a token with a path was saved")
	}
	if _, err := UseTakeoverClaim(state, "../x", tkNow); err == nil {
		t.Fatal("a token with a path was used")
	}
	if TakeoverPending(state, tkToken, tkNow) {
		t.Fatal("a claim nobody made is pending")
	}
	if _, err := os.Stat(filepath.Join(state, "takeover-claims")); err == nil {
		t.Fatal("the claims folder was made")
	}
}
