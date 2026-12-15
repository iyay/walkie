package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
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

func TestNoProductionCodeCallsRename(t *testing.T) {
	files := goFiles(t)
	call := regexp.MustCompile(`\.Rename\(ctx`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(meowFile(f))
		if err != nil {
			t.Fatal(err)
		}
		// The keys are paths from walkie/meow, since internal/chatgroups has a group_attach.go too.
		key := filepath.ToSlash(f)
		// A group the user made on the phone is named Session <n> as its agent binds.
		want := 0
		if key == "internal/app/group_adopt.go" {
			want = 1
		}
		// A group the user made on the phone is named Creating… as walkie takes it.
		if key == "internal/chatgroups/group_adopt.go" {
			want = 1
		}
		// attach names a phone group once, when a session moves into it.
		if key == "internal/app/group_attach.go" {
			want = 1
		}
		// /rename names the session's own group once, with a name the user picked.
		if key == "internal/app/whatsapp_rename.go" {
			want = 1
		}
		// A take names a parked group for its new session.
		if key == "internal/app/parked_groups.go" {
			want = 1
		}
		// The dress of a parked group names it as free, so the phone shows it can be taken.
		if key == "internal/app/parked_send.go" {
			want = 1
		}
		if got := len(call.FindAll(b, -1)); got != want {
			t.Fatalf("%s calls Rename %d times, want %d", f, got, want)
		}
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

func TestRemovedCommandsPrintUsage(t *testing.T) {
	for _, args := range [][]string{{"label", "1", "x"}, {"task", "1", "x"}, {"thinking", "on"}} {
		var out, errs bytes.Buffer
		c := &cmdline.CLI{Env: clienv.Env{Dir: t.TempDir()}}
		c.Out, c.Err = &out, &errs
		if code := c.Run(context.Background(), args); code != 2 {
			t.Fatalf("%q: exit %d", args, code)
		}
		if !strings.Contains(errs.String(), "usage") {
			t.Fatalf("%q: stderr %q", args, errs.String())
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
