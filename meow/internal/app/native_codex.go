package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// A phone group that asks for "codex app" gets a new thread in the workspace's Codex app. The
// probe of 2026-11-05 showed the way: a short-lived codex app-server makes the thread, one first
// turn makes Codex save it, the app opens that exact thread, and codex queue hands it the start
// that binds it to the group. The thread's own walkie start is the proof; no exit status is.

// rpcConn is one JSON-RPC line stream to an app-server.
type rpcConn interface {
	Send(v any) error
	Recv() (json.RawMessage, error)
	Close() error
}

// codexReadyText is the first turn. It only asks for a reply: a lasting instruction here would
// still bind the thread when the real start arrives.
const codexReadyText = "Reply with the single word READY."

// startCodexAppServer runs codex app-server in the project folder with the source's Codex home.
// A var, so a test replays the protocol instead.
var startCodexAppServer = func(ctx context.Context, home, dir string) (rpcConn, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server")
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CODEX_HOME=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "CODEX_HOME="+home)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &procConn{cmd: cmd, in: in, out: bufio.NewScanner(out)}, nil
}

// procConn is the app-server child: one JSON object per line each way.
type procConn struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Scanner
}

func (p *procConn) Send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = p.in.Write(append(data, '\n'))
	return err
}

func (p *procConn) Recv() (json.RawMessage, error) {
	if !p.out.Scan() {
		if err := p.out.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	return json.RawMessage(append([]byte(nil), p.out.Bytes()...)), nil
}

// Close ends only this bootstrap's own process.
func (p *procConn) Close() error {
	p.in.Close()
	if p.cmd.Process != nil {
		p.cmd.Process.Kill()
	}
	p.cmd.Wait()
	return nil
}

// rpcCall sends one request and reads until its answer. Notifications on the way are skipped.
func rpcCall(conn rpcConn, id int, method string, params any) (json.RawMessage, error) {
	if err := conn.Send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	for {
		raw, err := conn.Recv()
		if err != nil {
			return nil, fmt.Errorf("%s: the app-server closed: %v", method, err)
		}
		var msg struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &msg) != nil || msg.ID == nil || *msg.ID != id {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, msg.Error.Message)
		}
		return msg.Result, nil
	}
}

// waitTurn reads until the thread's turn ends and says whether it completed.
func waitTurn(conn rpcConn, thread string) error {
	for {
		raw, err := conn.Recv()
		if err != nil {
			return fmt.Errorf("the first turn: the app-server closed: %v", err)
		}
		var msg struct {
			Method string `json:"method"`
			Params struct {
				ThreadID string `json:"threadId"`
				Turn     struct {
					Status string `json:"status"`
				} `json:"turn"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &msg) != nil || msg.Method != "turn/completed" || msg.Params.ThreadID != thread {
			continue
		}
		if msg.Params.Turn.Status != "completed" {
			return fmt.Errorf("the first turn %s; check the Codex app, it may ask to trust the folder", msg.Params.Turn.Status)
		}
		return nil
	}
}

// codexBootstrap makes the thread and its first turn, and returns the thread id as soon as the
// app-server names one, so the caller can keep it even when the turn then fails.
func codexBootstrap(ctx context.Context, home, dir string, keep func(thread string) error) (string, error) {
	conn, err := startCodexAppServer(ctx, home, dir)
	if err != nil {
		return "", fmt.Errorf("cannot start codex app-server: %w", err)
	}
	defer conn.Close()
	if _, err := rpcCall(conn, 1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "walkie", "version": "1"}}); err != nil {
		return "", err
	}
	if err := conn.Send(map[string]any{"method": "initialized"}); err != nil {
		return "", err
	}
	// Only the folder: the thread keeps the app's own model, sandbox and approval settings.
	result, err := rpcCall(conn, 2, "thread/start", map[string]any{"cwd": dir})
	if err != nil {
		return "", err
	}
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal(result, &started) != nil || !harnesskit.CodexThreadID.MatchString(started.Thread.ID) {
		return "", errors.New("thread/start named no thread")
	}
	thread := started.Thread.ID
	if err := keep(thread); err != nil {
		return thread, err
	}
	if _, err := rpcCall(conn, 3, "turn/start", map[string]any{"threadId": thread, "input": []map[string]string{{"type": "text", "text": codexReadyText}}}); err != nil {
		return thread, err
	}
	return thread, waitTurn(conn, thread)
}

// launchNativeCodex spends the group's claim on one new thread in the workspace's Codex app.
// Before a thread id exists, a failure gives the claim back for another try. After it, the id is
// kept and the launch never runs again, since a retry could put a second thread in the group.
func (s *server) launchNativeCodex(ctx context.Context, p chatgroups.PendingGroup, owner func(int) harnessrt.OwnerLive) error {
	claimed, err := s.claimNativeLaunch(p.Group, p.Launch, "Codex", owner)
	if err != nil {
		return err
	}
	native := *claimed.Native
	giveBack := func(err error) error {
		s.updateClaim(claimed, func(cur *chatgroups.PendingGroup) { cur.Native = nil })
		return err
	}
	if st, err := os.Stat(native.App.Path); err != nil || !st.IsDir() {
		return giveBack(fmt.Errorf("the Codex app %s is not installed", native.App.Path))
	}
	home := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(s.dir, native.Source), "codex-home"))
	if home == "" {
		return giveBack(fmt.Errorf("session #%d has no Codex home on record", native.Source))
	}
	w, err := workspaces.LoadIn(s.dir, claimed.Workspace)
	if err != nil {
		return giveBack(err)
	}
	bootCtx, cancel := context.WithTimeout(ctx, harnessrt.CodexBootstrapTimeout)
	defer cancel()
	thread, err := codexBootstrap(bootCtx, home, w.Root, func(thread string) error {
		if !s.noteNativeEvidence(claimed, "thread:"+thread, false) {
			return errors.New("the group's claim changed while the thread was made")
		}
		return nil
	})
	if thread == "" {
		if err == nil {
			err = errors.New("thread/start named no thread")
		}
		return giveBack(err)
	}
	dead := func(err error) error {
		s.noteNativeEvidence(claimed, "", true)
		// The thread exists, so the group must never get a second one on a retry.
		return fmt.Errorf("%w: Codex thread %s: %v", terminals.ErrUncertain, thread, err)
	}
	if err != nil {
		return dead(err)
	}
	if err := harnessrt.OpenNativeURL(ctx, native.App.Path, "codex://threads/"+thread); err != nil {
		return dead(fmt.Errorf("the Codex app did not open it: %v", err))
	}
	start := fmt.Sprintf("Run walkie start --harness Codex --harness-id \"$CODEX_THREAD_ID\" --model \"<actual model> · <actual thinking level>\" --launch %s/%s with $walkie, then follow its skill for this session.", claimed.Group, claimed.Launch)
	if err := harnessrt.QueueCodexThread(ctx, home, thread, start); err != nil {
		return dead(fmt.Errorf("codex queue: %v", err))
	}
	s.markNativeHandoff(claimed)
	return nil
}
