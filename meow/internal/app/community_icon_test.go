package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/platform"
	"walkie/internal/upkeep"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// iconStep is one sweep: what session 1 is doing at that moment, and the picture the sweep
// should upload ("" for no upload).
type iconStep struct {
	after  time.Duration
	live   bool
	paused bool
	want   string
}

// setWatching gives session n a watcher that is alive (this test process) or none at all.
func setWatching(t *testing.T, dir string, n int, live bool) {
	t.Helper()
	pid := filepath.Join(dir, "sessions", strconv.Itoa(n), "watch.pid")
	if !live {
		os.Remove(pid)
		return
	}
	if err := statedir.WriteFile(pid, strconv.Itoa(os.Getpid())+"\n"); err != nil {
		t.Fatal(err)
	}
}

// photosOf counts the picture uploads the fake WhatsApp got for one chat, refused ones too.
func photosOf(wa *fakeWA, jid string) int {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	n := 0
	for _, line := range wa.calls {
		if line == "photo "+jid {
			n++
		}
	}
	return n
}

func lastPhoto(wa *fakeWA) []byte {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if len(wa.photos) == 0 {
		return nil
	}
	return wa.photos[len(wa.photos)-1]
}

// The community picture follows whether anyone listens in the workspace: colour while a
// watcher runs, gray after one quiet minute, and no upload when nothing changed.
func TestCommunityIconSweep(t *testing.T) {
	cases := []struct {
		name  string
		steps []iconStep
	}{
		{"live gets colour, then nothing twice", []iconStep{{0, true, false, "color"}, {time.Minute, true, false, ""}}},
		{"no saved file and idle starts colour", []iconStep{{0, false, false, "color"}}},
		{"idle under one minute stays colour", []iconStep{{0, true, false, "color"}, {time.Minute, false, false, ""}, {time.Minute + 59*time.Second, false, false, ""}}},
		{"idle at one minute turns gray", []iconStep{{0, true, false, "color"}, {time.Minute, false, false, ""}, {2 * time.Minute, false, false, "gray"}, {3 * time.Minute, false, false, ""}}},
		{"live again after gray turns colour", []iconStep{{0, true, false, "color"}, {time.Minute, false, false, ""}, {2 * time.Minute, false, false, "gray"}, {3 * time.Minute, true, false, "color"}}},
		{"a held pause is not live", []iconStep{{0, true, false, "color"}, {time.Minute, true, true, ""}, {2 * time.Minute, true, true, "gray"}}},
		{"idle clock starts over after live", []iconStep{{0, false, false, "color"}, {50 * time.Second, true, false, ""}, {time.Minute, false, false, ""}, {time.Minute + 59*time.Second, false, false, ""}, {2 * time.Minute, false, false, "gray"}}},
	}
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, ws := announcementRig(t)
			color, err := chatgroups.CommunityPicture(ws.Name)
			if err != nil {
				t.Fatal(err)
			}
			gray, err := chatgroups.IdleCommunityPicture(ws.Name)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(color, gray) {
				t.Fatal("the gray picture is the same as the coloured one")
			}
			paused := false
			for i, st := range tc.steps {
				setWatching(t, dir, 1, st.live)
				if st.paused && !paused {
					holdPauseLock(t, filepath.Join(dir, "sessions", "1"))
					paused = true
				}
				before := photosOf(wa, ws.Community)
				s.sweepCommunityIcons(context.Background(), start.Add(st.after))
				got := photosOf(wa, ws.Community) - before
				switch {
				case st.want == "" && got != 0:
					t.Fatalf("step %d uploaded %d pictures, want none", i, got)
				case st.want != "" && got != 1:
					t.Fatalf("step %d uploaded %d pictures, want one %s", i, got, st.want)
				case st.want == "color" && !bytes.Equal(lastPhoto(wa), color):
					t.Fatalf("step %d did not upload the coloured picture", i)
				case st.want == "gray" && !bytes.Equal(lastPhoto(wa), gray):
					t.Fatalf("step %d did not upload the gray picture", i)
				}
			}
		})
	}

	// A record written under an older look says nothing about what the phone shows now: the
	// community is repainted once, live or idle, and then left alone.
	for _, tc := range []struct {
		name, record string
		live         bool
		want         string
	}{
		{"an old colour record repaints a live community", `{"community":"%s","picture":"color"}`, true, "color"},
		{"an old gray record repaints an idle community", `{"community":"%s","picture":"gray","idle_since":1}`, false, "gray"},
		{"a record of another look repaints too", `{"community":"%s","picture":"color","look":"2"}`, true, "color"},
		// walkie daemon off writes gray with no idle clock. It must not show live for a minute.
		{"an old gray record with no idle clock stays dimmed", `{"community":"%s","picture":"gray"}`, false, "gray"},
		{"an old gray record turns live when someone listens", `{"community":"%s","picture":"gray"}`, true, "color"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, ws := announcementRig(t)
			path := whatsapp.CommunityIconPath(dir, ws.ID)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(fmt.Sprintf(tc.record, ws.Community)), 0o600); err != nil {
				t.Fatal(err)
			}
			want, err := chatgroups.CommunityPicture(ws.Name)
			if tc.want == "gray" {
				want, err = chatgroups.IdleCommunityPicture(ws.Name)
			}
			if err != nil {
				t.Fatal(err)
			}
			setWatching(t, dir, 1, tc.live)
			s.sweepCommunityIcons(context.Background(), start)
			if got := photosOf(wa, ws.Community); got != 1 || !bytes.Equal(lastPhoto(wa), want) {
				t.Fatalf("the first sweep uploaded %d pictures, want one %s", got, tc.want)
			}
			s.sweepCommunityIcons(context.Background(), start.Add(time.Minute))
			if got := photosOf(wa, ws.Community); got != 1 {
				t.Fatalf("the second sweep uploaded again: %d pictures", got)
			}
		})
	}
}

// A refused picture leaves the saved state alone, so the next sweep tries again.
func TestCommunityIconSweepRetriesAFailedUpload(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	setWatching(t, dir, 1, true)
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	wa.photoErr = true
	s.sweepCommunityIcons(context.Background(), now)
	wa.photoErr = false
	s.sweepCommunityIcons(context.Background(), now.Add(time.Minute))
	if got := photosOf(wa, ws.Community); got != 2 {
		t.Fatalf("want a retry after the refusal, got %d uploads", got)
	}
	s.sweepCommunityIcons(context.Background(), now.Add(2*time.Minute))
	if got := photosOf(wa, ws.Community); got != 2 {
		t.Fatalf("a saved picture was uploaded again: %d uploads", got)
	}
	// A gray upload that fails may still land on the phone. When the watcher comes back, the
	// colour must go out again, or the community stays gray while someone listens.
	setWatching(t, dir, 1, false)
	s.sweepCommunityIcons(context.Background(), now.Add(2*time.Minute))
	wa.photoErr = true
	s.sweepCommunityIcons(context.Background(), now.Add(2*time.Minute+communityIdleFor))
	wa.photoErr = false
	setWatching(t, dir, 1, true)
	s.sweepCommunityIcons(context.Background(), now.Add(3*time.Minute+communityIdleFor))
	if got := photosOf(wa, ws.Community); got != 4 {
		t.Fatalf("want the failed gray and then the colour again, got %d uploads", got)
	}
}

// A workspace with no community, or one being removed, has no icon to keep up.
func TestCommunityIconSweepSkipsNoCommunityAndRemoving(t *testing.T) {
	for _, change := range map[string]func(*workspaces.Workspace){
		"no community": func(w *workspaces.Workspace) { w.Community = "" },
		"removing":     func(w *workspaces.Workspace) { w.Removing = true },
	} {
		s, wa, dir, ws := announcementRig(t)
		setWatching(t, dir, 1, true)
		if _, err := workspaces.Update(dir, ws.ID, change); err != nil {
			t.Fatal(err)
		}
		s.sweepCommunityIcons(context.Background(), time.Now())
		wa.mu.Lock()
		for _, line := range wa.calls {
			if strings.HasPrefix(line, "photo ") {
				t.Errorf("uploaded %q", line)
			}
		}
		wa.mu.Unlock()
	}
}

// quitDaemon sends a real quit request, the one `walkie daemon off` sends, and waits for serve
// to end.
func quitDaemon(t *testing.T, s *server, dir string) {
	t.Helper()
	ln, err := platform.ListenSocket(filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.serve(ln) }()
	if resp, err := newCLI(dir).Ask(wire.Request{Cmd: "quit"}); err != nil || !resp.OK {
		t.Fatalf("quit: %+v %v", resp, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// `walkie daemon off` leaves no community looking live, since nobody can listen any more.
func TestQuitGraysLiveCommunities(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		s, wa, dir, ws := announcementRig(t)
		// The worker group is gray already, so the only quit upload here is the community's.
		if err := chatgroups.SaveSessionIcon(filepath.Join(dir, "sessions", "1"), chatgroups.SessionIcon{Group: "120363000000000002@g.us", Picture: "gray"}); err != nil {
			t.Fatal(err)
		}
		setWatching(t, dir, 1, true)
		s.sweepCommunityIcons(context.Background(), time.Now())
		wa.photoErr = refuse
		quitDaemon(t, s, dir)
		s.grayCommunitiesOnQuit()
		gray, _ := chatgroups.IdleCommunityPicture(ws.Name)
		saved := chatgroups.ReadCommunityIcon(dir, ws.ID).Picture
		switch {
		case !refuse && (!bytes.Equal(lastPhoto(wa), gray) || saved != "gray"):
			t.Fatalf("quit left the community as %q", saved)
		// A failed gray may still land on the phone, so the record no longer names a picture.
		case refuse && (photosOf(wa, ws.Community) != 2 || saved != ""):
			t.Fatalf("a failed gray upload: %d uploads, saved %q", photosOf(wa, ws.Community), saved)
		}
		if refuse {
			wa.photoErr = false
			s.sweepCommunityIcons(context.Background(), time.Now())
			if got := photosOf(wa, ws.Community); got != 3 {
				t.Fatalf("the next live sweep uploaded %d pictures in all, want the colour again", got)
			}
		}
	}
}

// Only the quit request grays the icons. A stop signal, as a restart sends, leaves them be.
func TestStopWithoutQuitKeepsCommunityColour(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	setWatching(t, dir, 1, true)
	s.sweepCommunityIcons(context.Background(), time.Now())
	s.closeIntake()
	s.grayCommunitiesOnQuit()
	if got := photosOf(wa, ws.Community); got != 1 {
		t.Fatalf("want only the first colour upload, got %d", got)
	}
}

// The gray upload on quit must end before `walkie daemon off` stops waiting for the exit.
func TestCommunityGrayFitsTheQuitWait(t *testing.T) {
	if exitBudget+communityGrayOnQuit >= upkeep.DaemonQuitWait {
		t.Fatalf("exit budget %s plus gray time %s reach the quit wait %s", exitBudget, communityGrayOnQuit, upkeep.DaemonQuitWait)
	}
}

// The daemon sweeps once as it starts, so a fresh daemon fixes the icons at once, and the
// loop ends with the daemon.
func TestRunCommunityIconsSweepsAtStartAndStops(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	setWatching(t, dir, 1, true)
	s.closeIntake()
	s.runCommunityIcons()
	if got := photosOf(wa, ws.Community); got != 1 {
		t.Fatalf("want one sweep before the stop, got %d uploads", got)
	}
}

// Before WhatsApp is connected an upload can only fail, so the sweep waits and saves nothing.
func TestCommunityIconSweepWaitsForWhatsApp(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	setWatching(t, dir, 1, true)
	wa.offline = true
	s.sweepCommunityIcons(context.Background(), time.Now())
	if got := photosOf(wa, ws.Community); got != 0 {
		t.Fatalf("swept while offline: %d uploads", got)
	}
	if ic := chatgroups.ReadCommunityIcon(dir, ws.ID); ic != (chatgroups.CommunityIcon{}) {
		t.Fatalf("saved %+v while offline", ic)
	}
}

// A community already gray stays gray while nobody listens, also right after the daemon was
// turned off and on, so it never looks live for a minute with nobody there.
func TestGrayCommunityStaysGrayWhileIdle(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	if err := chatgroups.SaveCommunityIcon(dir, ws.ID, chatgroups.CommunityIcon{Picture: "gray", Community: ws.Community}); err != nil {
		t.Fatal(err)
	}
	s.sweepCommunityIcons(context.Background(), time.Now())
	if got := photosOf(wa, ws.Community); got != 0 {
		t.Fatalf("an idle gray community was uploaded again: %d", got)
	}
	setWatching(t, dir, 1, true)
	s.sweepCommunityIcons(context.Background(), time.Now())
	color, _ := chatgroups.CommunityPicture(ws.Name)
	if !bytes.Equal(lastPhoto(wa), color) {
		t.Fatal("a watcher did not bring the colour back")
	}
}

// A record holds for one community only. After the workspace gets a new community, as
// replaceCommunity does, an old record must not keep the new one coloured or skip it.
func TestCommunityIconRecordFollowsCommunity(t *testing.T) {
	const other = "120363000000000009@g.us"
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		saved chatgroups.CommunityIcon
		// wantFirst is the upload of the first idle sweep, wantLater the one a minute on.
		wantFirst, wantLater string
	}{
		{"other community saved gray", chatgroups.CommunityIcon{Picture: "gray", Community: other}, "color", "gray"},
		{"other community saved colour", chatgroups.CommunityIcon{Picture: "color", Community: other}, "color", "gray"},
		{"no community saved", chatgroups.CommunityIcon{Picture: "gray"}, "color", "gray"},
		{"same community saved gray", chatgroups.CommunityIcon{Picture: "gray", Community: "120363000000000001@g.us"}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, ws := announcementRig(t)
			if err := chatgroups.SaveCommunityIcon(dir, ws.ID, tc.saved); err != nil {
				t.Fatal(err)
			}
			color, _ := chatgroups.CommunityPicture(ws.Name)
			gray, _ := chatgroups.IdleCommunityPicture(ws.Name)
			for i, step := range []struct {
				at   time.Duration
				want string
			}{{0, tc.wantFirst}, {time.Minute, tc.wantLater}} {
				before := photosOf(wa, ws.Community)
				s.sweepCommunityIcons(context.Background(), start.Add(step.at))
				got := photosOf(wa, ws.Community) - before
				switch {
				case step.want == "" && got != 0:
					t.Fatalf("sweep %d uploaded %d, want none", i, got)
				case step.want == "color" && (got != 1 || !bytes.Equal(lastPhoto(wa), color)):
					t.Fatalf("sweep %d: %d uploads, want the coloured picture", i, got)
				case step.want == "gray" && (got != 1 || !bytes.Equal(lastPhoto(wa), gray)):
					t.Fatalf("sweep %d: %d uploads, want the gray picture", i, got)
				}
			}
			if got := chatgroups.ReadCommunityIcon(dir, ws.ID).Community; got != ws.Community {
				t.Fatalf("record saved for %q, want %q", got, ws.Community)
			}
		})
	}
}

// The quit gray only touches a community its record was written for.
func TestQuitGrayNeedsTheSameCommunity(t *testing.T) {
	for _, saved := range []string{"120363000000000009@g.us", "120363000000000001@g.us"} {
		s, wa, dir, ws := announcementRig(t)
		if err := chatgroups.SaveCommunityIcon(dir, ws.ID, chatgroups.CommunityIcon{Picture: "color", Community: saved}); err != nil {
			t.Fatal(err)
		}
		quitDaemon(t, s, dir)
		s.grayCommunitiesOnQuit()
		want := 0
		if saved == ws.Community {
			want = 1
		}
		if got := photosOf(wa, ws.Community); got != want {
			t.Fatalf("record for %s: %d gray uploads, want %d", saved, got, want)
		}
	}
}

// A community the user deleted on the phone refuses every upload. The sweep must not send
// the same picture to it again each minute, but it still tries when something changes.
func TestCommunityIconSweepStopsAfterARefusal(t *testing.T) {
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, code := range []int{401, 403, 404} {
		t.Run("code "+strconv.Itoa(code)+" is not sent twice", func(t *testing.T) {
			s, wa, dir, ws := announcementRig(t)
			setWatching(t, dir, 1, true)
			wa.photoIQ = code
			s.sweepCommunityIcons(context.Background(), start)
			s.sweepCommunityIcons(context.Background(), start.Add(time.Minute))
			if got := photosOf(wa, ws.Community); got != 1 {
				t.Fatalf("%d uploads to a refusing community, want 1", got)
			}
			if got := chatgroups.ReadCommunityIcon(dir, ws.ID).Refused; got != "color" {
				t.Fatalf("refused mark %q, want color", got)
			}
		})
	}
	t.Run("a new wanted picture is tried and a success clears the mark", func(t *testing.T) {
		s, wa, dir, ws := announcementRig(t)
		setWatching(t, dir, 1, true)
		wa.photoIQ = 401
		s.sweepCommunityIcons(context.Background(), start)
		wa.photoIQ = 0
		setWatching(t, dir, 1, false)
		s.sweepCommunityIcons(context.Background(), start.Add(time.Minute))
		s.sweepCommunityIcons(context.Background(), start.Add(time.Minute+communityIdleFor))
		if got := photosOf(wa, ws.Community); got != 2 {
			t.Fatalf("%d uploads, want the refused colour and then the gray", got)
		}
		if got := chatgroups.ReadCommunityIcon(dir, ws.ID); got.Refused != "" || got.Picture != "gray" {
			t.Fatalf("after a good upload the record is %+v, want gray with no refused mark", got)
		}
	})
	t.Run("a new community id is tried", func(t *testing.T) {
		s, wa, dir, ws := announcementRig(t)
		setWatching(t, dir, 1, true)
		wa.photoIQ = 401
		s.sweepCommunityIcons(context.Background(), start)
		const fresh = "120363000000000007@g.us"
		if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) { cur.Community = fresh }); err != nil {
			t.Fatal(err)
		}
		s.sweepCommunityIcons(context.Background(), start.Add(time.Minute))
		if got := photosOf(wa, fresh); got != 1 {
			t.Fatalf("%d uploads to the new community, want 1", got)
		}
	})
	t.Run("daemon off still grays a colour community with a refused mark", func(t *testing.T) {
		s, wa, dir, ws := announcementRig(t)
		if err := chatgroups.SaveCommunityIcon(dir, ws.ID, chatgroups.CommunityIcon{Community: ws.Community, Picture: "color", Refused: "gray"}); err != nil {
			t.Fatal(err)
		}
		quitDaemon(t, s, dir)
		s.grayCommunitiesOnQuit()
		if got := photosOf(wa, ws.Community); got != 1 {
			t.Fatalf("%d gray uploads on quit, want 1", got)
		}
	})
}
