package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// fakeBindClock moves time forward only when the wait sleeps, so a 2 minute wait runs at once.
// onSleep runs at each sleep, so a test can change the record or check the lock mid-wait.
type fakeBindClock struct {
	now     time.Time
	sleeps  int
	onSleep func(sleeps int)
}

func useFakeBindClock(t *testing.T, f *fakeBindClock) {
	t.Helper()
	oldNow, oldSleep := workspaces.BindWaitNow, workspaces.BindWaitSleep
	workspaces.BindWaitNow = func() time.Time { return f.now }
	workspaces.BindWaitSleep = func(ctx context.Context, d time.Duration) error {
		f.sleeps++
		f.now = f.now.Add(d)
		if f.onSleep != nil {
			f.onSleep(f.sleeps)
		}
		return ctx.Err()
	}
	t.Cleanup(func() { workspaces.BindWaitNow, workspaces.BindWaitSleep = oldNow, oldSleep })
}

// workerStartRig is a worker session inside workspace w, talking to a stub daemon that counts
// group requests.
func workerStartRig(t *testing.T, w workspaces.Workspace) (dir, sess string, groups func() int) {
	t.Helper()
	clearHarnessEnv(t)
	t.Setenv("WALKIE_GROUP", "")
	t.Setenv("WALKIE_LAUNCH", "")
	t.Setenv("WALKIE_ROLE", "worker")
	var mu sync.Mutex
	made := 0
	dir = servePlain(t, &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		switch r.Cmd {
		case "status":
			return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
		case "workspacegroup":
			mu.Lock()
			made++
			mu.Unlock()
			return daemonapi.Response{OK: true, ID: "42@g.us"}
		}
		return daemonapi.Response{OK: true}
	}})
	w.Root = t.TempDir()
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	sess = filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(sess, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, workspaces.File), []byte(w.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, sess, func() int { mu.Lock(); defer mu.Unlock(); return made }
}

// launchingRecord is a workspace whose dispatcher terminal started and has not joined yet,
// the one state where a bind can still come.
func launchingRecord(id string) workspaces.Workspace {
	return workspaces.Workspace{ID: id, Name: "proj", Kind: "dir", Dispatcher: "Codex", DispatcherTerminal: "term-c", DispatcherStage: "started"}
}

// The warning when the dispatcher is not running, so no join can come.
const notRunningWarning = "walkie start: warning: the Codex dispatcher is not running now, so the group is made before it joins the Announcement\n"

const bindWaitTimeoutText = "walkie start: the dispatcher did not join the Announcement within 2m; no group was made"

func TestWorkerStartWithAnUnboundDispatcherTimesOutWithNoGroup(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	dir, sess, groups := workerStartRig(t, launchingRecord("ws_ab12cd34ef56ab01"))
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}
	err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, "")
	if err == nil || err.Error() != bindWaitTimeoutText {
		t.Fatalf("start error %v, want %q", err, bindWaitTimeoutText)
	}
	if groups() != 0 {
		t.Fatalf("an unbound workspace got %d group requests", groups())
	}
	if f.now.Sub(time.Unix(1000, 0)) < 2*time.Minute || f.sleeps > 121 {
		t.Fatalf("waited %v over %d sleeps, want 2m polled once a second", f.now.Sub(time.Unix(1000, 0)), f.sleeps)
	}
}

func TestWorkerStartWithNoDispatcherAsksForTheGroupAtOnce(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	dir, sess, groups := workerStartRig(t, workspaces.Workspace{ID: "ws_ab12cd34ef56ab02", Name: "proj", Kind: "dir", Dispatcher: statedir.NoDispatcher})
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}
	if err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
		t.Fatal(err)
	}
	if groups() != 1 || f.sleeps != 0 {
		t.Fatalf("no-dispatcher workspace: %d group requests after %d sleeps, want 1 after 0", groups(), f.sleeps)
	}
}

func TestWorkerStartAsksForTheGroupOnlyAfterTheDispatcherBinds(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	w := launchingRecord("ws_ab12cd34ef56ab03")
	dir, sess, groups := workerStartRig(t, w)
	f.onSleep = func(sleeps int) {
		if groups() != 0 {
			t.Errorf("a group request went out while the record was unbound, at sleep %d", sleeps)
		}
		// The launch lock must be free during the wait, or the dispatcher launch that binds
		// would hang behind this worker.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		unlock, err := wsops.LockWorkspaceLaunch(ctx, dir, w.ID)
		if err != nil {
			t.Fatalf("launch lock held during the wait: %v", err)
		}
		unlock()
		if sleeps == 5 {
			cur, err := workspaces.LoadIn(dir, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			cur.DispatcherSession = 7
			if err := workspaces.SaveIn(dir, cur); err != nil {
				t.Fatal(err)
			}
		}
	}
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}
	if err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
		t.Fatal(err)
	}
	if groups() != 1 || f.sleeps != 5 {
		t.Fatalf("%d group requests after %d sleeps, want 1 right after the bind at sleep 5", groups(), f.sleeps)
	}
}

func TestWorkerStartWithALegacyRecordAsksForTheGroupAtOnce(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	// Records made before a dispatcher was chosen name none at all.
	dir, sess, groups := workerStartRig(t, workspaces.Workspace{ID: "ws_ab12cd34ef56ab04", Name: "proj", Kind: "dir"})
	var stderr bytes.Buffer
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: &stderr}
	if err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
		t.Fatal(err)
	}
	if groups() != 1 || f.sleeps != 0 || strings.Contains(stderr.String(), "dispatcher") {
		t.Fatalf("legacy record: %d group requests after %d sleeps, stderr %q; want 1 after 0, quiet", groups(), f.sleeps, stderr.String())
	}
}

func TestWorkerStartSkipsTheWaitWhenNoBindCanCome(t *testing.T) {
	cases := []struct {
		name            string
		terminal, stage string
	}{
		{"launch pending, nothing started", "", ""},
		{"dispatcher chosen, never launched", "", "chosen"},
		{"detached dispatcher is not relaunched", "term-c", "detached"},
		{"stopped dispatcher", "", "stopped"},
		{"started with no terminal on record", "", "started"},
		{"registered and then lost its session", "", "registered"},
		{"unknown stage", "term-c", "weird ✓"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeBindClock{now: time.Unix(1000, 0)}
			useFakeBindClock(t, f)
			w := workspaces.Workspace{ID: fmt.Sprintf("ws_ab12cd34ef56ac%02d", i), Name: "proj", Kind: "dir", Dispatcher: "Codex",
				DispatcherTerminal: tc.terminal, DispatcherStage: tc.stage}
			dir, sess, groups := workerStartRig(t, w)
			var stderr bytes.Buffer
			c := &clienv.Env{Dir: dir, Out: io.Discard, Err: &stderr}
			if err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
				t.Fatal(err)
			}
			if groups() != 1 || f.sleeps != 0 {
				t.Fatalf("%d group requests after %d sleeps, want 1 after 0", groups(), f.sleeps)
			}
			if !strings.HasPrefix(stderr.String(), notRunningWarning) {
				t.Fatalf("stderr %q, want %q", stderr.String(), notRunningWarning)
			}
		})
	}
}

func TestWorkerStartWaitsForAnUncertainLaunch(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	// An uncertain launch may have started a dispatcher that is still on its way.
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab05", Name: "proj", Kind: "dir", Dispatcher: "Codex", DispatcherStage: "uncertain"}
	dir, sess, groups := workerStartRig(t, w)
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}
	err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, "")
	if err == nil || err.Error() != bindWaitTimeoutText || groups() != 0 {
		t.Fatalf("uncertain launch: error %v and %d groups, want the timeout and none", err, groups())
	}
}

func TestWorkerStartStopsWaitingWhenTheLaunchFailsMidWait(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	w := launchingRecord("ws_ab12cd34ef56ab06")
	dir, sess, groups := workerStartRig(t, w)
	f.onSleep = func(sleeps int) {
		if sleeps != 3 {
			return
		}
		// The dispatcher exits before it joins, and the reconcile clears its terminal.
		cur, err := workspaces.LoadIn(dir, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		cur.DispatcherTerminal, cur.DispatcherStage = "", ""
		if err := workspaces.SaveIn(dir, cur); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: &stderr}
	if err := MakeGroup(c, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
		t.Fatal(err)
	}
	if groups() != 1 || f.sleeps != 3 || !strings.HasPrefix(stderr.String(), notRunningWarning) {
		t.Fatalf("%d group requests after %d sleeps, stderr %q; want 1 after 3 with a warning", groups(), f.sleeps, stderr.String())
	}
}

func TestWorkerStartWaitEndsWhenTheContextEnds(t *testing.T) {
	f := &fakeBindClock{now: time.Unix(1000, 0)}
	useFakeBindClock(t, f)
	dir, sess, groups := workerStartRig(t, launchingRecord("ws_ab12cd34ef56ab07"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onSleep = func(sleeps int) {
		if sleeps == 2 {
			cancel()
		}
	}
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}
	err := MakeGroup(c, ctx, 1, "work", sess, harnessrt.Identity{Name: "Codex"}, "")
	if !errors.Is(err, context.Canceled) || groups() != 0 || f.sleeps != 2 {
		t.Fatalf("error %v, %d groups after %d sleeps; want context.Canceled, none, after 2", err, groups(), f.sleeps)
	}
	// The start prints this error as is, so it must say which step failed.
	if err.Error() != "no session group: context canceled" {
		t.Fatalf("error %q, want %q", err.Error(), "no session group: context canceled")
	}
}

func TestBindWaitSleepReturnsAtOnceWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := workspaces.BindWaitSleep(ctx, time.Hour)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("sleep on an ended context returned %v after %v, want context.Canceled at once", err, time.Since(start))
	}
	if err := workspaces.BindWaitSleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("a short sleep returned %v, want nil", err)
	}
}

// plainDaemon answers the walkie protocol from a table, so a test can describe a daemon
// that is not this release: one without the creation guard, or one that is blocked.
type plainDaemon struct {
	status  daemonapi.Response
	answer  func(r wire.Request) daemonapi.Response
	mkgroup int
	// photos is every group icon a start asked for, in order.
	photos []struct{ harness, group string }
}

func (d *plainDaemon) reply(r wire.Request) daemonapi.Response {
	if d.answer != nil {
		return d.answer(r)
	}
	switch r.Cmd {
	case "status":
		return d.status
	case "mkgroup":
		return daemonapi.Response{OK: true, ID: "120363000000000001@g.us", Attempt: "gc_1"}
	case "groupregistered":
		return daemonapi.Response{OK: true}
	case "invitelink":
		return daemonapi.Response{OK: true, ID: "https://chat.whatsapp.com/X"}
	}
	return daemonapi.Response{OK: true}
}

func servePlain(t *testing.T, d *plainDaemon) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "meow.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				dec := json.NewDecoder(bufio.NewReader(conn))
				for {
					var r wire.Request
					if err := dec.Decode(&r); err != nil {
						return
					}
					resp := d.reply(r)
					if r.Cmd == "mkgroup" || r.Cmd == "mkcommunity" {
						d.mkgroup++
					}
					if r.Cmd == "groupphoto" {
						d.photos = append(d.photos, struct{ harness, group string }{r.Parts["harness"], r.To})
					}
					json.NewEncoder(conn).Encode(resp)
				}
			}(conn)
		}
	}()
	return dir
}

// clearHarnessEnv drops every harness variable the shells of this machine may carry, so a
// test only sees what it sets itself.
func clearHarnessEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"WALKIE_HARNESS", "CODEX_THREAD_ID", "CODEX_SESSION_ID",
		"PI_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_SESSION_ID",
		"OPENCODE_SESSION_ID",
		// A Herdr app terminal sets this, and a start inside one asks hc about it.
		"HC_TERMINAL_ID",
		// A walkie-managed shell exports its own launch claim, which the start guard
		// would read as the test's. Drop it, so every test starts a session of its own.
		"WALKIE_GROUP", "WALKIE_LAUNCH", "WALKIE_WORKSPACE",
	} {
		t.Setenv(k, "")
	}
}
