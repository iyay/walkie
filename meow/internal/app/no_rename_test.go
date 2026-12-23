package app

import (
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/outbound"
	"walkie/internal/wire"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

func TestDaemonHasNoRenameRequest(t *testing.T) {
	s, wa, _ := newTestServer(t)
	group := ownGroup(t, s)
	if got := s.handle(wire.Request{Cmd: "rename", To: group, Name: "x"}); got.OK {
		t.Fatalf("rename answered %+v", got)
	}
	if wa.renameCalls != 0 {
		t.Fatalf("%d renames reached WhatsApp", wa.renameCalls)
	}
}

// The group name is the session's number and its word, like #3 lucida, since the word alone
// does not show the number the user types, and the user types the number first. A session made before names existed has no name file and keeps
// Session <n>. The same name goes to a new group, a workspace group and a
// group made on the phone, so a workspace file must not change it.
func TestEveryNewGroupIsTheNameOrSessionN(t *testing.T) {
	dir := t.TempDir()
	c := newCLI(dir)
	for _, tc := range []struct{ harness, workspace, name, want string }{
		{"Claude Code", "", "", "Session 3"},
		{"OMP", "ws_1", "", "Session 3"},
		{"", "", "", "Session 3"},
		{"", "", "  \n", "Session 3"},
		{"Claude Code", "", "lucida\n", "#3 lucida"},
		{"OMP", "ws_1", "lucida\n", "#3 lucida"},
		{"Claude Code", "", "  lucida  \n", "#3 lucida"},
	} {
		d := c.SessionDir(3)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "harness"), tc.harness+"\n")
		statedir.WriteFile(filepath.Join(d, workspaces.File), tc.workspace+"\n")
		statedir.WriteFile(filepath.Join(d, "name"), tc.name)
		if got := clienv.GroupNameFor(&c.Env, 3, "some label"); got != tc.want {
			t.Fatalf("%+v: name %q", tc, got)
		}
	}
}

// A push title says which session and which repo it is about, so the lock screen tells
// sessions apart. An old recorded group name never takes its place.
func TestPushTitleIsSessionAndRepo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a repo", map[string]string{"project": "skills\n"}, "Session 2 • skills"},
		{"no project file", nil, "Session 2"},
		{"project holds only spaces", map[string]string{"project": "  \n"}, "Session 2"},
		{"the fallback name", map[string]string{"project": workspaces.FallbackProject + "\n"}, "Session 2"},
		{"an old recorded group name", map[string]string{
			"project": "skills\n", "group-name": "#2 cc • skills\n", "thinking-from": "old\n",
		}, "Session 2 • skills"},
		{"a named session with a repo", map[string]string{"name": "lucida\n", "project": "skills\n"}, "#2 lucida • skills"},
		{"a named session with no project", map[string]string{"name": "lucida\n"}, "#2 lucida"},
		{"a named session with a blank project", map[string]string{"name": "lucida\n", "project": "  \n"}, "#2 lucida"},
		{"a named session with the fallback name", map[string]string{"name": "lucida\n", "project": workspaces.FallbackProject + "\n"}, "#2 lucida"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCLI(t.TempDir())
			d := c.SessionDir(2)
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, body := range tc.files {
				statedir.WriteFile(filepath.Join(d, name), body)
			}
			if got := outbound.TitleFor(&c.Env, 2); got != tc.want {
				t.Fatalf("title %q, want %q", got, tc.want)
			}
		})
	}
}
