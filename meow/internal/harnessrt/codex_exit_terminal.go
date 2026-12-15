package harnessrt

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

func CodexExitMarker(id string) string { return "walkie exit pending: " + id }

type codexExitTurn struct {
	ID       string
	Complete bool
	Final    string
}

// Read the bound rollout, not a model-request hook: one turn can make many requests.
func ReadCodexExitTurn(path string) (codexExitTurn, error) {
	var turn codexExitTurn
	st, err := os.Lstat(path)
	if err != nil {
		return turn, err
	}
	if !st.Mode().IsRegular() {
		return turn, errors.New("Codex rollout is not a plain file")
	}
	f, err := os.Open(path)
	if err != nil {
		return turn, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 4096), 16<<20)
	for scan.Scan() {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Type  string `json:"type"`
				Turn  string `json:"turn_id"`
				Final string `json:"last_agent_message"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil || event.Type == "" {
			return turn, errors.New("Codex rollout has an incomplete event")
		}
		if event.Type != "event_msg" {
			continue
		}
		switch event.Payload.Type {
		case "task_started":
			turn = codexExitTurn{ID: event.Payload.Turn}
		case "task_complete":
			if turn.ID != "" && turn.ID == event.Payload.Turn {
				turn.Complete = true
				turn.Final = event.Payload.Final
			}
		case "turn_aborted":
			turn.Complete = false
		}
	}
	if err := scan.Err(); err != nil {
		return turn, err
	}
	if turn.ID == "" {
		return turn, errors.New("Codex rollout has no whole-turn evidence")
	}
	return turn, nil
}

// The final marker also ties the visible CLI to this request. A writer lock survives /new.
func CodexExitScreenReady(vt, id, draft string) bool {
	lines := terminals.ScreenTailLines(vt)
	marker, prompt := -1, -1
	for i, l := range lines {
		if strings.TrimSpace(l.Full) == "• "+CodexExitMarker(id) {
			marker = i
		}
	}
	// The prompt glyph sits at the start of its line. Codex indents every draft line after the
	// first, so a draft line that starts with the glyph is never taken for the prompt; it then
	// sits between the prompt and the footer and fails the footer check below.
	for i, l := range lines {
		if strings.HasPrefix(l.Full, "›") {
			prompt = i
		}
	}
	if marker < 0 || prompt <= marker || prompt+1 >= len(lines) {
		return false
	}
	if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[prompt].Text), "›")) != draft {
		return false
	}

	// Every line below the prompt must belong to the captured Codex footer. A second
	// draft line or a shell prompt after a suspended CLI must never count as idle.
	footer := strings.TrimSpace(lines[prompt+1].Full)
	if !strings.HasPrefix(footer, "GPT-") || !strings.Contains(footer, " · ") {
		return false
	}
	for _, line := range lines[prompt+2:] {
		if !strings.HasPrefix(strings.TrimSpace(line.Full), "← for agents · ") {
			return false
		}
	}
	for i, l := range lines {
		text := strings.ToLower(l.Full)
		if i > marker && (strings.Contains(text, "esc to interrupt") || strings.Contains(text, "background terminal running") || strings.Contains(text, "enter select") || strings.Contains(text, "select model")) {
			return false
		}
	}

	return true
}

type CodexExitTarget struct {
	Binding string               `json:"binding"`
	Session int                  `json:"session"`
	Thread  string               `json:"thread"`
	Home    string               `json:"home"`
	Group   string               `json:"group"`
	Owner   ownership.Record     `json:"owner"`
	Pane    terminals.PaneRecord `json:"pane"`
	Rollout string               `json:"rollout"`
	Turn    string               `json:"turn"`
}

func CodexCLICommand(command string) bool {
	words := strings.Fields(command)
	if len(words) == 0 || filepath.Base(words[0]) != "codex" {
		return false
	}
	for _, word := range words[1:] {
		if word == "app-server" || word == "app" || word == "--remote" || strings.HasPrefix(word, "--remote=") {
			return false
		}
	}
	return true
}

func (target CodexExitTarget) Owned(ctx context.Context, run terminals.TermRun) error {
	alive, why := ownership.State(target.Owner)
	if !alive || why != "" {
		return errors.New("Codex CLI process identity changed")
	}
	_, command, ok := ownership.Tree().Look(target.Owner.Pid)
	if !ok || !CodexCLICommand(command) {
		return errors.New("Codex CLI was replaced")
	}
	for _, pid := range terminals.PanePIDs(ctx, run, target.Pane) {
		if pid > 0 && terminals.RunsBelow(target.Owner.Pid, pid) {
			return nil
		}
	}
	return errors.New("Codex terminal ownership changed")
}

func (target CodexExitTarget) Ready(ctx context.Context, run terminals.TermRun, id, draft string) error {
	if err := target.Owned(ctx, run); err != nil {
		return err
	}
	turn, err := ReadCodexExitTurn(target.Rollout)
	if err != nil {
		return err
	}
	if turn.ID != target.Turn || !turn.Complete || turn.Final != CodexExitMarker(id) {
		return errors.New("the requested Codex turn has not finished with its exit marker")
	}
	screen, err := terminals.PaneCapture(ctx, run, target.Pane)
	if err != nil {
		return err
	}
	if !CodexExitScreenReady(screen, id, draft) {
		return errors.New("Codex does not show this exit's idle prompt")
	}
	return nil
}

// A fresh capture confirms the text before Enter; a delay alone never proves readiness.
func (target CodexExitTarget) Quit(ctx context.Context, run terminals.TermRun, id string) error {
	if err := target.Ready(ctx, run, id, ""); err != nil {
		return err
	}
	if err := target.send(ctx, run, true); err != nil {
		return err
	}
	timer := time.NewTimer(400 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	if err := target.Ready(ctx, run, id, "/quit"); err != nil {
		return err
	}
	return target.send(ctx, run, false)
}

func (target CodexExitTarget) send(ctx context.Context, run terminals.TermRun, text bool) error {
	if err := target.Owned(ctx, run); err != nil {
		return err
	}
	switch target.Pane.Backend {
	case "tmux":
		args := []string{"send-keys", "-t", target.Pane.Pane}
		if text {
			args = append(args, "-l", "--", "/quit")
		} else {
			args = append(args, "Enter")
		}
		_, err := terminals.TmuxResult(ctx, run, target.Pane.Socket, "", args...)
		return err
	case "rex":
		pane := target.Pane
		terminal := &terminals.RexTerm{Run: run}
		place := workspaces.TerminalPlace{Backend: "rex", Container: pane.Session, Socket: pane.Socket, Program: pane.Program}
		args := []string{"send", "-s", pane.Session, "-b", pane.Pane, "--", "/quit"}
		if !text {
			args = []string{"send-key", "-s", pane.Session, "-b", pane.Pane, "enter"}
		}
		_, err := terminal.Rex(ctx, place, args...)
		return err
	}
	return errors.New("unsupported Codex exit terminal")
}

func (target CodexExitTarget) MatchesSession(dir string) bool {
	return target.MatchesFolder((&clienv.Env{Dir: dir}).SessionDir(target.Session))
}
func (target CodexExitTarget) MatchesFolder(d string) bool {
	id, ok := clienv.FolderIdentity(d)
	if !ok || target.Binding != fmt.Sprintf("%d:%d", id.Dev, id.Ino) {
		return false
	}
	owner, ok := ownership.SessionHarnessPID(d)
	if !ok || owner != target.Owner {
		return false
	}
	pane, ok := terminals.SessionPane(d)
	return ok && pane == target.Pane && strings.TrimSpace(statedir.SessionFile(d, "harness")) == "Codex" && strings.TrimSpace(statedir.SessionFile(d, "harness-id")) == target.Thread && strings.TrimSpace(statedir.SessionFile(d, "group")) == target.Group && strings.TrimSpace(statedir.SessionFile(d, "codex-home")) == target.Home
}
