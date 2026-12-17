package peers

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// boardHookWait bounds how long a hook waits for the daemon, so a hung daemon never holds up
// the harness.
const boardHookWait = 2 * time.Second

// askBoard sends one board request and waits at most boardHookWait (or the Env's HookWait,
// when it sets one) for the answer.
func askBoard(c *clienv.Env, r wire.Request) (daemonapi.Response, error) {
	wait := boardHookWait
	if c.HookWait > 0 {
		wait = c.HookWait
	}
	conn, err := net.DialTimeout("unix", c.Socket(), wait)
	if err != nil {
		return daemonapi.Response{}, daemonapi.ErrNoDaemon
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(wait))
	if err := json.NewEncoder(conn).Encode(r); err != nil {
		return daemonapi.Response{}, err
	}
	var resp daemonapi.Response
	err = json.NewDecoder(conn).Decode(&resp)
	return resp, err
}

// boardRequest builds the request that sets session n's line: a turn with doing from folder
// dir, or the end of the turn.
func boardRequest(n int, doing, dir string, idle bool) wire.Request {
	r := wire.Request{Cmd: "boardturn", To: strconv.Itoa(n), Parts: map[string]string{}}
	if idle {
		r.Parts["idle"] = "1"
		return r
	}
	r.Parts["doing"] = doing
	folder, branch, linked := GitWhere(dir)
	r.Parts["where"], r.Parts["branch"] = folder, branch
	if linked {
		r.Parts["linked"] = "1"
	}
	return r
}

// BoardPrompt puts a prompt the user typed in the terminal on the board. A task notification,
// a slash command and an empty prompt are not work the user gave, so they set nothing. It
// prints nothing and never fails: it runs inside the harness's prompt hook.
func BoardPrompt(c *clienv.Env, sessionID, prompt, cwd string) {
	text := strings.TrimSpace(prompt)
	if text == "" || strings.HasPrefix(text, "/") || strings.Contains(text, "<task-notification>") {
		return
	}
	n := clienv.BoundSession(c, sessionID)
	if n == 0 || WorkspaceOf(c, n) == "" {
		return
	}
	_, _ = askBoard(c, boardRequest(n, text, cwd, false))
}

// BoardStop ends a terminal turn from the stop hook. Silent, like BoardPrompt.
func BoardStop(c *clienv.Env, sessionID string) {
	n := clienv.BoundSession(c, sessionID)
	if n == 0 || WorkspaceOf(c, n) == "" {
		return
	}
	_, _ = askBoard(c, boardRequest(n, "", "", true))
}

// TurnEnd tells the daemon that session n's Claude Code turn really ended, from the Stop hook
// of conversation sessionID. The daemon then gives the answers that waited for the turn end
// their ✅. Silent and bounded like BoardStop: a daemon that is down or hangs never holds up
// the stop.
func TurnEnd(c *clienv.Env, n int, sessionID string) {
	_, _ = askBoard(c, wire.Request{Cmd: "turnend", To: strconv.Itoa(n), Parts: map[string]string{"session": sessionID}})
}

// Terminal work reaches the board without a WhatsApp send: a typed prompt starts a turn and
// the stop ends it. The daemon sets the line only for a caller proven to be that session's
// harness, the same proof a send needs.

// BoardTurn is the daemon request: Parts "doing" starts a turn with that text, "idle" ends it.
func BoardTurn(dir string, r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(r.To)
	if err != nil || !statedir.SessionNumber.MatchString(r.To) {
		return daemonapi.Fail("board needs a session number")
	}
	if from, err := PeerSender(dir, r.CallerPID, r.To); err != nil || from != n {
		return daemonapi.Fail("only session #" + r.To + "'s own harness may set its board line")
	}
	d := statedir.SessionDir(dir, n)
	b, err := LoadBoard(d)
	if err != nil {
		return daemonapi.Fail("cannot read the board line: " + brief.Line(err.Error()))
	}
	if r.Parts["idle"] == "1" {
		if !b.Turn {
			return daemonapi.Response{OK: true}
		}
		b.Turn = false
	} else {
		doing := BoardField(r.Parts["doing"])
		if doing == "" {
			return daemonapi.Fail("board --doing needs some text")
		}
		b.Doing, b.Terminal, b.Turn = doing, true, true
		b.Where, b.Branch, b.Linked = r.Parts["where"], BoardField(r.Parts["branch"]), r.Parts["linked"] == "1"
	}
	b.Changed = time.Now()
	if err := SaveBoard(d, b); err != nil {
		return daemonapi.Fail("cannot write the board line: " + brief.Line(err.Error()))
	}
	return daemonapi.Response{OK: true}
}
