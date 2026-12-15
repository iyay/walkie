package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/terminals"
)

const exitTestID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// Captured from disposable Codex CLI 0.167.0 in tmux, 2026-11-10.
var exitScreens = map[string]string{
	"rex-quit": " \n  \u001b[0m\u001b[38;2;99;168;248m>_ \u001b[0m\u001b[1mOpenAI Codex\u001b[0m\u001b[2m (v0.167.0)\u001b[0m\n     \u001b[0m\u001b[2m/private/tmp/walkie-codex-exit-probe.QstU9Z/rex-cwd\u001b[0m\n\u001b[0m\u001b[2m  permissions: \u001b[0m\u001b[1m\u001b[38;5;5mYOLO mode\u001b[0m\n \n\u001b[0m\u001b[2m  To get started, describe a task or try one of these commands:\u001b[0m\n \n  /init\u001b[0m\u001b[2m - create an AGENTS.md file with instructions for Codex\u001b[0m\n  /status\u001b[0m\u001b[2m - show current session configuration\u001b[0m\n\u001b[2C/permissions\u001b[0m\u001b[2m - choose what Codex is allowed to do\u001b[0m\n\u001b[2C/model\u001b[0m\u001b[2m - choose what model and reasoning effort to use\u001b[0m\n\u001b[2C/review\u001b[0m\u001b[2m - review any changes and find issues\u001b[0m\n\n\u001b[0m\u001b[48;5;8m \u001b[221X\u001b[221C\u001b[0m\n\u001b[0m\u001b[1m\u001b[2m\u001b[48;5;8m› \u001b[0m\u001b[48;5;8mReply exactly: walkie exit pending: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\u001b[152X\u001b[152C\u001b[0m\n\u001b[0m\u001b[48;5;8m \u001b[221X\u001b[221C\u001b[0m\n\n\u001b[0m\u001b[2m• \u001b[0mwalkie\u001b[1Cexit\u001b[1Cpending:\u001b[1Caaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\n\u001b[0m\u001b[2m  Worked for 3s • 21:06                                                                                                                                                                                                       \u001b[0m\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\u001b[0m\u001b[1m\u001b[7m› /quit  \u001b[0m\u001b[7mexit Codex\u001b[0m\u001b[1m\u001b[7m                                                                                                                                                                                                           \u001b[0m\n\n\u001b[0m\u001b[1m›\u001b[1C\u001b[0m/quit\n\n\u001b[2C\u001b[0m\u001b[38;2;246;226;183mGPT-6.1-Sol medium\u001b[1C\u001b[0m·\u001b[1C\u001b[0m\u001b[38;2;171;223;167m/private/tmp/walkie-codex-exit-probe.QstU9Z/rex-cwd\u001b[1C\u001b[0m·\u001b[1C\u001b[0m\u001b[38;2;245;224;220mHandle walkie exit pending\u001b[0m\n",
	"rex":      " \n  \u001b[0m\u001b[38;2;99;168;248m>_ \u001b[0m\u001b[1mOpenAI Codex\u001b[0m\u001b[2m (v0.167.0)\u001b[0m\n     \u001b[0m\u001b[2m/private/tmp/walkie-codex-exit-probe.QstU9Z/rex-cwd\u001b[0m\n\u001b[0m\u001b[2m  permissions: \u001b[0m\u001b[1m\u001b[38;5;5mYOLO mode\u001b[0m\n \n\u001b[0m\u001b[2m  To get started, describe a task or try one of these commands:\u001b[0m\n \n  /init\u001b[0m\u001b[2m - create an AGENTS.md file with instructions for Codex\u001b[0m\n  /status\u001b[0m\u001b[2m - show current session configuration\u001b[0m\n\u001b[2C/permissions\u001b[0m\u001b[2m - choose what Codex is allowed to do\u001b[0m\n\u001b[2C/model\u001b[0m\u001b[2m - choose what model and reasoning effort to use\u001b[0m\n\u001b[2C/review\u001b[0m\u001b[2m - review any changes and find issues\u001b[0m\n\n\u001b[0m\u001b[48;5;8m \u001b[221X\u001b[221C\u001b[0m\n\u001b[0m\u001b[1m\u001b[2m\u001b[48;5;8m› \u001b[0m\u001b[48;5;8mReply exactly: walkie exit pending: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\u001b[152X\u001b[152C\u001b[0m\n\u001b[0m\u001b[48;5;8m \u001b[221X\u001b[221C\u001b[0m\n\n\u001b[0m\u001b[2m• \u001b[0mwalkie\u001b[1Cexit\u001b[1Cpending:\u001b[1Caaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\n\u001b[0m\u001b[2m  Worked for 3s • 21:06                                                                                                                                                                                                       \u001b[0m\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\u001b[0m\u001b[1m›\u001b[1C\u001b[0m\u001b[2mAsk Codex to do anything\u001b[0m\n\n\u001b[2C\u001b[0m\u001b[38;2;246;226;183mGPT-6.1-Sol medium\u001b[1C\u001b[0m·\u001b[1C\u001b[0m\u001b[38;2;171;223;167m/private/tmp/walkie-codex-exit-probe.QstU9Z/rex-cwd\u001b[1C\u001b[0m·\u001b[1C\u001b[0m\u001b[38;2;245;224;220mHandle walkie exit pending\u001b[0m\n\u001b[2C\u001b[0m\u001b[1m←\u001b[1C\u001b[0mfor\u001b[1Cagents\u001b[1C·\u001b[1C\u001b[0m\u001b[1m?\u001b[1C\u001b[0mfor\u001b[1Cshortcuts\u001b[164C⚠\u001b[1C\u001b[0m\u001b[38;2;196;167;103m2 warnings\u001b[1C\u001b[0m·\u001b[1C\u001b[0m\u001b[1mf2\u001b[1C\u001b[0mto\u001b[1Cview\n",
	"idle":     "\n  >_ \u001b[1mOpenAI Codex\u001b[0;2m (v0.167.0)\u001b[0m\n     \u001b[2m/tmp/walkie-codex-exit-probe.QstU9Z/final-cwd\u001b[0m\n\u001b[2m  permissions: \u001b[0;1mYOLO mode\u001b[0m\n\n\n\u001b[1;2m› \u001b[0mReply exactly: walkie exit pending: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\n\n\u001b[2m• \u001b[0mwalkie exit pending: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\u001b[2m  └ \u001b[0;1mTip:\u001b[0m Press tab to queue a message when a task is running; otherwise it sends immediately (except !).\n\n\u001b[2m  Worked for 3s • 21:00\n\u001b[0m\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\u001b[1m›\u001b[0m \u001b[2mAsk Codex to do anything\u001b[0m\n\n  GPT-6.1-Sol medium · /tmp/walkie-codex-exit-probe.QstU9Z/final-cwd · Reply exactly\n  \u001b[1m←\u001b[0m for agents · \u001b[1m?\u001b[0m for shortcuts                                                                        ⚠ 2 warnings · \u001b[1mf2\u001b[0m to view\n",
	"draft":    "\n  >_ \u001b[1mOpenAI Codex\u001b[0;2m (v0.167.0)\u001b[0m\n     \u001b[2m/tmp/walkie-codex-exit-probe.QstU9Z/final-cwd\u001b[0m\n\u001b[2m  permissions: \u001b[0;1mYOLO mode\u001b[0m\n\n\u001b[2m  To get started, describe a task or try one of these commands:\u001b[0m\n\n  /init\u001b[2m - create an AGENTS.md file with instructions for Codex\u001b[0m\n  /status\u001b[2m - show current session configuration\u001b[0m\n  /permissions\u001b[2m - choose what Codex is allowed to do\u001b[0m\n  /model\u001b[2m - choose what model and reasoning effort to use\u001b[0m\n  /review\u001b[2m - review any changes and find issues\u001b[0m\n\n\n\u001b[1;2m› \u001b[0mRun sleep 15 in the shell then reply only done.\n\n\n\u001b[1m•\u001b[0m \u001b[1mRan\u001b[0m sleep 15\n\u001b[2m  └ (no output)\u001b[0m\n\n\u001b[2m• \u001b[0mdone\n\n\u001b[2m  Worked for 21s • 20:55\n\u001b[0m\n\n\u001b[1;2m› \u001b[0mRun sleep 12, then reply only done.\n\n\n\u001b[1m•\u001b[0m \u001b[1mRan\u001b[0m sleep 12\n\u001b[2m  └ (no output)\u001b[0m\n\n\u001b[2m• \u001b[0mdone\n\n\u001b[2m  Worked for 16s • 20:56\n\u001b[0m\n\n\u001b[1m›\u001b[0m draft\n\n  GPT-6.1-Sol medium · /tmp/walkie-codex-exit-probe.QstU9Z/final-cwd · Run shell sleep\n                                                                                                        ⚠ 2 warnings · \u001b[1mf2\u001b[0m to view\n",
	"modal":    "  /permissions\u001b[2m - choose what Codex is allowed to do\u001b[0m\n  /model\u001b[2m - choose what model and reasoning effort to use\u001b[0m\n  /review\u001b[2m - review any changes and find issues\u001b[0m\n\n\n\u001b[1;2m› \u001b[0mRun sleep 15 in the shell then reply only done.\n\n\n\u001b[1m•\u001b[0m \u001b[1mRan\u001b[0m sleep 15\n\u001b[2m  └ (no output)\u001b[0m\n\n\u001b[2m• \u001b[0mdone\n\n\u001b[2m  Worked for 21s • 20:55\n\u001b[0m\n\n\u001b[1;2m› \u001b[0mRun sleep 12, then reply only done.\n\n\n\u001b[1m•\u001b[0m \u001b[1mRan\u001b[0m sleep 12\n\u001b[2m  └ (no output)\u001b[0m\n\n\u001b[2m• \u001b[0mdone\n\n\u001b[2m  Worked for 16s • 20:56\n\u001b[0m\n\n  \u001b[1mSelect Model and Effort\u001b[0m\n\n\n\u001b[1;7m› 1. GPT-6.1-Sol (current)  \u001b[0;7mLatest workhorse model for coding and everyday work.\u001b[1m\n\u001b[0m  2. GPT-6-Astra            \u001b[2mFrontier intelligence for the most demanding work.\u001b[0m\n  3. GPT-6.1 Terra          \u001b[2mGPT-6.1 Terra Codex model.\u001b[0m\n  4. GPT-6-Sol              \u001b[2mPrevious generation workhorse model.\u001b[0m\n  5. GPT-6-Luna             \u001b[2mFast and affordable model for easier tasks.\u001b[0m\n  6. GPT-5.6-Sol            \u001b[2mOlder generation workhorse model.\u001b[0m\n  7. GPT-5.6-Terra          \u001b[2mOlder balanced model for straightforward work.\u001b[0m\n  8. GPT-5.6-Luna           \u001b[2mOlder fast and efficient model.\u001b[0m\n\n  \u001b[1menter\u001b[0;2m select · \u001b[0;1mesc\u001b[0;2m back\n",
	"busy":     "\n  >_ \u001b[1mOpenAI Codex\u001b[0;2m (v0.167.0)\u001b[0m\n     \u001b[2m/tmp/walkie-codex-exit-probe.QstU9Z/final-cwd\u001b[0m\n\u001b[2m  permissions: \u001b[0;1mYOLO mode\u001b[0m\n\n\u001b[2m  To get started, describe a task or try one of these commands:\u001b[0m\n\n  /init\u001b[2m - create an AGENTS.md file with instructions for Codex\u001b[0m\n  /status\u001b[2m - show current session configuration\u001b[0m\n  /permissions\u001b[2m - choose what Codex is allowed to do\u001b[0m\n  /model\u001b[2m - choose what model and reasoning effort to use\u001b[0m\n  /review\u001b[2m - review any changes and find issues\u001b[0m\n\n\n\u001b[1;2m› \u001b[0mRun sleep 15 in the shell then reply only done.\n\n\n\u001b[1m•\u001b[0m \u001b[1mRan\u001b[0m sleep 15\n\u001b[2m  └ (no output)\u001b[0m\n\n\u001b[2m• \u001b[0mdone\n\n\u001b[2m  Worked for 21s • 20:55\n\u001b[0m\n\n\u001b[1;2m› \u001b[0mRun sleep 12, then reply only done.\n\n\n\n\n\n\n\nWorking \u001b[2m(0s • \u001b[0;1mesc\u001b[0;2m to interrupt)\u001b[0m\n\n\n\u001b[1m›\u001b[0m \u001b[2mAsk Codex to do anything\u001b[0m\n\n  GPT-6.1-Sol medium · /tmp/walkie-codex-exit-probe.QstU9Z/final-cwd · Run shell sleep\n  \u001b[1m←\u001b[0m for agents · \u001b[1m?\u001b[0m for shortcuts                                                                        ⚠ 2 warnings · \u001b[1mf2\u001b[0m to view\n",
	"tool":     "\n  >_ \u001b[1mOpenAI Codex\u001b[0;2m (v0.167.0)\u001b[0m\n     \u001b[2m/tmp/walkie-codex-exit-probe.QstU9Z/final-cwd\u001b[0m\n\u001b[2m  permissions: \u001b[0;1mYOLO mode\u001b[0m\n\n\u001b[2m  To get started, describe a task or try one of these commands:\u001b[0m\n\n  /init\u001b[2m - create an AGENTS.md file with instructions for Codex\u001b[0m\n  /status\u001b[2m - show current session configuration\u001b[0m\n  /permissions\u001b[2m - choose what Codex is allowed to do\u001b[0m\n  /model\u001b[2m - choose what model and reasoning effort to use\u001b[0m\n  /review\u001b[2m - review any changes and find issues\u001b[0m\n\n\n\u001b[1;2m› \u001b[0mRun sleep 15 in the shell then reply only done.\n\n\n\u001b[1m•\u001b[0m \u001b[1mRan\u001b[0m sleep 15\n\u001b[2m  └ (no output)\u001b[0m\n\n\u001b[2m• \u001b[0mdone\n\n\u001b[2m  Worked for 21s • 20:55\n\u001b[0m\n\n\u001b[1;2m› \u001b[0mRun sleep 12, then reply only done.\n\n\n\n\n\n\n\nWorking \u001b[2m(2s • \u001b[0;1mesc\u001b[0;2m to interrupt) · 1 background terminal running · /ps to view · /stop to close\u001b[0m\n\n\n\u001b[1m›\u001b[0m \u001b[2mAsk Codex to do anything\u001b[0m\n\n  GPT-6.1-Sol medium · /tmp/walkie-codex-exit-probe.QstU9Z/final-cwd · Run shell sleep\n  \u001b[1m←\u001b[0m for agents · \u001b[1m?\u001b[0m for shortcuts                                                                        ⚠ 2 warnings · \u001b[1mf2\u001b[0m to view\n",
	"quit":     "\n  >_ \u001b[1mOpenAI Codex\u001b[0;2m (v0.167.0)\u001b[0m\n     \u001b[2m/tmp/walkie-codex-exit-probe.QstU9Z/final-cwd\u001b[0m\n\u001b[2m  permissions: \u001b[0;1mYOLO mode\u001b[0m\n\n\n\u001b[1;2m› \u001b[0mReply exactly: walkie exit pending: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\n\n\u001b[2m• \u001b[0mwalkie exit pending: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\n\u001b[2m  Worked for 3s • 21:00\n\u001b[0m\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\u001b[1;7m› /quit  \u001b[0;7mexit Codex\u001b[1m\n\u001b[0m\n\u001b[1m›\u001b[0m /quit\n\n  GPT-6.1-Sol medium · /tmp/walkie-codex-exit-probe.QstU9Z/final-cwd · Reply exactly\n\n",
}

func TestCodexExitTerminalScreen(t *testing.T) {
	for _, tc := range []struct {
		name, screen, draft string
		want                bool
	}{
		{"completed marker", exitScreens["idle"], "", true},
		{"Rex capture", exitScreens["rex"], "", true},
		{"Rex quit draft", exitScreens["rex-quit"], "/quit", true},
		{"quit draft", exitScreens["quit"], "/quit", true},
		{"busy", exitScreens["busy"], "", false},
		{"tool running", exitScreens["tool"], "", false},
		{"user draft", exitScreens["draft"], "", false},
		{"modal", exitScreens["modal"], "", false},
		{"empty", "", "", false},
		{"foreign operation", strings.ReplaceAll(exitScreens["idle"], exitTestID, "another-operation"), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := harnessrt.CodexExitScreenReady(tc.screen, exitTestID, tc.draft); got != tc.want {
				t.Fatalf("ready = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexExitTerminalTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	started := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}` + "\n"
	done := `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1","last_agent_message":"walkie exit pending: ` + exitTestID + `"}}` + "\n"
	for _, tc := range []struct {
		name, body string
		complete   bool
	}{
		{"running", started, false}, {"completed", started + done, true},
		{"new turn", started + done + strings.ReplaceAll(started, "turn-1", "turn-2"), false},
		{"abort", started + `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"turn-1"}}` + "\n", false},
		{"wrong completion", started + strings.ReplaceAll(done, "turn-1", "turn-2"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			turn, err := harnessrt.ReadCodexExitTurn(path)
			if err != nil {
				t.Fatal(err)
			}
			if turn.Complete != tc.complete {
				t.Fatalf("turn = %+v", turn)
			}
		})
	}
	for _, body := range []string{"", "null\n", "not json\n", started + "{"} {
		os.WriteFile(path, []byte(body), 0600)
		if _, err := harnessrt.ReadCodexExitTurn(path); err == nil {
			t.Fatalf("accepted incomplete turn %q", body)
		}
	}
}

type exitTerminalRig struct {
	marker                string
	autoExit              bool
	dir, session, rollout string
	owner                 ownership.Record
	procs                 map[int]fakeProc
	pane                  terminals.PaneRecord
	screen                string
	typed                 []string
	failText, failEnter   bool
	replaceOnText         bool
}

func exitTerminalTestRig(t *testing.T, roots ...string) *exitTerminalRig {
	t.Helper()
	r := &exitTerminalRig{dir: t.TempDir(), screen: exitScreens["idle"], pane: terminals.PaneRecord{Backend: "tmux", Pane: "%1"}}
	if len(roots) > 0 {
		r.dir = roots[0]
	}
	r.session = filepath.Join(r.dir, "sessions", "1")
	os.MkdirAll(r.session, 0700)
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	r.owner = ownership.Record{Pid: 9800101, Start: at.Unix()}
	r.procs = map[int]fakeProc{r.owner.Pid: {ppid: 1, command: "codex --no-daemon --yolo", start: lstart(at)}}
	r.procs[os.Getpid()] = fakeProc{ppid: r.owner.Pid, command: "walkie", start: lstart(at)}
	useFakeProcs(t, r.procs)
	home := filepath.Join(r.dir, "codex-home")
	r.rollout = filepath.Join(home, "sessions", "2026", "11", "10", "rollout-probe-thread-1.jsonl")
	os.MkdirAll(filepath.Dir(r.rollout), 0700)
	r.complete(t)
	os.MkdirAll(filepath.Join(home, "thread-writer-locks"), 0700)
	f, err := os.OpenFile(filepath.Join(home, "thread-writer-locks", "thread-1.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() })
	owner, _ := json.Marshal(r.owner)
	pane, _ := json.Marshal(r.pane)
	for name, value := range map[string]string{"harness": "Codex", "harness-id": "thread-1", "group": "120363000000000001@g.us", "codex-home": home, "harness-pid": string(owner), "pane": string(pane)} {
		if err := os.WriteFile(filepath.Join(r.session, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *exitTerminalRig) complete(t *testing.T) {
	t.Helper()
	body := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}` + "\n" + `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1","last_agent_message":"walkie exit pending: ` + exitTestID + `"}}` + "\n"
	if err := os.WriteFile(r.rollout, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func (r *exitTerminalRig) run(_ context.Context, argv []string, _ string) (string, error) {
	joined := strings.Join(argv, " ")
	switch {
	case strings.Contains(joined, "block call"):
		return fmt.Sprintf(`{"child":{"pid":%d}}`, r.owner.Pid), nil
	case strings.Contains(joined, "display-message"):
		return strconv.Itoa(r.owner.Pid), nil
	case strings.Contains(joined, "capture"):
		return r.screen, nil
	case strings.Contains(joined, "send-keys") || strings.Contains(joined, " send ") || strings.Contains(joined, " send-key "):
		if strings.Contains(joined, "/quit") {
			r.typed = append(r.typed, "text")
			if r.failText {
				return "", errors.New("uncertain text")
			}
			r.screen = exitScreens["quit"]
			if r.marker != "" {
				r.screen = strings.ReplaceAll(r.screen, exitTestID, r.marker)
			}
			if r.pane.Backend == "rex" {
				r.screen = exitScreens["rex-quit"]
			}
			if r.replaceOnText {
				delete(r.procs, r.owner.Pid)
			}
		} else {
			r.typed = append(r.typed, "enter")
			if r.failEnter {
				return "", errors.New("uncertain Enter")
			}
			if r.autoExit {
				delete(r.procs, r.owner.Pid)
			}
		}
		return "", nil
	}
	return "", fmt.Errorf("unexpected terminal call: %s", joined)
}

func TestCodexExitTerminalTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*exitTerminalRig)
		thread string
		want   bool
	}{
		{"owned CLI", func(*exitTerminalRig) {}, "thread-1", true},
		{"foreign thread", func(*exitTerminalRig) {}, "another-thread", false},
		{"shared server", func(r *exitTerminalRig) {
			p := r.procs[r.owner.Pid]
			p.command = "codex app-server"
			r.procs[r.owner.Pid] = p
		}, "thread-1", false},
		{"remote", func(r *exitTerminalRig) {
			p := r.procs[r.owner.Pid]
			p.command = "codex --remote unix:///tmp/server"
			r.procs[r.owner.Pid] = p
		}, "thread-1", false},
		{"missing owner", func(r *exitTerminalRig) { os.Remove(filepath.Join(r.session, "harness-pid")) }, "thread-1", false},
		{"reused pid", func(r *exitTerminalRig) {
			p := r.procs[r.owner.Pid]
			p.start = lstart(time.Now())
			r.procs[r.owner.Pid] = p
		}, "thread-1", false},
		{"unsupported pane", func(r *exitTerminalRig) {
			os.WriteFile(filepath.Join(r.session, "pane"), []byte(`{"backend":"herdr","pane":"p1"}`), 0600)
		}, "thread-1", false},
		{"ambiguous history", func(r *exitTerminalRig) {
			os.WriteFile(filepath.Join(filepath.Dir(r.rollout), "rollout-other-thread-1.jsonl"), []byte("{}"), 0600)
		}, "thread-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := exitTerminalTestRig(t)
			tc.change(r)
			target, err := codexExitTargetFor(context.Background(), r.dir, 1, tc.thread, r.run)
			if (err == nil) != tc.want {
				t.Fatalf("target %+v error %v", target, err)
			}
		})
	}
}

func TestCodexExitTerminalQuit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*exitTerminalRig)
		want   string
		ok     bool
	}{
		{"normal", func(*exitTerminalRig) {}, "text,enter", true},
		{"text uncertain", func(r *exitTerminalRig) { r.failText = true }, "text", false},
		{"enter uncertain", func(r *exitTerminalRig) { r.failEnter = true }, "text,enter", false},
		{"owner changed after text", func(r *exitTerminalRig) { r.replaceOnText = true }, "text", false},
		{"busy", func(r *exitTerminalRig) {
			r.screen = "• " + harnessrt.CodexExitMarker(exitTestID) + "\n" + exitScreens["tool"]
		}, "", false},
		{"modal", func(r *exitTerminalRig) {
			r.screen = "• " + harnessrt.CodexExitMarker(exitTestID) + "\n" + exitScreens["modal"]
		}, "", false},
		{"draft", func(r *exitTerminalRig) {
			r.screen = "• " + harnessrt.CodexExitMarker(exitTestID) + "\n" + exitScreens["draft"]
		}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := exitTerminalTestRig(t)
			target, err := codexExitTargetFor(context.Background(), r.dir, 1, "thread-1", r.run)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(r)
			err = target.Quit(context.Background(), r.run, exitTestID)
			if (err == nil) != tc.ok || strings.Join(r.typed, ",") != tc.want {
				t.Fatalf("quit %v, typed %v", err, r.typed)
			}
		})
	}
}

func TestCodexExitTerminalRexTransport(t *testing.T) {
	r := exitTerminalTestRig(t)
	r.pane = terminals.PaneRecord{Backend: "rex", Pane: "block:probe", Session: "session:probe", Socket: "unix:///tmp/probe.sock", Program: "/bin/rex"}
	raw, _ := json.Marshal(r.pane)
	os.WriteFile(filepath.Join(r.session, "pane"), raw, 0600)
	r.screen = exitScreens["rex"]
	target, err := codexExitTargetFor(context.Background(), r.dir, 1, "thread-1", r.run)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Quit(context.Background(), r.run, exitTestID); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.typed, ",") != "text,enter" {
		t.Fatal(r.typed)
	}
}
