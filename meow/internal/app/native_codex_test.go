package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// fakeAppServer replays what the Codex app-server answered in the bootstrap probe. Each request
// gets the scripted answer for its method; a turn/start is followed by its completion.
type fakeAppServer struct {
	mu       sync.Mutex
	sent     []map[string]any
	inbox    []json.RawMessage
	answers  map[string]string // method to a result JSON, or "error:<text>"
	turnEnd  string            // status of the readiness turn
	closed   bool
	closeEOF bool // the socket closes right after initialize
}

func (f *fakeAppServer) Send(v any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, _ := json.Marshal(v)
	var msg map[string]any
	json.Unmarshal(data, &msg)
	f.sent = append(f.sent, msg)
	method, _ := msg["method"].(string)
	id, hasID := msg["id"]
	if !hasID {
		return nil
	}
	answer := f.answers[method]
	idText, _ := json.Marshal(id)
	if text, ok := strings.CutPrefix(answer, "error:"); ok {
		f.inbox = append(f.inbox, json.RawMessage(`{"id":`+string(idText)+`,"error":{"code":-1,"message":"`+text+`"}}`))
		return nil
	}
	f.inbox = append(f.inbox, json.RawMessage(`{"id":`+string(idText)+`,"result":`+answer+`}`))
	if method == "turn/start" {
		f.inbox = append(f.inbox, json.RawMessage(`{"method":"turn/completed","params":{"threadId":"019a-thread","turn":{"id":"t1","items":[],"status":"`+f.turnEnd+`"}}}`))
	}
	return nil
}

func (f *fakeAppServer) Recv() (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closeEOF && len(f.sent) > 1 {
		return nil, io.EOF
	}
	if len(f.inbox) == 0 {
		return nil, io.EOF
	}
	next := f.inbox[0]
	f.inbox = f.inbox[1:]
	return next, nil
}

func (f *fakeAppServer) Close() error { f.closed = true; return nil }

func (f *fakeAppServer) methods() []string {
	var out []string
	for _, m := range f.sent {
		if s, ok := m["method"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// codexRig is the claim rig with a Codex app source, and fakes for the app-server, the app
// opener and codex queue.
type codexRig struct {
	s      *server
	dir    string
	w      workspaces.Workspace
	p      chatgroups.PendingGroup
	server *fakeAppServer
	opened []string
	queued []string
	home   string
}

func newCodexRig(t *testing.T) *codexRig {
	t.Helper()
	s, _, dir, w := adoptRig(t)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, "")
	chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID})
	p, _ := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{})
	home := t.TempDir()
	d := statedir.SessionDir(dir, 3)
	os.MkdirAll(d, 0o700)
	for name, data := range map[string]string{"harness": "Codex", "harness-id": "thread-src", workspaces.File: w.ID, "group": "120363000000000093@g.us", "codex-home": home} {
		statedir.WriteFile(filepath.Join(d, name), data+"\n")
	}
	app := harnessrt.NativeApp{BundleID: "com.openai.codex", Path: t.TempDir()}
	if _, _, err := harnessrt.RegisterNativeOrigin(dir, w.ID, "Codex", app, 3, "thread-src", false); err != nil {
		t.Fatal(err)
	}
	r := &codexRig{s: s, dir: dir, w: w, p: p, home: home, server: &fakeAppServer{turnEnd: "completed", answers: map[string]string{
		"initialize":   `{"codexHome":"x","platformFamily":"unix","platformOs":"macos","userAgent":"probe"}`,
		"thread/start": `{"thread":{"id":"019a-thread","cwd":"` + w.Root + `"}}`,
		"turn/start":   `{"turn":{"id":"t1","items":[],"status":"inProgress"}}`,
	}}}
	oldStart, oldOpen, oldQueue := startCodexAppServer, harnessrt.OpenNativeURL, harnessrt.QueueCodexThread
	t.Cleanup(func() {
		startCodexAppServer, harnessrt.OpenNativeURL, harnessrt.QueueCodexThread = oldStart, oldOpen, oldQueue
	})
	startCodexAppServer = func(_ context.Context, gotHome, dir string) (rpcConn, error) {
		if gotHome != home || dir != w.Root {
			return nil, errors.New("wrong home or folder")
		}
		return r.server, nil
	}
	harnessrt.OpenNativeURL = func(_ context.Context, appPath, url string) error {
		if appPath != app.Path {
			return errors.New("wrong app")
		}
		r.opened = append(r.opened, url)
		return nil
	}
	harnessrt.QueueCodexThread = func(_ context.Context, gotHome, thread, message string) error {
		r.queued = append(r.queued, thread+" "+message)
		return nil
	}
	return r
}

// A good launch makes the thread, proves it with one readiness turn, closes its own app-server,
// opens that exact thread in the registered app and queues the child's start with the claim.
func TestNativeAppCodexLaunchesAndHandsOff(t *testing.T) {
	r := newCodexRig(t)
	if err := r.s.launchNativeCodex(context.Background(), r.p, alive); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.server.methods(), ","); got != "initialize,initialized,thread/start,turn/start" {
		t.Fatalf("methods %s", got)
	}
	// The thread asks for no instructions, sandbox or approval change that would outlive the probe.
	start := r.server.sent[2]["params"].(map[string]any)
	if len(start) != 1 || start["cwd"] != r.w.Root {
		t.Fatalf("thread/start params %v", start)
	}
	if !r.server.closed {
		t.Fatal("bootstrap app-server left running")
	}
	if len(r.opened) != 1 || r.opened[0] != "codex://threads/019a-thread" {
		t.Fatalf("opened %v", r.opened)
	}
	if len(r.queued) != 1 || !strings.HasPrefix(r.queued[0], "019a-thread ") || !strings.Contains(r.queued[0], "--launch "+adoptGroup+"/"+r.p.Launch) {
		t.Fatalf("queued %v", r.queued)
	}
	cur, _ := chatgroups.LoadPendingGroup(r.dir, adoptGroup)
	if cur.Native == nil || cur.Native.Evidence != "thread:019a-thread" || cur.Native.Stage != nativeCreated || cur.Dead {
		t.Fatalf("pending %+v", cur.Native)
	}
}

// Anything that fails stays pending with its reason and no CLI or second conversation. A failure
// once a thread id exists marks the launch dead with that id kept, so nothing makes another.
func TestNativeAppCodexFailuresStayPending(t *testing.T) {
	cases := map[string]struct {
		change  func(r *codexRig)
		dead    bool
		opened  bool
		message string
	}{
		"api error":       {func(r *codexRig) { r.server.answers["thread/start"] = "error:not signed in" }, false, false, "not signed in"},
		"empty thread id": {func(r *codexRig) { r.server.answers["thread/start"] = `{"thread":{"id":""}}` }, false, false, "no thread"},
		"closed socket":   {func(r *codexRig) { r.server.closeEOF = true }, false, false, "closed"},
		"denied trust":    {func(r *codexRig) { r.server.turnEnd = "failed" }, true, false, "failed"},
		"missing app": {func(r *codexRig) {
			reg, _ := harnessrt.LoadNativeRegistration(r.dir, r.w.ID, "Codex")
			os.RemoveAll(reg.App.Path)
		}, false, false, "not installed"},
		"app does not open": {func(r *codexRig) {
			harnessrt.OpenNativeURL = func(context.Context, string, string) error { return errors.New("no app") }
		}, true, false, "no app"},
		"uncertain queue": {func(r *codexRig) {
			harnessrt.QueueCodexThread = func(context.Context, string, string, string) error { return errors.New("queue said nothing") }
		}, true, true, "queue said nothing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newCodexRig(t)
			tc.change(r)
			err := r.s.launchNativeCodex(context.Background(), r.p, alive)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error %v, want %q", err, tc.message)
			}
			cur, _ := chatgroups.LoadPendingGroup(r.dir, adoptGroup)
			if cur.Dead != tc.dead {
				t.Fatalf("dead %v, want %v (%+v)", cur.Dead, tc.dead, cur.Native)
			}
			if tc.dead && (cur.Native == nil || cur.Native.Evidence != "thread:019a-thread") {
				t.Fatalf("evidence not kept: %+v", cur.Native)
			}
			if (len(r.opened) > 0) != tc.opened {
				t.Fatalf("opened %v", r.opened)
			}
		})
	}
}

// The Codex child's grace counts from the queued start, not from before the bootstrap.
func TestNativeAppCodexHandoffStartsTheChildGrace(t *testing.T) {
	r := newCodexRig(t)
	stale := time.Now().Add(-2 * time.Minute)
	cur, _ := chatgroups.LoadPendingGroup(r.dir, adoptGroup)
	cur.ClaimedAt = stale
	chatgroups.SavePendingGroup(r.dir, cur)
	if err := r.s.launchNativeCodex(context.Background(), cur, alive); err != nil {
		t.Fatal(err)
	}
	if after, _ := chatgroups.LoadPendingGroup(r.dir, adoptGroup); !after.ClaimedAt.After(stale) {
		t.Fatalf("claimed at %v, want the handoff time", after.ClaimedAt)
	}
}

// An uncertain app launch tells the group to check the app, since there is no terminal.
func TestNativeAppCodexUncertainNoteNamesTheApp(t *testing.T) {
	r := newCodexRig(t)
	r.server.turnEnd = "failed"
	old := nativeOwner
	nativeOwner = func(string) func(int) harnessrt.OwnerLive { return alive }
	t.Cleanup(func() { nativeOwner = old })
	wa := r.s.wa.(*fakeWA)
	r.s.runPendingLaunch(r.p, phonestart.GroupChoice{Harness: "Codex", Terminal: harnesskit.NativeTerminal})
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "Check the Codex app") || strings.Contains(wa.sent[0], "terminal") {
		t.Fatalf("sent %q", wa.sent)
	}
}
