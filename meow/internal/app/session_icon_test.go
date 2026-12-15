package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// The worker group of announcementRig. Session 1 owns it.
const iconWorkerGroup = "120363000000000002@g.us"

// sessionIconRig is announcementRig with a harness on session 1, so its group has a logo. The
// session also notes the current icon, as a start that set the icon does.
func sessionIconRig(t *testing.T, harness string) (*server, *fakeWA, string) {
	t.Helper()
	s, wa, dir, _ := announcementRig(t)
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "icon"), harnessrt.HarnessIconVersion+"\n"); err != nil {
		t.Fatal(err)
	}
	if harness != "" {
		if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness"), harness+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return s, wa, dir
}

// A session group shows its harness icon while a watcher runs and the same icon in gray after
// one quiet minute. A fresh record counts as colour, since the start already set that icon.
func TestSessionIconSweep(t *testing.T) {
	cases := []struct {
		name  string
		steps []iconStep
	}{
		{"live with no record uploads nothing", []iconStep{{0, true, false, ""}, {time.Minute, true, false, ""}}},
		{"idle under one minute stays colour", []iconStep{{0, false, false, ""}, {59 * time.Second, false, false, ""}}},
		{"idle at one minute turns gray once", []iconStep{{0, false, false, ""}, {time.Minute, false, false, "gray"}, {2 * time.Minute, false, false, ""}}},
		{"live again after gray turns colour", []iconStep{{0, false, false, ""}, {time.Minute, false, false, "gray"}, {2 * time.Minute, true, false, "color"}, {3 * time.Minute, true, false, ""}}},
		{"a held pause is not live", []iconStep{{0, true, false, ""}, {time.Minute, true, true, ""}, {2 * time.Minute, true, true, "gray"}}},
		{"a short gap starts the clock over", []iconStep{{0, false, false, ""}, {50 * time.Second, true, false, ""}, {time.Minute, false, false, ""}, {time.Minute + 59*time.Second, false, false, ""}, {2 * time.Minute, false, false, "gray"}}},
	}
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, harness := range []string{"Claude Code", "Some Agent"} {
		for _, tc := range cases {
			t.Run(harness+": "+tc.name, func(t *testing.T) {
				s, wa, dir := sessionIconRig(t, harness)
				color, gray := sessionPictures(t, harness, iconWorkerGroup)
				paused := false
				for i, st := range tc.steps {
					setWatching(t, dir, 1, st.live)
					if st.paused && !paused {
						holdPauseLock(t, filepath.Join(dir, "sessions", "1"))
						paused = true
					}
					before := photosOf(wa, iconWorkerGroup)
					s.sweepSessionIcons(context.Background(), start.Add(st.after))
					got := photosOf(wa, iconWorkerGroup) - before
					switch {
					case st.want == "" && got != 0:
						t.Fatalf("step %d uploaded %d pictures, want none", i, got)
					case st.want != "" && got != 1:
						t.Fatalf("step %d uploaded %d pictures, want one %s", i, got, st.want)
					case st.want == "color" && !bytes.Equal(lastPhoto(wa), color):
						t.Fatalf("step %d did not upload the coloured icon", i)
					case st.want == "gray" && !bytes.Equal(lastPhoto(wa), gray):
						t.Fatalf("step %d did not upload the gray icon", i)
					}
				}
			})
		}
	}

	// A record written under an older look says nothing about what the phone shows now: the
	// group is repainted once, live or idle, and then left alone.
	for _, tc := range []struct {
		name, record string
		live         bool
		want         string
	}{
		{"an old colour record repaints a live group", `{"group":"` + iconWorkerGroup + `","picture":"color"}`, true, "color"},
		{"an old gray record repaints an idle group", `{"group":"` + iconWorkerGroup + `","picture":"gray","idle_since":1}`, false, "gray"},
		{"a record of another look repaints too", `{"group":"` + iconWorkerGroup + `","look":"2"}`, true, "color"},
		// walkie daemon off writes gray with no idle clock. It must not show live for a minute.
		{"an old gray record with no idle clock stays dimmed", `{"group":"` + iconWorkerGroup + `","picture":"gray"}`, false, "gray"},
		{"an old gray record turns live when someone listens", `{"group":"` + iconWorkerGroup + `","picture":"gray"}`, true, "color"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := sessionIconRig(t, "Claude Code")
			if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group-icon.json"), tc.record); err != nil {
				t.Fatal(err)
			}
			color, gray := sessionPictures(t, "Claude Code", iconWorkerGroup)
			want := color
			if tc.want == "gray" {
				want = gray
			}
			setWatching(t, dir, 1, tc.live)
			s.sweepSessionIcons(context.Background(), start)
			if got := photosOf(wa, iconWorkerGroup); got != 1 || !bytes.Equal(lastPhoto(wa), want) {
				t.Fatalf("the first sweep uploaded %d pictures, want one %s", got, tc.want)
			}
			s.sweepSessionIcons(context.Background(), start.Add(time.Minute))
			if got := photosOf(wa, iconWorkerGroup); got != 1 {
				t.Fatalf("the second sweep uploaded again: %d pictures", got)
			}
		})
	}
}

// A group with no record of its own is left alone only when its session notes the current
// icon, since then the start set it. With no note, or an older one, the start did not paint
// the group, so the sweep paints it once.
func TestSessionIconSweepPaintsGroupWithoutCurrentNote(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, note, record string
	}{
		{"no record and no note", "", ""},
		{"no record and an older note", "2\n", ""},
		{"a record of another group and no note", "", `{"group":"120363000000000009@g.us","picture":"gray"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := sessionIconRig(t, "Claude Code")
			d := filepath.Join(dir, "sessions", "1")
			if tc.note == "" {
				if err := os.Remove(filepath.Join(d, "icon")); err != nil {
					t.Fatal(err)
				}
			} else if err := statedir.WriteFile(filepath.Join(d, "icon"), tc.note); err != nil {
				t.Fatal(err)
			}
			if tc.record != "" {
				if err := statedir.WriteFile(filepath.Join(d, "group-icon.json"), tc.record); err != nil {
					t.Fatal(err)
				}
			}
			color, _ := sessionPictures(t, "Claude Code", iconWorkerGroup)
			setWatching(t, dir, 1, true)
			s.sweepSessionIcons(context.Background(), start)
			if got := photosOf(wa, iconWorkerGroup); got != 1 || !bytes.Equal(lastPhoto(wa), color) {
				t.Fatalf("the first sweep uploaded %d pictures, want one colour", got)
			}
			s.sweepSessionIcons(context.Background(), start.Add(time.Minute))
			if got := photosOf(wa, iconWorkerGroup); got != 1 {
				t.Fatalf("the second sweep uploaded again: %d pictures", got)
			}
		})
	}
}

// sessionPictures gives the coloured and gray icon one group should get. A harness with no
// logo gets the W on black.
func sessionPictures(t *testing.T, harness, group string) ([]byte, []byte) {
	t.Helper()
	color, ok := harnessrt.HarnessIcon(harness, group, 1)
	if !ok {
		color = chatgroups.MakingPicture()
	}
	gray, err := chatgroups.DimJPEG(color)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(color, gray) {
		t.Fatal("the gray icon is the same as the coloured one")
	}
	return color, gray
}

// The sweep leaves alone what is not a live session group of ours, and waits for WhatsApp.
func TestSessionIconSweepSkips(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		setup func(t *testing.T, s *server, wa *fakeWA, dir string)
	}{
		// Session 2 of the rig is the dispatcher; its group must never get a picture. Its group
		// goes in state/groups here, so only the role keeps the sweep away.
		{"dispatcher", func(t *testing.T, s *server, wa *fakeWA, dir string) {
			if err := clienv.SaveGroups(s.dir, map[string]bool{iconWorkerGroup: true, "120363000000000005@g.us": true}, ""); err != nil {
				t.Fatal(err)
			}
		}},
		// A session with no group has nothing to paint.
		{"no group", func(t *testing.T, s *server, wa *fakeWA, dir string) {
			if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group"), ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"offline", func(t *testing.T, s *server, wa *fakeWA, dir string) { wa.offline = true }},
		// A group no longer in state/groups is parked or left: its picture is not ours to set.
		{"group not ours", func(t *testing.T, s *server, wa *fakeWA, dir string) {
			if err := clienv.SaveGroups(s.dir, map[string]bool{}, ""); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := sessionIconRig(t, "Claude Code")
			tc.setup(t, s, wa, dir)
			setWatching(t, dir, 1, false)
			setWatching(t, dir, 2, false)
			s.sweepSessionIcons(context.Background(), start)
			s.sweepSessionIcons(context.Background(), start.Add(2*time.Minute))
			if got := photosOf(wa, "120363000000000005@g.us"); got != 0 {
				t.Fatalf("the dispatcher group got %d uploads", got)
			}
			if tc.name != "dispatcher" && photosOf(wa, iconWorkerGroup) != 0 {
				t.Fatalf("the worker group got %d uploads", photosOf(wa, iconWorkerGroup))
			}
		})
	}
}

// A group that refuses a picture does not get the same one again each minute, and a record
// written for another group says nothing about this one.
func TestSessionIconSweepRefusalAndNewGroup(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t.Run("a refused gray is not sent twice", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, false)
		wa.photoIQ = 401
		s.sweepSessionIcons(context.Background(), start)
		s.sweepSessionIcons(context.Background(), start.Add(time.Minute))
		s.sweepSessionIcons(context.Background(), start.Add(2*time.Minute))
		if got := photosOf(wa, iconWorkerGroup); got != 1 {
			t.Fatalf("%d uploads to a refusing group, want 1", got)
		}
	})
	t.Run("a failed upload is tried again", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, false)
		wa.photoErr = true
		s.sweepSessionIcons(context.Background(), start)
		s.sweepSessionIcons(context.Background(), start.Add(time.Minute))
		wa.photoErr = false
		s.sweepSessionIcons(context.Background(), start.Add(2*time.Minute))
		if got := photosOf(wa, iconWorkerGroup); got != 2 {
			t.Fatalf("%d uploads, want the failed gray and its retry", got)
		}
	})
	// A gray upload that fails may still land on the phone. When the watcher comes back, the
	// colour must go out again, or the group stays gray while someone listens.
	t.Run("a failed gray is followed by the colour when the watcher is back", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, false)
		s.sweepSessionIcons(context.Background(), start)
		wa.photoErr = true
		s.sweepSessionIcons(context.Background(), start.Add(time.Minute))
		wa.photoErr = false
		setWatching(t, dir, 1, true)
		s.sweepSessionIcons(context.Background(), start.Add(2*time.Minute))
		if got := photosOf(wa, iconWorkerGroup); got != 2 {
			t.Fatalf("%d uploads, want the failed gray and then the colour", got)
		}
	})
	// The first paint of a group with no note fails. The next sweep tries again, then stops.
	t.Run("a new group whose first paint failed is painted on the next sweep", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		if err := os.Remove(filepath.Join(dir, "sessions", "1", "icon")); err != nil {
			t.Fatal(err)
		}
		setWatching(t, dir, 1, true)
		wa.photoErr = true
		s.sweepSessionIcons(context.Background(), start)
		wa.photoErr = false
		s.sweepSessionIcons(context.Background(), start.Add(time.Minute))
		s.sweepSessionIcons(context.Background(), start.Add(2*time.Minute))
		if got := photosOf(wa, iconWorkerGroup); got != 2 {
			t.Fatalf("%d uploads, want the failed paint and its retry", got)
		}
	})
	t.Run("a gray record of another group starts fresh", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		d := filepath.Join(dir, "sessions", "1")
		if err := chatgroups.SaveSessionIcon(d, chatgroups.SessionIcon{Group: "120363000000000009@g.us", Picture: "gray"}); err != nil {
			t.Fatal(err)
		}
		setWatching(t, dir, 1, true)
		s.sweepSessionIcons(context.Background(), start)
		if got := photosOf(wa, iconWorkerGroup); got != 0 {
			t.Fatalf("%d uploads for a live session in a new group, want none", got)
		}
	})
}

// The daemon loop sweeps session groups too.
func TestRunCommunityIconsSweepsSessionGroups(t *testing.T) {
	s, wa, dir := sessionIconRig(t, "Claude Code")
	d := filepath.Join(dir, "sessions", "1")
	if err := chatgroups.SaveSessionIcon(d, chatgroups.SessionIcon{Group: iconWorkerGroup, Picture: "gray"}); err != nil {
		t.Fatal(err)
	}
	setWatching(t, dir, 1, true)
	s.closeIntake()
	s.runCommunityIcons()
	if got := photosOf(wa, iconWorkerGroup); got != 1 {
		t.Fatalf("want one colour upload from the loop, got %d", got)
	}
}

// `walkie daemon off` leaves no session group looking live. A group already gray gets no
// second upload, and the dispatcher's Announcement is never touched.
func TestSessionIconQuitGrays(t *testing.T) {
	t.Run("off asked grays a colour group once", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, true)
		quitDaemon(t, s, dir)
		s.grayCommunitiesOnQuit()
		_, gray := sessionPictures(t, "Claude Code", iconWorkerGroup)
		if got := photosOf(wa, iconWorkerGroup); got != 1 || !bytes.Equal(lastPhoto(wa), gray) {
			t.Fatalf("%d uploads to the session group, want one gray", got)
		}
		if got := chatgroups.ReadSessionIcon(filepath.Join(dir, "sessions", "1")); got.Picture != "gray" || got.Group != iconWorkerGroup {
			t.Fatalf("record after quit is %+v, want gray for the worker group", got)
		}
		if got := photosOf(wa, "120363000000000005@g.us"); got != 0 {
			t.Fatalf("the dispatcher group got %d uploads", got)
		}
	})
	// Communities go first on quit: there are few of them and each shows a whole workspace, so
	// they must not lose the short time budget to the session groups.
	t.Run("the community gray goes out before the session group gray", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, true)
		s.sweepCommunityIcons(context.Background(), time.Now())
		quitDaemon(t, s, dir)
		s.grayCommunitiesOnQuit()
		wa.mu.Lock()
		calls := append([]string(nil), wa.calls...)
		wa.mu.Unlock()
		community, group := -1, -1
		for i, line := range calls {
			switch line {
			case "photo 120363000000000001@g.us":
				community = i
			case "photo " + iconWorkerGroup:
				group = i
			}
		}
		if community < 0 || group < 0 || community > group {
			t.Fatalf("last community upload at %d, session group upload at %d; want the community first", community, group)
		}
	})
	t.Run("a failed quit gray is followed by the colour on the next live sweep", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, true)
		quitDaemon(t, s, dir)
		wa.photoErr = true
		s.grayCommunitiesOnQuit()
		wa.photoErr = false
		s.sweepSessionIcons(context.Background(), time.Now())
		if got := photosOf(wa, iconWorkerGroup); got != 2 {
			t.Fatalf("%d uploads, want the failed gray and then the colour", got)
		}
	})
	t.Run("a gray group is not sent again", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		if err := chatgroups.SaveSessionIcon(filepath.Join(dir, "sessions", "1"), chatgroups.SessionIcon{Group: iconWorkerGroup, Picture: "gray"}); err != nil {
			t.Fatal(err)
		}
		quitDaemon(t, s, dir)
		s.grayCommunitiesOnQuit()
		if got := photosOf(wa, iconWorkerGroup); got != 0 {
			t.Fatalf("%d uploads to a gray group", got)
		}
	})
	t.Run("a restart leaves the colour", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		setWatching(t, dir, 1, true)
		s.closeIntake()
		s.grayCommunitiesOnQuit()
		if got := photosOf(wa, iconWorkerGroup); got != 0 {
			t.Fatalf("%d uploads without daemon off", got)
		}
	})
	t.Run("no time left skips the upload", func(t *testing.T) {
		s, wa, dir := sessionIconRig(t, "Claude Code")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		chatgroups.GraySessionGroups(ctx, s.wa, s.dir)
		if got := photosOf(wa, iconWorkerGroup); got != 0 {
			t.Fatalf("%d uploads after the budget ran out", got)
		}
		if got := chatgroups.ReadSessionIcon(filepath.Join(dir, "sessions", "1")); got.Picture != "" {
			t.Fatalf("record %+v after a skipped gray, want none", got)
		}
	})
}
