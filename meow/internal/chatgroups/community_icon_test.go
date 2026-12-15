package chatgroups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"

	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

func TestGrayCommunities(t *testing.T) {
	const id = "ws_a1b2c3d4e5f6a7b8"
	for _, c := range []struct {
		name, icon string
		removing   bool
		photo      error
		calls      string
		after      string
	}{
		{"a colour icon goes gray", `{"community":"c1@g.us","picture":"color"}`, false, nil, "photo c1@g.us", `{"community":"c1@g.us","picture":"gray","look":"3"}`},
		{"a gray icon is left alone", `{"community":"c1@g.us","picture":"gray"}`, false, nil, "", `{"community":"c1@g.us","picture":"gray"}`},
		{"a workspace being removed still goes gray", `{"community":"c1@g.us","picture":"color"}`, true, nil, "photo c1@g.us", `{"community":"c1@g.us","picture":"gray","look":"3"}`},
		{"a refused picture leaves the file", `{"community":"c1@g.us","picture":"color"}`, false, &whatsmeow.IQError{Code: 401}, "photo c1@g.us", `{"community":"c1@g.us","picture":"color"}`},
		{"a failed upload forgets the picture", `{"community":"c1@g.us","picture":"color"}`, false, errors.New("timeout"), "photo c1@g.us", `{"community":"c1@g.us","look":"3"}`},
		{"an icon of another community is left alone", `{"community":"c0@g.us","picture":"color"}`, false, nil, "", `{"community":"c0@g.us","picture":"color"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			w := workspaces.Workspace{ID: id, Root: dir, Name: "ws", Community: "c1@g.us", Removing: c.removing}
			if err := workspaces.SaveIn(dir, w); err != nil {
				t.Fatal(err)
			}
			path := whatsapp.CommunityIconPath(dir, id)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(c.icon), 0o600); err != nil {
				t.Fatal(err)
			}
			wa := &pinWA{photoErr: c.photo}
			GrayCommunities(context.Background(), wa, dir)
			if got := strings.Join(wa.calls, "; "); got != c.calls {
				t.Fatalf("calls %q, want %q", got, c.calls)
			}
			if c.photo == nil && len(wa.photos) == 1 {
				live, err := CommunityPicture("ws")
				if err != nil {
					t.Fatal(err)
				}
				wantDimmed(t, wa.photos[0], live)
			}
			data, _ := os.ReadFile(path)
			if string(data) != c.after {
				t.Fatalf("icon file %s, want %s", data, c.after)
			}
			if got := ReadCommunityIcon(dir, id); got.Community != "c0@g.us" && got.Community != "c1@g.us" {
				t.Fatalf("icon read back as %+v", got)
			}
		})
	}
}
