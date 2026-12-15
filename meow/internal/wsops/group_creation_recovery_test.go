package wsops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
)

// joinedWA is a WhatsApp value that can list the account's groups. The embedded Service is
// nil, so a call to any other method would panic and show the func reached past its check.
type joinedWA struct {
	whatsapp.Service
	joined map[string]string
	err    error
}

func (f joinedWA) JoinedGroups(context.Context) (map[string]string, error) { return f.joined, f.err }

// bareWA has none of the methods the group directory funcs look for.
type bareWA struct{ whatsapp.Service }

func TestJoinedGroupsAsksOnlyAConnectionThatCanList(t *testing.T) {
	ctx := context.Background()
	got, err := JoinedGroups(ctx, joinedWA{joined: map[string]string{"g1@g.us": "one"}})
	if err != nil || got["g1@g.us"] != "one" {
		t.Fatalf("listed %v, %v", got, err)
	}
	if _, err := JoinedGroups(ctx, joinedWA{err: errors.New("offline")}); err == nil || err.Error() != "offline" {
		t.Fatalf("a failed list gave %v", err)
	}
	if got, err := JoinedGroups(ctx, bareWA{}); err == nil || got != nil || !strings.Contains(err.Error(), "cannot list groups") {
		t.Fatalf("a connection that cannot list gave %v, %v", got, err)
	}
}

func TestResolveCreationChecksTheAccountsGroups(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T) (string, *chatgroups.CreationStore, string) {
		t.Helper()
		dir := t.TempDir()
		guard := chatgroups.NewCreationStore(dir, "test-account")
		attempt, err := guard.Begin("mkgroup", "one")
		if err != nil {
			t.Fatal(err)
		}
		return dir, guard, attempt
	}

	// A group the account joined, with the name the attempt asked for, is recorded.
	dir, guard, attempt := open(t)
	set := map[string]bool{}
	resp := ResolveCreation(ctx, joinedWA{joined: map[string]string{"g1@g.us": "one"}}, dir, wire.Request{To: attempt, Name: "g1@g.us"}, guard, set, "")
	if !resp.OK || resp.ID != "g1@g.us" || !set["g1@g.us"] {
		t.Fatalf("a joined group gave %+v, set %v", resp, set)
	}

	// A group the account is not in is refused.
	dir, guard, attempt = open(t)
	resp = ResolveCreation(ctx, joinedWA{joined: map[string]string{}}, dir, wire.Request{To: attempt, Name: "g1@g.us"}, guard, map[string]bool{}, "")
	if resp.OK || !strings.Contains(resp.Error, "the account is not in g1@g.us") {
		t.Fatalf("a group the account is not in gave %+v", resp)
	}

	// A list that fails, and a connection that cannot list, record nothing.
	for _, wa := range []whatsapp.Service{joinedWA{err: errors.New("offline")}, bareWA{}} {
		dir, guard, attempt = open(t)
		set := map[string]bool{}
		resp = ResolveCreation(ctx, wa, dir, wire.Request{To: attempt, Name: "g1@g.us"}, guard, set, "")
		if resp.OK || !strings.Contains(resp.Error, "cannot check the account's groups") || len(set) != 0 {
			t.Fatalf("%T gave %+v, set %v", wa, resp, set)
		}
	}
}

func TestJoinedGroupsAnswerNamesTheMissingGroupsOfATrustedList(t *testing.T) {
	ctx := context.Background()
	dir := parkedState(t)
	r := JoinedGroupsAnswer(ctx, dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir)
	if !r.OK || r.Status != "trusted" || r.Parts["missing"] != "p1@g.us" {
		t.Fatalf("trusted: %+v", r)
	}
	for _, tc := range []struct {
		wa  whatsapp.Service
		why string
	}{
		{dirWA{joined: map[string]string{"other@g.us": "x"}}, "the joined groups list holds none of the recorded groups"},
		{dirWA{joinedErr: errors.New("offline")}, "the joined groups could not be read"},
		{bareWA{}, "the joined groups could not be read"},
	} {
		r := JoinedGroupsAnswer(ctx, tc.wa, dir)
		if !r.OK || r.Status != "untrusted" || r.Parts["reason"] != tc.why {
			t.Fatalf("%T: %+v", tc.wa, r)
		}
	}
	if ids := parkedIDs(t, dir); len(ids) != 2 {
		t.Fatalf("an answer changed the parked list: %v", ids)
	}
}
