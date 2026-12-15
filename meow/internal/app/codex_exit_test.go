package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

func exitFlowRig(t *testing.T) (*server, *fakeWA, *exitTerminalRig) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	startSession(t, dir, "probe")
	r := exitTerminalTestRig(t, dir)
	s.codexExit.run = r.run
	now := time.Now()
	s.codexExit.now = func() time.Time { return now }
	s.codexExit.wait = func(ctx context.Context, d time.Duration) error { now = now.Add(d); return ctx.Err() }
	return s, wa, r
}

func exitFlowAdmit(t *testing.T, s *server, r *exitTerminalRig) codexExitOperation {
	t.Helper()
	resp := s.handle(wire.Request{Cmd: "codexexit", To: "1", Parts: map[string]string{"thread": "thread-1"}, CallerPID: os.Getpid()})
	if !resp.OK || resp.Status != "pending" {
		t.Fatalf("admission %+v", resp)
	}
	op, err := s.codexExit.store.load(resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The real CLI writes this only after receiving its pending operation ID.
	r.marker = op.ID
	r.screen = strings.ReplaceAll(exitScreens["idle"], exitTestID, op.ID)
	body, err := os.ReadFile(r.rollout)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(r.rollout, []byte(strings.ReplaceAll(string(body), exitTestID, op.ID)), 0600)
	return op
}

func TestCodexExitFlow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*server, *fakeWA, *exitTerminalRig)
		stage  string
		closed bool
		typed  string
	}{
		{"normal", func(_ *server, _ *fakeWA, r *exitTerminalRig) { r.autoExit = true }, "completed", true, "text,enter"},
		{"busy timeout", func(_ *server, _ *fakeWA, r *exitTerminalRig) { r.screen = exitScreens["tool"] }, "failed", false, ""},
		{"cleanup failure", func(s *server, wa *fakeWA, _ *exitTerminalRig) { breakParkedList(t, s.dir); wa.leaveErr = true }, "failed", false, ""},
		{"uncertain text", func(_ *server, _ *fakeWA, r *exitTerminalRig) { r.failText = true }, "uncertain", true, "text"},
		{"uncertain enter", func(_ *server, _ *fakeWA, r *exitTerminalRig) { r.failEnter = true }, "uncertain", true, "text,enter"},
		{"quit timeout", func(*server, *fakeWA, *exitTerminalRig) {}, "uncertain", true, "text,enter"},
		{"replaced process", func(_ *server, _ *fakeWA, r *exitTerminalRig) { delete(r.procs, r.owner.Pid) }, "failed", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, r := exitFlowRig(t)
			op := exitFlowAdmit(t, s, r)
			tc.change(s, wa, r)
			if !newCLI(r.dir).SessionExists(1) {
				t.Fatal("admission closed the session")
			}
			s.codexExit.process(context.Background(), op.ID)
			got, err := s.codexExit.store.load(op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Stage != tc.stage || strings.Join(r.typed, ",") != tc.typed {
				t.Fatalf("operation %+v, typed %v", got, r.typed)
			}
			if exists := newCLI(r.dir).SessionExists(1); exists == tc.closed {
				t.Fatalf("session exists=%v, closed=%v", exists, tc.closed)
			}
			if got.Stage == "completed" && len(parkedIDs(t, r.dir)) != 1 {
				t.Fatalf("cleanup did not park the group: %v", parkedIDs(t, r.dir))
			}
		})
	}
}

func TestCodexExitFlowRefusesForeignCaller(t *testing.T) {
	s, _, r := exitFlowRig(t)
	for _, req := range []wire.Request{
		{Cmd: "codexexit", To: "1", Parts: map[string]string{"thread": "foreign"}, CallerPID: os.Getpid()},
		{Cmd: "codexexit", To: "1", Parts: map[string]string{"thread": "thread-1"}, CallerPID: 1},
		{Cmd: "codexexit", To: "../1", Parts: map[string]string{"thread": "thread-1"}, CallerPID: os.Getpid()},
	} {
		if resp := s.handle(req); resp.OK {
			t.Fatalf("accepted %+v", req)
		}
	}
	if !newCLI(r.dir).SessionExists(1) || len(r.typed) > 0 {
		t.Fatal("refusal mutated a session")
	}
}

func TestCodexExitFlowReusedBinding(t *testing.T) {
	s, wa, r := exitFlowRig(t)
	op := exitFlowAdmit(t, s, r)
	old := r.session + "-old"
	os.Rename(r.session, old)
	os.Mkdir(r.session, 0700)
	entries, _ := os.ReadDir(old)
	for _, entry := range entries {
		if !entry.IsDir() {
			b, _ := os.ReadFile(filepath.Join(old, entry.Name()))
			os.WriteFile(filepath.Join(r.session, entry.Name()), b, 0600)
		}
	}
	s.codexExit.process(context.Background(), op.ID)
	got, _ := s.codexExit.store.load(op.ID)
	if got.Stage != "failed" || !newCLI(r.dir).SessionExists(1) || len(wa.left) > 0 || len(r.typed) > 0 {
		t.Fatalf("replacement affected: %+v", got)
	}
}

func TestCodexExitFlowRecovery(t *testing.T) {
	for _, tc := range []struct {
		stage string
		gone  bool
		want  string
	}{{"closing", false, "uncertain"}, {"closed", false, "uncertain"}, {"quitting", false, "uncertain"}, {"quitting", true, "completed"}} {
		t.Run(tc.stage+tc.want, func(t *testing.T) {
			s, _, r := exitFlowRig(t)
			op := exitFlowAdmit(t, s, r)
			for _, edge := range [][2]string{{"pending", "closing"}, {"closing", "closed"}, {"closed", "quitting"}} {
				s.codexExit.store.move(op.ID, edge[0], edge[1], "")
				if edge[1] == tc.stage {
					break
				}
			}
			if tc.gone {
				delete(r.procs, r.owner.Pid)
			}
			next := newCodexExitCoordinator(r.dir, s.quit)
			next.run = r.run
			if err := next.recover(); err != nil {
				t.Fatal(err)
			}
			got, err := next.store.load(op.ID)
			if err != nil || got.Stage != tc.want || len(r.typed) > 0 {
				t.Fatalf("recovery %+v %v typed %v", got, err, r.typed)
			}
		})
	}
}

func TestCodexExitFlowPendingRecoveryAndDuplicates(t *testing.T) {
	s, _, r := exitFlowRig(t)
	op := exitFlowAdmit(t, s, r)
	r.autoExit = true
	next := newCodexExitCoordinator(r.dir, s.quit)
	next.run = r.run
	// Recovery keeps the original deadline and uses the saved operation, not a new request.
	if err := next.recover(); err != nil {
		t.Fatal(err)
	}
	done := next.start(op.ID)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("recovery did not finish")
	}
	got, err := next.store.load(op.ID)
	if err != nil || got.Stage != "completed" || got.Deadline != op.Deadline || strings.Join(r.typed, ",") != "text,enter" {
		t.Fatalf("recovery %+v %v typed %v", got, err, r.typed)
	}
}

func TestCodexExitFlowWaitDoesNotBlockDaemon(t *testing.T) {
	s, _, r := exitFlowRig(t)
	op := exitFlowAdmit(t, s, r)
	entered, release := make(chan struct{}), make(chan struct{})
	r.screen = exitScreens["busy"]
	s.codexExit.wait = func(ctx context.Context, _ time.Duration) error {
		close(entered)
		<-release
		return errors.New("probe stopped")
	}
	done := s.codexExit.start(op.ID)
	<-entered
	status := make(chan daemonapi.Response, 1)
	go func() { status <- s.handle(wire.Request{Cmd: "status"}) }()
	select {
	case got := <-status:
		if !got.OK {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("exit wait blocked daemon")
	}
	duplicate := s.codexExit.start(op.ID)
	if duplicate != done {
		t.Fatal("duplicate worker started")
	}
	close(release)
	<-done
}

func TestCodexExitFlowStatusAfterCleanup(t *testing.T) {
	s, _, r := exitFlowRig(t)
	op := exitFlowAdmit(t, s, r)
	r.autoExit = true
	s.codexExit.process(context.Background(), op.ID)
	resp := s.handle(wire.Request{Cmd: "codexexitstatus", To: op.ID})
	if !resp.OK || resp.Status != "completed" || !strings.Contains(resp.Text, "codex resume thread-1") {
		b, _ := json.Marshal(resp)
		t.Fatal(string(b))
	}
}

func TestCodexExitFlowRecoveryKeepsAnActiveWorker(t *testing.T) {
	s, _, r := exitFlowRig(t)
	op := exitFlowAdmit(t, s, r)
	entered, release := make(chan struct{}), make(chan struct{})
	s.codexExit.wait = func(context.Context, time.Duration) error {
		close(entered)
		<-release
		return errors.New("confirmation stopped")
	}
	done := s.codexExit.start(op.ID)
	<-entered
	err := s.codexExit.recover()
	got, readErr := s.codexExit.store.load(op.ID)
	close(release)
	<-done
	if err != nil || readErr != nil || got.Stage != "quitting" {
		t.Fatalf("recovery changed an active operation: %+v %v %v", got, err, readErr)
	}
}

func TestCodexExitFlowKeepsDraftAndSuspendedSession(t *testing.T) {
	// A draft's second line may itself start with the prompt glyph. It must never pass as the
	// prompt, or the worker would end the session and lose the draft.
	drafts := map[string]string{
		"multiline draft":        "\n  unfinished user draft",
		"prompt glyph draft":     "\n  ›",
		"prompt glyph with text": "\n  › next part",
	}
	for _, name := range []string{"multiline draft", "prompt glyph draft", "prompt glyph with text", "suspended shell"} {
		t.Run(name, func(t *testing.T) {
			s, wa, r := exitFlowRig(t)
			op := exitFlowAdmit(t, s, r)
			if extra, ok := drafts[name]; ok {
				lines := strings.Split(r.screen, "\n")
				for i := len(lines) - 1; i >= 0; i-- {
					if strings.HasPrefix(strings.TrimSpace(terminals.ParseScreenLine(lines[i]).Full), "›") {
						lines[i] += extra
						break
					}
				}
				r.screen = strings.Join(lines, "\n")
			} else {
				r.screen += "\nzsh: suspended codex --no-daemon --yolo\n❯ "
				parent := 9800100
				p := r.procs[r.owner.Pid]
				p.ppid = parent
				r.procs[r.owner.Pid] = p
				r.procs[parent] = fakeProc{ppid: 1, command: "zsh", start: p.start}
				run := r.run
				s.codexExit.run = func(ctx context.Context, argv []string, dir string) (string, error) {
					if strings.Contains(strings.Join(argv, " "), "display-message") {
						return "9800100", nil
					}
					return run(ctx, argv, dir)
				}
			}
			before := r.screen
			s.codexExit.process(context.Background(), op.ID)
			got, _ := s.codexExit.store.load(op.ID)
			if got.Stage != "failed" || !newCLI(r.dir).SessionExists(1) || len(wa.left) > 0 || len(r.typed) > 0 || r.screen != before {
				t.Fatalf("unsafe readiness changed session/draft: stage=%s left=%v typed=%v", got.Stage, wa.left, r.typed)
			}
		})
	}
}
