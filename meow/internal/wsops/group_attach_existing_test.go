package wsops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// attachState is a state folder with session 3 bound to a workspace whose community is c1.
func attachState(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Community: "c1@g.us", Announcement: "a1@g.us"}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	d := statedir.SessionDir(dir, 3)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, workspaces.File), []byte(w.ID+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir, w.ID
}

func TestFindAttachGroupTakesOnlyTheAccountsOwnGroup(t *testing.T) {
	ctx := context.Background()
	dir, wsID := attachState(t)
	mine := dirWA{subs: []string{"120363000000000711@g.us"}, facts: map[string]GroupFacts{"120363000000000711@g.us": {Name: "Build", Parent: "c1@g.us", Owner: "me@s.whatsapp.net"}}, user: "me@s.whatsapp.net"}

	n, d, jid, p, err := FindAttachGroup(ctx, mine, dir, "3", "build")
	if err != nil || n != 3 || d != statedir.SessionDir(dir, 3) || jid != "120363000000000711@g.us" || p.Group != "120363000000000711@g.us" || p.Workspace != wsID || p.Launch != "" {
		t.Fatalf("found %d %q %q %+v, %v", n, d, jid, p, err)
	}

	notMine := mine
	notMine.user = "other@s.whatsapp.net"
	for _, tc := range []struct {
		wa   whatsapp.Service
		want string
	}{
		{notMine, "is not yours"},
		{dirWA{err: errors.New("offline")}, "cannot read the community's groups"},
		{bareWA{}, "this daemon cannot read communities"},
	} {
		if n, _, _, _, err := FindAttachGroup(ctx, tc.wa, dir, "3", "build"); err == nil || n != 0 || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%T: %d, %v", tc.wa, n, err)
		}
	}
}
