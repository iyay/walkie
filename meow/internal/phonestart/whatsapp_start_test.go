package phonestart

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"walkie/internal/parking"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// startWA answers the group facts a /start in a parked group asks for. err fails the ask.
type startWA struct {
	whatsapp.Service
	facts wsops.GroupFacts
	err   error
	asked int
}

func (f *startWA) SubGroups(context.Context, string) ([]string, error) { return nil, nil }

func (f *startWA) GroupFacts(context.Context, string) (wsops.GroupFacts, error) {
	f.asked++
	return f.facts, f.err
}

// bareStartWA is a connection that cannot read groups at all.
type bareStartWA struct{ whatsapp.Service }

// A /start in a parked group starts in the workspace of its community, or gives the line of
// the reason it cannot, or none when the words were not sure to be a start. A group no
// workspace owns still learns its community.
func TestParkedStartChoiceStartsOrRefuses(t *testing.T) {
	ctx := context.Background()
	const chat = "120363000000000811@g.us"
	sure := []string{"/start"}
	state := func(t *testing.T) string {
		dir := t.TempDir()
		if err := parking.SaveParked(dir, []workspaces.ParkedGroup{{ID: chat, Number: 1, Parked: time.Now()}}); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	dir := state(t)
	if _, _, _, refusal, ok := ParkedStartChoice(ctx, bareStartWA{}, dir, chat, sure, true); ok || refusal != ParkedStartNotAsked+"." {
		t.Fatalf("no directory: %q %v", refusal, ok)
	}
	if _, _, _, refusal, ok := ParkedStartChoice(ctx, &startWA{err: errors.New("timed out")}, dir, chat, sure, true); ok || refusal != ParkedStartNotAsked+": timed out" {
		t.Fatalf("failed ask: %q %v", refusal, ok)
	}
	if _, _, _, refusal, ok := ParkedStartChoice(ctx, &startWA{}, dir, chat, sure, true); ok || refusal != ParkedStartNoWorkspace {
		t.Fatalf("no community: %q %v", refusal, ok)
	}
	if _, _, _, refusal, ok := ParkedStartChoice(ctx, &startWA{facts: wsops.GroupFacts{Parent: "c9@g.us"}}, dir, chat, sure, true); ok || refusal != ParkedStartNoWorkspace {
		t.Fatalf("community of no workspace: %q %v", refusal, ok)
	}
	if list, _ := parking.LoadParked(dir); len(list) != 1 || list[0].Community != "c9@g.us" {
		t.Fatalf("the entry did not learn its community: %+v", list)
	}

	// A group in the community of a workspace starts there with the harness and terminal the
	// words name. Words that name no harness get the launch question, whether sure or not.
	dir = state(t)
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab80", Root: t.TempDir(), Name: "proj", Kind: "dir", Community: "c1@g.us"}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
		t.Fatal(err)
	}
	inC1 := &startWA{facts: wsops.GroupFacts{Parent: "c1@g.us"}}
	got, c, _, refusal, ok := ParkedStartChoice(ctx, inC1, dir, chat, []string{"start", "claude", "rex"}, false)
	if !ok || refusal != "" || got.ID != w.ID || c.Harness != "Claude Code" || c.Terminal != "rex" {
		t.Fatalf("a launch: %+v %+v %q %v", got, c, refusal, ok)
	}
	// A chat that is not on the parked list starts the same way and adds no entry to it.
	const notParked = "120363000000000812@g.us"
	if got, _, _, refusal, ok := ParkedStartChoice(ctx, inC1, dir, notParked, []string{"start", "claude", "rex"}, false); !ok || refusal != "" || got.ID != w.ID {
		t.Fatalf("a chat that is not parked: %+v %q %v", got, refusal, ok)
	}
	if list, _ := parking.LoadParked(dir); len(list) != 1 || list[0].ID != chat {
		t.Fatalf("the parked list changed: %+v", list)
	}
	for _, isSure := range []bool{true, false} {
		if _, _, _, refusal, ok := ParkedStartChoice(ctx, inC1, dir, chat, sure, isSure); ok || !strings.Contains(refusal, "rex") {
			t.Fatalf("no harness named, sure %v: %q %v", isSure, refusal, ok)
		}
	}

	// A claimed group, and words that are not a launch, get no answer and never ask WhatsApp.
	dir = state(t)
	if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{{ParkedGroup: workspaces.ParkedGroup{ID: chat}, Claimed: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	wa := &startWA{}
	if _, _, _, refusal, ok := ParkedStartChoice(ctx, wa, dir, chat, sure, true); ok || refusal != "" || wa.asked != 0 {
		t.Fatalf("claimed: %q %v asked %d", refusal, ok, wa.asked)
	}
	dir = state(t)
	if _, _, _, refusal, ok := ParkedStartChoice(ctx, wa, dir, chat, []string{"start", "the", "build"}, false); ok || refusal != "" || wa.asked != 0 {
		t.Fatalf("not a launch: %q %v asked %d", refusal, ok, wa.asked)
	}
}
