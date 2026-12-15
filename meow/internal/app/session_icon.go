package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
)

// sweepSessionIcons gives each session group its harness icon while a watcher runs and the
// same icon dimmed after communityIdleFor with none. It uploads only when the picture must
// change.
func (s *server) sweepSessionIcons(ctx context.Context, now time.Time) {
	// Before WhatsApp is linked and connected an upload can only fail.
	if s.linkStatus() != "" || !s.wa.Connected() {
		return
	}
	c := &cli{Env: clienv.Env{Dir: s.dir}}
	for _, sg := range harnessrt.PaintableSessions(s.dir) {
		old := chatgroups.ReadSessionIcon(sg.Dir)
		// A record written for another group says nothing about this one.
		hasOwnRecord := old.Group == sg.Group
		if !hasOwnRecord {
			old = chatgroups.SessionIcon{}
		}
		// An old gray record still says nobody listened, so a repaint starts dimmed too.
		wasGray := old.Picture == "gray"
		if hasOwnRecord && old.Look != chatgroups.IconLook || !hasOwnRecord && !startSetIcon(sg.Dir) {
			// A record of an older look says nothing about the icon the phone shows now, so
			// the group is painted again. A group with no record is new: the icon note says
			// whether its start set the icon, and with no current note the group is painted.
			old.Picture, old.Refused = chatgroups.PictureUnknown, ""
		}
		shown := old.Picture
		if shown == "" {
			shown = "color"
		}
		next := old
		next.Group = sg.Group
		next.Look = chatgroups.IconLook
		want := "color"
		if lifecycle.Watching(&c.Env, sg.N) {
			next.IdleSince = 0
		} else {
			if next.IdleSince == 0 {
				next.IdleSince = now.Unix()
			}
			// Gray already means nobody listens, so it stays without waiting again.
			if wasGray || now.Sub(time.Unix(next.IdleSince, 0)) >= communityIdleFor {
				want = "gray"
			}
		}
		if want != shown && want != old.Refused {
			switch err := chatgroups.SetSessionIcon(ctx, s.wa, sg, want); {
			case err == nil:
				next.Picture = want
				next.Refused = ""
			case chatgroups.RefusedPicture(err):
				next.Refused = want
			default:
				// A timeout may still land on the phone later. An empty picture means colour
				// here, so "unknown" marks it: no wanted picture equals it, so the next sweep
				// sends what it wants.
				next.Picture = chatgroups.PictureUnknown
			}
		}
		if next != old {
			if err := chatgroups.SaveSessionIcon(sg.Dir, next); err != nil {
				fmt.Fprintf(os.Stderr, "walkie: session #%d icon state not saved: %v\n", sg.N, err)
			}
		}
	}
}

// startSetIcon says whether the session's start set its group's icon. The daemon writes the
// icon note only after WhatsApp accepted the picture, so a missing or older note means it did not.
func startSetIcon(dir string) bool {
	return strings.TrimSpace(statedir.SessionFile(dir, "icon")) == harnessrt.HarnessIconVersion
}
