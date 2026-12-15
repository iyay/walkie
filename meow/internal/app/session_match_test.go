package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// matchFrom runs lifecycle.MatchPaused for the Codex thread-2 caller of a takeover rig. It returns the
// number taken and the numbers listed, and lets go of the takeover lock a take holds.
func matchFrom(t *testing.T, r *takeoverRig) (int, []harnessrt.ReuseOffer, string) {
	t.Helper()
	ident, err := harnessrt.NamedIdentity("Codex", true, "thread-2", true)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	c := &cli{Env: clienv.Env{Dir: r.dir, Out: &out, Err: &errOut}}
	n, release, offers, code := lifecycle.MatchPaused(&c.Env, ident)
	if code != 0 {
		t.Fatalf("match: exit %d (out %q err %q)", code, out.String(), errOut.String())
	}
	if release != nil {
		release()
	}
	return n, offers, out.String() + errOut.String()
}

// listed is the session numbers of a list, in order.
func listed(offers []harnessrt.ReuseOffer) []int {
	var ns []int
	for _, o := range offers {
		ns = append(ns, o.N)
	}
	return ns
}

// boundTo is the thread a rig session names now.
func boundTo(t *testing.T, r *takeoverRig, n int) string {
	t.Helper()
	return strings.TrimSpace(readSessionFile(t, r.dir, n, "harness-id"))
}

func TestMatchPausedOrder(t *testing.T) {
	// The caller's tab shows title, the way the terminal brings back a name walkie gave it.
	// A tab that cannot be read answers with an error instead.
	titled := func(t *testing.T, title string) {
		t.Helper()
		old := terminals.RealTermRun
		terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
			line := strings.Join(argv, " ")
			switch {
			case title == "":
				return "", errors.New("no such pane")
			case strings.Contains(line, "display-message"):
				return title + "\tzsh\t1\n", nil
			case strings.Contains(line, "block inspect"):
				return `{"block":{"label":"shell","window_id":"window:5"}}`, nil
			case strings.Contains(line, "block ls"):
				return "block:9\n", nil
			case strings.Contains(line, "window inspect"):
				return `{"label":"` + title + `"}`, nil
			}
			return "", errors.New("unexpected " + line)
		}
		t.Cleanup(func() { terminals.RealTermRun = old })
	}
	// The caller runs in tmux pane %7 of the tmux server with pid 100; a session that recorded
	// that pane on that same server is the one it left. The tab title cannot be read here unless
	// a test says what it shows.
	inPane := func(t *testing.T, r *takeoverRig, n int) {
		t.Helper()
		t.Setenv("TMUX_PANE", "%7")
		t.Setenv("TMUX", "/tmp/walkie-test-tmux/default,100,0")
		titled(t, "")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", strconv.Itoa(n), "pane"), `{"backend":"tmux","pane":"%7","socket":"/tmp/walkie-test-tmux/default","server_pid":"100"}`+"\n")
	}
	// tabShows makes the caller's tmux tab show a pane title and a window name, in a window that
	// holds the given count of panes.
	tabShows := func(t *testing.T, paneTitle, windowName, panes string) {
		t.Helper()
		old := terminals.RealTermRun
		terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
			if line := strings.Join(argv, " "); strings.Contains(line, "display-message") {
				return paneTitle + "\t" + windowName + "\t" + panes + "\n", nil
			}
			return "", errors.New("unexpected " + strings.Join(argv, " "))
		}
		t.Cleanup(func() { terminals.RealTermRun = old })
	}

	t.Run("the session of the caller's own pane is taken even with another candidate", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		inPane(t, r, 2)
		n, offers, said := matchFrom(t, r)
		if n != 2 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want session 2 taken", n, listed(offers), said)
		}
		if got := boundTo(t, r, 2); got != "thread-2" {
			t.Fatalf("session 2 is bound to %q, want thread-2", got)
		}
		if got := boundTo(t, r, 1); got != "thread-1" {
			t.Fatalf("session 1 moved to %q", got)
		}
	})

	// The caller runs in a new tmux pane, so no session recorded it.
	newPane := func(t *testing.T) {
		t.Helper()
		t.Setenv("TMUX_PANE", "%9")
	}
	nameOf := func(t *testing.T, r *takeoverRig, n int) string {
		t.Helper()
		return clienv.GroupNameFor(&(&cli{Env: clienv.Env{Dir: r.dir}}).Env, n, "")
	}

	// tmux pane ids start again at %0 after a server restart, and each server counts its own,
	// so an equal id from another server is another pane.
	t.Run("the same pane id on another tmux server is no pane match", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		t.Setenv("TMUX_PANE", "%7")
		t.Setenv("TMUX", "/tmp/walkie-test-tmux-b/default,1,0")
		titled(t, "")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", "pane"), `{"backend":"tmux","pane":"%7","socket":"/tmp/walkie-test-tmux-a/default"}`+"\n")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 2 kept", n, listed(offers), said)
		}
	})
	// A tmux server that restarts keeps its socket path but gets a new pid and hands out the
	// same pane ids again, so only the pid tells the old pane from the new one.
	t.Run("a reused pane id after a tmux restart on the same socket is no pane match", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		t.Setenv("TMUX_PANE", "%7")
		t.Setenv("TMUX", "/tmp/walkie-test-tmux/default,99999,0")
		titled(t, "")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", "pane"), `{"backend":"tmux","pane":"%7","socket":"/tmp/walkie-test-tmux/default"}`+"\n")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 2 kept", n, listed(offers), said)
		}
	})
	t.Run("a tmux pane with no server pid on either side is no pane match", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		t.Setenv("TMUX_PANE", "%7")
		t.Setenv("TMUX", "")
		titled(t, "")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", "pane"), `{"backend":"tmux","pane":"%7"}`+"\n")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 2 kept", n, listed(offers), said)
		}
	})
	t.Run("a pane recorded on an older tmux server is no pane match", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		inPane(t, r, 2)
		t.Setenv("TMUX", "/tmp/walkie-test-tmux/default,99999,0")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 2 kept", n, listed(offers), said)
		}
	})
	// In a split window the window keeps the name of the first session in it, so that name says
	// nothing about the pane the caller runs in.
	t.Run("a split window named after another session takes nothing by that name", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		t.Setenv("TMUX_PANE", "%7")
		t.Setenv("TMUX", "/tmp/walkie-test-tmux/default,100,0")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", "pane"), `{"backend":"tmux","pane":"%7","socket":"/tmp/walkie-test-tmux/default"}`+"\n")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "pane"), `{"backend":"tmux","pane":"%8","socket":"/tmp/walkie-test-tmux/default"}`+"\n")
		tabShows(t, "claude", nameOf(t, r, 1), "2")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 1 kept", n, listed(offers), said)
		}
	})
	t.Run("an empty pane title never lets a split window's name through", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		newPane(t)
		tabShows(t, "", nameOf(t, r, 1), "2")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 1 kept", n, listed(offers), said)
		}
	})
	// A tab inside a name would move the pane count, so such an answer is not read at all.
	t.Run("a tab answer that does not split into three names matches nothing", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		newPane(t)
		tabShows(t, "claude", nameOf(t, r, 1)+"\t1", "2")
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %v (%q), want both listed and session 1 kept", n, listed(offers), said)
		}
	})
	t.Run("the caller's pane in a split window named after another session is taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		inPane(t, r, 2)
		tabShows(t, "claude", nameOf(t, r, 1), "2")
		if n, offers, said := matchFrom(t, r); n != 2 || len(offers) != 0 || boundTo(t, r, 2) != "thread-2" || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %v (%q), want session 2 taken by its pane", n, listed(offers), said)
		}
	})
	t.Run("the name of a window with one pane takes its session", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		newPane(t)
		tabShows(t, "claude", nameOf(t, r, 2), "1")
		if n, offers, said := matchFrom(t, r); n != 2 || len(offers) != 0 || boundTo(t, r, 2) != "thread-2" {
			t.Fatalf("took %d and listed %v (%q), want session 2 taken by its window name", n, listed(offers), said)
		}
	})
	// The pane title belongs to the caller's pane alone, so it still wins over a pane id match.
	t.Run("a tab title naming another candidate wins over the pane match", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		inPane(t, r, 2)
		titled(t, nameOf(t, r, 1))
		n, offers, said := matchFrom(t, r)
		if n != 1 || len(offers) != 0 || boundTo(t, r, 1) != "thread-2" || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v (%q), want session 1 taken by its title", n, listed(offers), said)
		}
	})
	t.Run("a pane match whose tab title agrees is taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		inPane(t, r, 2)
		titled(t, nameOf(t, r, 2))
		if n, offers, said := matchFrom(t, r); n != 2 || len(offers) != 0 || boundTo(t, r, 2) != "thread-2" {
			t.Fatalf("took %d and listed %v (%q), want session 2 taken", n, listed(offers), said)
		}
	})
	t.Run("a new pane whose tab title is a candidate's name takes it", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		newPane(t)
		titled(t, nameOf(t, r, 2))
		n, offers, said := matchFrom(t, r)
		if n != 2 || len(offers) != 0 || boundTo(t, r, 2) != "thread-2" || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %v (%q), want session 2 taken by its title", n, listed(offers), said)
		}
	})
	t.Run("a Rex tab whose window title is a candidate's name takes it", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		t.Setenv("REX_SESSION", "session:1")
		t.Setenv("REX_BLOCK", "block:9")
		t.Setenv("REX_SERVER", "unix:///tmp/rex-test.sock")
		titled(t, nameOf(t, r, 2))
		if n, offers, said := matchFrom(t, r); n != 2 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want session 2 taken by its Rex title", n, listed(offers), said)
		}
	})
	t.Run("a Rex window shared with another block takes nothing by its title", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		t.Setenv("REX_SESSION", "session:1")
		t.Setenv("REX_BLOCK", "block:9")
		t.Setenv("REX_SERVER", "unix:///tmp/rex-test.sock")
		titled(t, nameOf(t, r, 2))
		old := terminals.RealTermRun
		terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
			if strings.Contains(strings.Join(argv, " "), "block ls") {
				return "block:8\nblock:9\n", nil
			}
			return old(ctx, argv, dir)
		}
		if n, offers, said := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) {
			t.Fatalf("took %d and listed %v (%q), want both listed", n, listed(offers), said)
		}
	})
	t.Run("a title match whose owner is live goes to the list", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		newPane(t)
		titled(t, nameOf(t, r, 2))
		t.Cleanup(holdThreadLock(t, r.oldHome, "thread-3"))
		if n, offers, _ := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v, want both listed", n, listed(offers))
		}
	})
	t.Run("a title no candidate has matches nothing", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		newPane(t)
		titled(t, "#9 nobody")
		if n, offers, _ := matchFrom(t, r); n != 0 || !slices.Equal(listed(offers), []int{1, 2}) {
			t.Fatalf("took %d and listed %v, want both listed", n, listed(offers))
		}
	})
	t.Run("a title that cannot be read falls through to the one candidate", func(t *testing.T) {
		r := newTakeoverRig(t)
		newPane(t)
		titled(t, "")
		if n, offers, said := matchFrom(t, r); n != 1 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want session 1 taken", n, listed(offers), said)
		}
	})

	t.Run("one candidate whose owner stopped is taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		n, offers, said := matchFrom(t, r)
		if n != 1 || len(offers) != 0 || boundTo(t, r, 1) != "thread-2" {
			t.Fatalf("took %d and listed %v (%q), want session 1 taken", n, listed(offers), said)
		}
	})

	t.Run("two candidates are listed and neither is taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		n, offers, _ := matchFrom(t, r)
		if n != 0 || !slices.Equal(listed(offers), []int{1, 2}) {
			t.Fatalf("took %d and listed %v, want sessions 1 and 2 listed", n, listed(offers))
		}
		if boundTo(t, r, 1) != "thread-1" || boundTo(t, r, 2) != "thread-3" {
			t.Fatal("a list moved a session")
		}
	})

	t.Run("a live owner on the pane match goes to the list", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		inPane(t, r, 2)
		t.Cleanup(holdThreadLock(t, r.oldHome, "thread-3"))
		n, offers, _ := matchFrom(t, r)
		if n != 0 || !slices.Equal(listed(offers), []int{1, 2}) || boundTo(t, r, 2) != "thread-3" {
			t.Fatalf("took %d and listed %v, want both listed and session 2 kept", n, listed(offers))
		}
		if !strings.Contains(offers[1].Why, "still alive") {
			t.Fatalf("reason %q, want it to say the owner is alive", offers[1].Why)
		}
	})

	t.Run("a sole candidate a recovery holds is listed with its reason", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "recover.json"), `{"token":"t1"}`+"\n")
		n, offers, _ := matchFrom(t, r)
		if n != 0 || !slices.Equal(listed(offers), []int{1}) || !strings.Contains(offers[0].Why, "recovery") || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %+v, want session 1 listed because a recovery holds it", n, offers)
		}
	})
	t.Run("an owner walkie cannot check is listed with its reason", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.Remove(filepath.Join(r.dir, "sessions", "1", "codex-home"))
		n, offers, _ := matchFrom(t, r)
		if n != 0 || !slices.Equal(listed(offers), []int{1}) || !strings.Contains(offers[0].Why, "cannot tell") {
			t.Fatalf("took %d and listed %+v, want session 1 listed with why it cannot be told", n, offers)
		}
	})

	// None of these is a candidate, so the caller makes its own session.
	none := func(t *testing.T, r *takeoverRig) {
		t.Helper()
		n, offers, said := matchFrom(t, r)
		if n != 0 || len(offers) != 0 || boundTo(t, r, 1) == "thread-2" {
			t.Fatalf("took %d and listed %v (%q), want no candidate", n, listed(offers), said)
		}
	}
	t.Run("a session of another harness is never a candidate", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), "OMP\n")
		none(t, r)
	})
	t.Run("a dispatcher session is never a candidate for a worker start", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", statedir.RoleFile), "dispatcher\n")
		none(t, r)
	})
	t.Run("a worker session is never a candidate for a dispatcher start", func(t *testing.T) {
		r := newTakeoverRig(t)
		t.Setenv("WALKIE_ROLE", "dispatcher")
		none(t, r)
	})
	// After a restart a fresh conversation in the dispatcher's tab carries no WALKIE_ROLE. Its
	// own pane or tab name proves which session it left, so it takes back the dispatcher.
	t.Run("a start with no role takes back the dispatcher of its own pane", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", statedir.RoleFile), "dispatcher\n")
		t.Setenv("WALKIE_ROLE", "")
		inPane(t, r, 2)
		if n, offers, said := matchFrom(t, r); n != 2 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want the dispatcher 2 taken", n, listed(offers), said)
		}
		if role := statedir.SessionRole(filepath.Join(r.dir, "sessions", "2")); role != "dispatcher" {
			t.Fatalf("role %q after the take back, want dispatcher", role)
		}
	})
	t.Run("a start with no role takes back the dispatcher its tab names", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", statedir.RoleFile), "dispatcher\n")
		t.Setenv("WALKIE_ROLE", "")
		t.Setenv("TMUX_PANE", "%9")
		t.Setenv("TMUX", "/tmp/walkie-test-tmux/default,100,0")
		tabShows(t, nameOf(t, r, 2), nameOf(t, r, 2), "1")
		if n, offers, said := matchFrom(t, r); n != 2 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want the dispatcher 2 taken by its name", n, listed(offers), said)
		}
	})
	t.Run("a start with no role elsewhere never takes or lists the dispatcher", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", statedir.RoleFile), "dispatcher\n")
		t.Setenv("WALKIE_ROLE", "")
		if n, offers, said := matchFrom(t, r); n != 1 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want worker 1 taken and the dispatcher left alone", n, listed(offers), said)
		}
	})
	// A dispatcher that names no owner cannot be taken, and a start with no role must not see it
	// listed either.
	t.Run("a dispatcher with no owner found by place is never listed", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		d2 := filepath.Join(r.dir, "sessions", "2")
		statedir.WriteFile(filepath.Join(d2, statedir.RoleFile), "dispatcher\n")
		os.Remove(filepath.Join(d2, "harness-id"))
		t.Setenv("WALKIE_ROLE", "")
		inPane(t, r, 2)
		if n, offers, said := matchFrom(t, r); n == 2 || slices.Contains(listed(offers), 2) {
			t.Fatalf("took %d and listed %v (%q), want the dispatcher neither taken nor listed", n, listed(offers), said)
		}
	})
	t.Run("a worker start never takes the dispatcher of its pane", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", statedir.RoleFile), "dispatcher\n")
		t.Setenv("WALKIE_ROLE", "worker")
		inPane(t, r, 2)
		if n, _, said := matchFrom(t, r); n == 2 {
			t.Fatalf("a worker start took the dispatcher (%q)", said)
		}
	})
	t.Run("a dispatcher session is taken by a dispatcher start", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", statedir.RoleFile), "dispatcher\n")
		t.Setenv("WALKIE_ROLE", "dispatcher")
		if n, offers, said := matchFrom(t, r); n != 1 || len(offers) != 0 {
			t.Fatalf("took %d and listed %v (%q), want the dispatcher session taken", n, listed(offers), said)
		}
	})
	// With the Simple layout no workspace sets sessions apart, so the folder a session started
	// in does: a start in another folder must never take it.
	t.Run("with no workspace a session of another folder is never a candidate", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutSimple+"\n")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "start-dir"), t.TempDir()+"\n")
		none(t, r)
	})
	t.Run("with no workspace a session of the same folder is taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutSimple+"\n")
		// Another name for the same folder still counts as the same folder.
		cwd, _ := os.Getwd()
		link := filepath.Join(t.TempDir(), "here")
		if err := os.Symlink(cwd, link); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "start-dir"), link+"\n")
		if n, offers, said := matchFrom(t, r); n != 1 || len(offers) != 0 || boundTo(t, r, 1) != "thread-2" {
			t.Fatalf("took %d and listed %v (%q), want session 1 taken", n, listed(offers), said)
		}
	})
	// A session that saved no start folder may belong to any folder, so the user picks it.
	t.Run("with no workspace a session with no start folder is listed and never taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutSimple+"\n")
		os.Remove(filepath.Join(r.dir, "sessions", "1", "start-dir"))
		inPane(t, r, 1)
		n, offers, said := matchFrom(t, r)
		if n != 0 || !slices.Equal(listed(offers), []int{1}) || !strings.Contains(offers[0].Why, "start folder unknown") || boundTo(t, r, 1) != "thread-1" {
			t.Fatalf("took %d and listed %+v (%q), want session 1 listed with an unknown start folder", n, offers, said)
		}
	})
	// A By-project folder with no workspace record yet gets a fresh workspace, which no session
	// has joined, so a session of another folder is never taken there.
	t.Run("a By-project folder with no workspace record takes no session of another folder", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutByProject+"\n")
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "start-dir"), t.TempDir()+"\n")
		none(t, r)
	})
	t.Run("a session whose group walkie left is never a candidate", func(t *testing.T) {
		r := newTakeoverRig(t)
		group := strings.TrimSpace(readSessionFile(t, r.dir, 1, "group"))
		statedir.WriteFile(filepath.Join(r.dir, "left-groups"), group+"\n")
		none(t, r)
	})
	// A workspace on its way out takes nobody back. The refusal comes before the match, so a
	// stopped session with no workspace, in this same folder and this same pane, is neither
	// taken nor listed, whatever the harness or the role of the start.
	for _, role := range []string{"worker", "dispatcher"} {
		for _, name := range []string{"Codex", "Agent"} {
			t.Run("a "+name+" "+role+" start in a workspace being removed refuses before it takes or lists", func(t *testing.T) {
				r := newTakeoverRig(t)
				enterTestRepo(t, "gone")
				cwd, _ := os.Getwd()
				w, err := workspaces.For(cwd)
				if err != nil {
					t.Fatal(err)
				}
				w.Removing = true
				if err := workspaces.SaveIn(r.dir, w); err != nil {
					t.Fatal(err)
				}
				statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "start-dir"), cwd+"\n")
				// Session 1 runs the caller's harness in the caller's role, so only the refusal
				// keeps it from being taken or listed.
				statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), name+"\n")
				statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", statedir.RoleFile), role+"\n")
				inPane(t, r, 1)
				t.Setenv("WALKIE_ROLE", role)
				ident, err := harnessrt.NamedIdentity(name, true, "thread-2", true)
				if err != nil {
					t.Fatal(err)
				}
				var out, errOut bytes.Buffer
				n, release, offers, code := lifecycle.MatchPaused(&clienv.Env{Dir: r.dir, Out: &out, Err: &errOut}, ident)
				if release != nil {
					release()
				}
				said := out.String() + errOut.String()
				if code != 1 || n != 0 || len(offers) != 0 || strings.Count(said, workspaces.ErrRemoving(w.ID).Error()) != 1 || boundTo(t, r, 1) != "thread-1" {
					t.Fatalf("exit %d, took %d and listed %v (%q), want one refusal and session 1 kept", code, n, listed(offers), said)
				}
			})
		}
	}
}
