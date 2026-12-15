package wsops

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"

	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// dirWA is a WhatsApp value that can read subgroups and group facts. err fails both calls,
// and factErr fails the facts of one group. It also lists the joined groups and names the
// account.
type dirWA struct {
	whatsapp.Service
	subs      []string
	facts     map[string]GroupFacts
	err       error
	factErr   map[string]error
	joined    map[string]string
	joinedErr error
	user, lid string
}

func (f dirWA) JoinedGroups(context.Context) (map[string]string, error) {
	return f.joined, f.joinedErr
}

func (f dirWA) Self() (string, string) { return f.user, f.lid }

func (f dirWA) SubGroups(context.Context, string) ([]string, error) { return f.subs, f.err }

func (f dirWA) GroupFacts(_ context.Context, jid string) (GroupFacts, error) {
	if f.err != nil {
		return GroupFacts{}, f.err
	}
	if err := f.factErr[jid]; err != nil {
		return GroupFacts{}, err
	}
	return f.facts[jid], nil
}

func TestFindAnnouncementTakesTheOneDefaultSubgroup(t *testing.T) {
	ctx := context.Background()
	one := dirWA{subs: []string{"a1@g.us", "w1@g.us"}, facts: map[string]GroupFacts{
		"a1@g.us": {Parent: "c1@g.us", Default: true},
		"w1@g.us": {Parent: "c1@g.us"},
	}}
	if got, err := FindAnnouncement(ctx, one, "c1@g.us"); err != nil || got != "a1@g.us" {
		t.Fatalf("one default gave %q, %v", got, err)
	}
	two := dirWA{subs: []string{"a1@g.us", "a2@g.us"}, facts: map[string]GroupFacts{
		"a1@g.us": {Parent: "c1@g.us", Default: true},
		"a2@g.us": {Parent: "c1@g.us", Default: true},
	}}
	if got, err := FindAnnouncement(ctx, two, "c1@g.us"); err == nil || got != "" || !strings.Contains(err.Error(), "refusing to pick one") {
		t.Fatalf("two defaults gave %q, %v", got, err)
	}
	if got, err := FindAnnouncement(ctx, dirWA{err: errors.New("offline")}, "c1@g.us"); err == nil || got != "" || !strings.Contains(err.Error(), "cannot list subgroups: offline") {
		t.Fatalf("a failed list gave %q, %v", got, err)
	}
	if got, err := FindAnnouncement(ctx, bareWA{}, "c1@g.us"); err == nil || got != "" || !strings.Contains(err.Error(), "cannot list subgroups") {
		t.Fatalf("a connection that cannot list gave %q, %v", got, err)
	}
}

func TestCommunityGoneCountsOnlyAMissingGroup(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		wa      whatsapp.Service
		gone    bool
		wantErr bool
	}{
		{"still there", dirWA{}, false, false},
		{"not found", dirWA{err: &whatsmeow.IQError{Code: 404}}, true, false},
		{"other failure", dirWA{err: errors.New("offline")}, false, true},
		{"cannot list", bareWA{}, false, true},
	} {
		gone, err := CommunityGone(ctx, tc.wa, "c1@g.us")
		if gone != tc.gone || (err != nil) != tc.wantErr {
			t.Fatalf("%s: gone %v, err %v", tc.name, gone, err)
		}
	}
}

func TestRecordWorkspaceGroupChecksTheParent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Community: "c1@g.us"}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	under := dirWA{facts: map[string]GroupFacts{"w1@g.us": {Parent: "c1@g.us"}, "w2@g.us": {Parent: "c2@g.us"}}}
	if err := RecordWorkspaceGroup(ctx, under, dir, w, "w1@g.us"); err != nil {
		t.Fatal(err)
	}
	if got, err := workspaces.LoadIn(dir, w.ID); err != nil || !slices.Contains(got.Groups, "w1@g.us") {
		t.Fatalf("record %+v, %v", got, err)
	}
	if err := RecordWorkspaceGroup(ctx, under, dir, w, "w2@g.us"); !errors.Is(err, ErrGroupMoved) {
		t.Fatalf("a group under another community gave %v", err)
	}
	for _, wa := range []whatsapp.Service{dirWA{err: errors.New("offline")}, bareWA{}} {
		if err := RecordWorkspaceGroup(ctx, wa, dir, w, "w3@g.us"); err == nil {
			t.Fatalf("%T recorded a group it could not check", wa)
		}
	}
	if got, _ := workspaces.LoadIn(dir, w.ID); slices.Contains(got.Groups, "w2@g.us") || slices.Contains(got.Groups, "w3@g.us") {
		t.Fatalf("an unchecked group was recorded: %v", got.Groups)
	}
}
