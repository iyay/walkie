package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

const (
	// communityIdleFor is how long a workspace may have no watcher before its icon turns gray.
	// Watchers stop and start again for a moment all the time, so a short gap must not show.
	communityIdleFor = time.Minute
)

// liveWorkspaces lists the workspaces where at least one session has a running watcher. A
// held pause watches nothing, so a session stopped with /stop or by the idle pause is left out.
func liveWorkspaces(state string) map[string]bool {
	live := map[string]bool{}
	c := &cli{Env: clienv.Env{Dir: state}}
	entries, err := os.ReadDir(filepath.Join(state, "sessions"))
	if err != nil {
		return live
	}
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		id := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), workspaces.File))
		if id != "" && lifecycle.Watching(&c.Env, n) {
			live[id] = true
		}
	}
	return live
}

// sweepCommunityIcons gives each community its bright picture while someone listens and the
// dimmed one after communityIdleFor with nobody. The records call the dimmed picture "gray".
// It uploads only when the picture must change.
func (s *server) sweepCommunityIcons(ctx context.Context, now time.Time) {
	// Before WhatsApp is linked and connected an upload can only fail. Waiting keeps the saved
	// state as it is, so the first sweep after the connect does the work.
	if s.linkStatus() != "" || !s.wa.Connected() {
		return
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, workspaces.DirName))
	if err != nil {
		return
	}
	live := liveWorkspaces(s.dir)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		ws, err := workspaces.LoadIn(s.dir, id)
		if err != nil || ws.Community == "" || ws.Removing {
			continue
		}
		old := chatgroups.ReadCommunityIcon(s.dir, id)
		// A record written for another community, as before a replaceCommunity, says nothing
		// about this one, so it starts fresh.
		if old.Community != ws.Community {
			old = chatgroups.CommunityIcon{}
		}
		// A record of an older look says nothing about the picture the phone shows now, so
		// the community is painted again. The idle clock stays: nobody started to listen. An
		// old gray record still says nobody listened, so the new picture starts dimmed too.
		wasGray := old.Picture == "gray"
		if old.Look != chatgroups.IconLook {
			old.Picture, old.Refused = "", ""
		}
		next := old
		next.Community = ws.Community
		next.Look = chatgroups.IconLook
		want := "color"
		if live[id] {
			next.IdleSince = 0
		} else {
			if next.IdleSince == 0 {
				next.IdleSince = now.Unix()
			}
			// Gray already means nobody listens, so it stays. Without this a daemon turned off
			// and on would show an empty workspace as live for a minute.
			if wasGray || now.Sub(time.Unix(next.IdleSince, 0)) >= communityIdleFor {
				want = "gray"
			}
		}
		// A picture WhatsApp refused for this community is not sent again: a deleted
		// community refuses every time, and trying each minute only fills the log.
		if want != old.Picture && want != old.Refused {
			switch err := chatgroups.SetCommunityIcon(ctx, s.wa, ws, want); {
			case err == nil:
				next.Picture = want
				next.Refused = ""
			case chatgroups.RefusedPicture(err):
				next.Refused = want
			default:
				// A timeout may still land on the phone later. Forget the picture, so the
				// next sweep sends what it wants whatever the phone shows.
				next.Picture = ""
			}
		}
		if next != old {
			if err := chatgroups.SaveCommunityIcon(s.dir, id, next); err != nil {
				fmt.Fprintf(os.Stderr, "walkie: community %s icon state not saved: %v\n", ws.Community, err)
			}
		}
	}
}

const (
	// communityIconEvery is how often the daemon looks at who listens in each workspace.
	communityIconEvery = time.Minute
	// communityGrayOnQuit bounds the gray uploads of `walkie daemon off`. With the exit budget it
	// stays under upkeep.DaemonQuitWait, so the CLI still sees the daemon stop.
	communityGrayOnQuit = 3 * time.Second
)

// runCommunityIcons sweeps once at daemon start and then every communityIconEvery.
func (s *server) runCommunityIcons() {
	tick := time.NewTicker(communityIconEvery)
	defer tick.Stop()
	now := time.Now()
	for {
		s.sweepCommunityIcons(context.Background(), now)
		s.sweepSessionIcons(context.Background(), now)
		s.sweepParkedIcons(context.Background())
		s.retryOwedUnarchivesOnTime()
		select {
		case <-s.quit:
			return
		case now = <-tick.C:
		}
	}
}

// grayCommunitiesOnQuit dims every community and session group walkie left bright
// when the user turned the daemon off, since nobody can listen any more. Both share one time
// budget. Communities go first: there are few of them and each one shows a whole workspace.
// Any other exit, such as a restart, leaves the icons alone: the next daemon sweeps them at
// its start.
func (s *server) grayCommunitiesOnQuit() {
	if !s.offAsked.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), communityGrayOnQuit)
	defer cancel()
	chatgroups.GrayCommunities(ctx, s.wa, s.dir)
	chatgroups.GraySessionGroups(ctx, s.wa, s.dir)
}
