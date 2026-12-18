package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

func gap(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

// TestWorkspaceIcons keeps the bundled icons on the harnesses this release names: a JPEG the
// phone can show, chosen by the recorded harness and never by a fallback.
func TestWorkspaceIcons(t *testing.T) {
	t.Run("every harness has a 640 pixel JPEG icon: a light shape on a dark palette colour", func(t *testing.T) {
		const group = "120363000000000555@g.us"
		want := harnessrt.IconPalette[harnessrt.HarnessColourIndex(group, 3)]
		// A dark colour keeps the light shape easy to see on a dark phone.
		if want.R > 0x80 || want.G > 0x80 || want.B > 0x80 {
			t.Fatalf("palette colour %v is not dark", want)
		}
		for _, name := range []string{"Claude Code", "Codex", "pi", "OMP", "OpenCode"} {
			data, ok := harnessrt.HarnessIcon(name, group, 3)
			if !ok {
				t.Fatalf("%s has no icon", name)
			}
			// Another group on the same colour shares the picture: it is made once for the run.
			again, _ := harnessrt.HarnessIcon(name, "other@g.us", 3)
			if len(again) == 0 || &data[0] != &again[0] {
				t.Fatalf("%s icon was made again for the same colour", name)
			}
			img, format, err := image.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("%s icon: %v", name, err)
			}
			// WhatsApp shows a JPEG and answers 406 to a small one, so 96 pixels never got through.
			if b := img.Bounds(); format != "jpeg" || b.Dx() != 640 || b.Dy() != 640 {
				t.Fatalf("%s icon is %s %dx%d", name, format, b.Dx(), b.Dy())
			}
			// The corner is background, so it shows the colour picked for this session. JPEG moves
			// each channel a little, so the check allows a small gap.
			r, g, b, _ := img.At(2, 2).RGBA()
			if gap(int(r>>8), int(want.R)) > 6 || gap(int(g>>8), int(want.G)) > 6 || gap(int(b>>8), int(want.B)) > 6 {
				t.Fatalf("%s corner is %d,%d,%d, want %v", name, r>>8, g>>8, b>>8, want)
			}
			// The shape is light gray glass. A bright pixel with a strong colour would be the
			// logo's own paint, like the orange of the old Claude Code mark.
			// Every 4th pixel is enough to see the shape and any paint, and a full scan of all
			// five icons ran over the 2 s test limit on a busy CI runner.
			light := false
			for y := 0; y < 640; y += 4 {
				for x := 0; x < 640; x += 4 {
					r, g, b, _ := img.At(x, y).RGBA()
					lo, hi := min(int(r>>8), int(g>>8), int(b>>8)), max(int(r>>8), int(g>>8), int(b>>8))
					if lo > 200 && hi-lo < 25 {
						light = true
					}
					if hi > 170 && hi-lo > 70 {
						t.Fatalf("%s has its own colour at %d,%d: %d,%d,%d", name, x, y, r>>8, g>>8, b>>8)
					}
				}
			}
			if !light {
				t.Fatalf("%s has no light gray shape", name)
			}
		}
		if harnessrt.HarnessIconVersion != "3" {
			t.Fatalf("icon version %q: groups with the old look would keep it", harnessrt.HarnessIconVersion)
		}
	})

	t.Run("sessions next to each other never share a colour", func(t *testing.T) {
		const group = "120363000000000555@g.us"
		seen := map[int]bool{}
		for n := 1; n <= 8; n++ {
			k := harnessrt.HarnessColourIndex(group, n)
			if k < 0 || k >= len(harnessrt.IconPalette) || seen[k] {
				t.Fatalf("session %d picked %d, seen %v", n, k, seen)
			}
			seen[k] = true
		}
		if harnessrt.HarnessColourIndex(group, 9) != harnessrt.HarnessColourIndex(group, 1) {
			t.Fatal("session 9 did not wrap to the colour of session 1")
		}
		a, _ := harnessrt.HarnessIcon("pi", group, 4)
		b, _ := harnessrt.HarnessIcon("pi", group, 4)
		if !bytes.Equal(a, b) {
			t.Fatal("one session got two different icons")
		}
	})

	t.Run("a group with no session number still gets one steady palette colour", func(t *testing.T) {
		for i := 0; i < 64; i++ {
			group := fmt.Sprintf("120363%012d@g.us", i)
			k := harnessrt.HarnessColourIndex(group, 0)
			if k < 0 || k >= len(harnessrt.IconPalette) || harnessrt.HarnessColourIndex(group, 0) != k {
				t.Fatalf("group %s picked %d", group, k)
			}
		}
	})

	t.Run("a harness with no bundled icon gets none", func(t *testing.T) {
		for _, name := range []string{"Agent", "nope", ""} {
			if _, ok := harnessrt.HarnessIcon(name, "120363000000000555@g.us", 1); ok {
				t.Fatalf("%q got an icon from another harness", name)
			}
		}
	})

	t.Run("a harness with no icon shows the W on black", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		g := "120363000000000555@g.us"
		for _, name := range []string{"Agent", ""} {
			r := chatgroups.GroupPhoto(context.Background(), s.wa, s.dir, wire.Request{To: g, Parts: map[string]string{"harness": name}}, map[string]bool{g: true})
			if !r.OK || !bytes.Equal(wa.photos[len(wa.photos)-1], chatgroups.MakingPicture()) {
				t.Fatalf("%q: %+v", name, r)
			}
		}
		if r := chatgroups.GroupPhoto(context.Background(), s.wa, s.dir, wire.Request{To: g, Parts: map[string]string{"harness": "Agent"}}, map[string]bool{}); r.OK {
			t.Fatalf("a group walkie did not make took a picture")
		}
	})

	t.Run("a start asks for the icon of its recorded harness", func(t *testing.T) {
		d := &plainDaemon{status: daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}}
		dir := servePlain(t, d)
		clearHarnessEnv(t)
		t.Setenv("WALKIE_HARNESS", "Codex")
		code, out, errOut := runTestCLI(t, dir, "start", "work")
		if code != 0 {
			t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
		}
		if len(d.photos) != 1 || d.photos[0].harness != "Codex" || d.photos[0].group != "120363000000000001@g.us" {
			t.Fatalf("icon requests %+v", d.photos)
		}
	})

	t.Run("a group that refuses its icon keeps the session", func(t *testing.T) {
		d := &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
			switch r.Cmd {
			case "status":
				return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
			case "groupphoto":
				return daemonapi.Fail("the group kept its icon: whatsapp said no")
			}
			return daemonapi.Response{OK: true, ID: "120363000000000001@g.us"}
		}}
		dir := servePlain(t, d)
		clearHarnessEnv(t)
		t.Setenv("WALKIE_HARNESS", "Codex")
		code, _, errOut := runTestCLI(t, dir, "start", "work")
		if code != 0 {
			t.Fatalf("a refused icon failed the start: %q", errOut)
		}
		if !strings.Contains(errOut, "no group icon") {
			t.Fatalf("the refusal was silent: %q", errOut)
		}
	})

	t.Run("a harness change moves the dispatcher icon", func(t *testing.T) {
		d := &plainDaemon{}
		dir := servePlain(t, d)
		sess := filepath.Join(dir, "sessions", "1")
		if err := os.MkdirAll(sess, 0700); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(sess, "group"), "120363000000000007@g.us\n"); err != nil {
			t.Fatal(err)
		}
		var errOut strings.Builder
		wsops.UpdateDispatcherIcon(&clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut}, workspaces.Workspace{DispatcherSession: 1}, "Claude Code")
		if len(d.photos) != 1 || d.photos[0].harness != "Claude Code" || d.photos[0].group != "120363000000000007@g.us" {
			t.Fatalf("icon requests %+v", d.photos)
		}
		if errOut.Len() != 0 {
			t.Fatalf("a good icon warned: %q", errOut.String())
		}
	})

	t.Run("a refused dispatcher icon only warns", func(t *testing.T) {
		d := &plainDaemon{answer: func(r wire.Request) daemonapi.Response { return daemonapi.Fail("the group kept its icon: no") }}
		dir := servePlain(t, d)
		sess := filepath.Join(dir, "sessions", "1")
		if err := os.MkdirAll(sess, 0700); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(sess, "group"), "120363000000000007@g.us\n"); err != nil {
			t.Fatal(err)
		}
		var errOut strings.Builder
		wsops.UpdateDispatcherIcon(&clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut}, workspaces.Workspace{DispatcherSession: 1}, "Claude Code")
		if !strings.Contains(errOut.String(), "no group icon") {
			t.Fatalf("the refusal was silent: %q", errOut.String())
		}
	})

	t.Run("the daemon sets the bundled icon of one harness", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		// A group walkie owns is one it recorded, so the daemon's set holds it.
		if err := statedir.WriteFile(filepath.Join(dir, "groups"), "120363000000000001@g.us\n"); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "groupphoto", To: "120363000000000001@g.us", Parts: map[string]string{"harness": "pi"}})
		if !r.OK {
			t.Fatalf("groupphoto: %+v", r)
		}
		want, _ := harnessrt.HarnessIcon("pi", "120363000000000001@g.us", 0)
		if len(wa.photos) != 1 || !bytes.Equal(wa.photos[0], want) {
			t.Fatalf("the daemon sent %d icons", len(wa.photos))
		}
	})

	t.Run("a group walkie did not make is refused", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		r := s.handle(wire.Request{Cmd: "groupphoto", To: "120363000000000099@g.us", Parts: map[string]string{"harness": "pi"}})
		if r.OK || len(wa.photos) != 0 {
			t.Fatalf("a foreign group took an icon: %+v photos %d", r, len(wa.photos))
		}
	})

	t.Run("a group walkie did not make gets no picture", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		r := s.handle(wire.Request{Cmd: "groupphoto", To: "120363000000000001@g.us", Parts: map[string]string{"harness": "nope"}})
		if r.OK || len(wa.photos) != 0 {
			t.Fatalf("foreign group: %+v photos %d", r, len(wa.photos))
		}
	})
}

// A group made before the new icons gets them once, on its next resume. The daemon notes the
// icon version after each set, so later resumes leave the group alone.
func TestResumeSetsAnOlderIconOnce(t *testing.T) {
	photos := func(r *harnessRig) int {
		r.wa.mu.Lock()
		defer r.wa.mu.Unlock()
		return len(r.wa.photos)
	}
	mark := func(r *harnessRig) string {
		return strings.TrimSpace(statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "icon"))
	}

	t.Run("a start notes the icon version", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		if got := mark(r); got != harnessrt.HarnessIconVersion {
			t.Fatalf("icon mark %q after start, want %q", got, harnessrt.HarnessIconVersion)
		}
		before := photos(r)
		r.as(t, "resume", "1")
		if photos(r) != before {
			t.Fatal("a resume set an icon that was already new")
		}
	})

	for _, old := range []string{"", "1"} {
		t.Run(fmt.Sprintf("mark %q is set again once", old), func(t *testing.T) {
			r := newHarnessRig(t, "OMP")
			path := filepath.Join(r.dir, "sessions", "1", "icon")
			if old == "" {
				os.Remove(path)
			} else if err := statedir.WriteFile(path, old+"\n"); err != nil {
				t.Fatal(err)
			}
			before := photos(r)
			if code, out, errOut := r.as(t, "resume", "1"); code != 0 {
				t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
			}
			if photos(r) != before+1 || mark(r) != harnessrt.HarnessIconVersion {
				t.Fatalf("photos %d then %d, mark %q", before, photos(r), mark(r))
			}
			r.as(t, "resume", "1")
			if photos(r) != before+1 {
				t.Fatal("a second resume set the icon again")
			}
		})
	}

	// A dispatcher's group file holds the Announcement. walkie never made that chat, so the
	// daemon refuses an icon there; resume must not ask for one on every run.
	t.Run("a dispatcher resume asks for no icon", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		d := filepath.Join(r.dir, "sessions", "1")
		os.Remove(filepath.Join(d, "icon"))
		if err := statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n"); err != nil {
			t.Fatal(err)
		}
		before := photos(r)
		_, _, errOut := r.as(t, "resume", "1")
		if photos(r) != before || strings.Contains(errOut, "no group icon") {
			t.Fatalf("a dispatcher resume asked for an icon: photos %d then %d, err %q", before, photos(r), errOut)
		}
	})

	t.Run("a refused icon keeps the old mark and the resume", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		os.Remove(filepath.Join(r.dir, "sessions", "1", "icon"))
		r.wa.photoErr = true
		code, out, errOut := r.as(t, "resume", "1")
		if code != 0 || !strings.Contains(errOut, "no group icon") {
			t.Fatalf("resume: exit %d (%q %q), want a warning only", code, out, errOut)
		}
		if got := mark(r); got != "" {
			t.Fatalf("a refused icon wrote mark %q", got)
		}
	})
}
