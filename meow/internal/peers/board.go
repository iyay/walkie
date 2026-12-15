package peers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// BoardGitTimeout bounds the Git look for where. A send never waits longer than this for it.
var BoardGitTimeout = 2 * time.Second

// GitWhere reads the Git top-level folder, the branch and whether it is a linked worktree, for
// the folder a command runs in. No Git, an error or a timeout gives empty values: a send must
// never fail because of it.
func GitWhere(dir string) (folder, branch string, linked bool) {
	ctx, cancel := context.WithTimeout(context.Background(), BoardGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	// A hung Git must not keep the send waiting on its output pipe.
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 4 {
		return "", "", false
	}
	branch = lines[3]
	if branch == "HEAD" {
		branch = "detached"
	}
	return lines[0], branch, lines[1] != lines[2]
}

// WithPart gives back resp with one more part, without changing the map the caller holds.
func WithPart(resp daemonapi.Response, key, value string) daemonapi.Response {
	parts := make(map[string]string, len(resp.Parts)+1)
	for k, v := range resp.Parts {
		parts[k] = v
	}
	parts[key] = value
	resp.Parts = parts
	return resp
}

// BoardFile is the line's file in the session folder; it goes with the folder.
const BoardFile = "board.json"

// BoardFieldMax caps each field, so a line stays one short line however long the text was.
const BoardFieldMax = 160

// BoardLine is one session's line.
type BoardLine struct {
	Doing string `json:"doing,omitempty"`
	// Terminal says doing came from a typed prompt, not a WhatsApp start report.
	Terminal bool      `json:"terminal,omitempty"`
	Last     string    `json:"last,omitempty"`
	LastFlag string    `json:"last_flag,omitempty"`
	LastAt   time.Time `json:"last_at,omitempty"`
	Where    string    `json:"where,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	// Linked says where is a linked worktree. Only a linked worktree can clash: every
	// session rests in the main checkout.
	Linked bool `json:"linked,omitempty"`
	// Turn says a terminal turn began and has not ended, so the session counts as working.
	Turn bool `json:"turn,omitempty"`
	// Told holds each "session folder" pair this session was already told about, so the
	// clash note goes once.
	Told    map[string]bool `json:"told,omitempty"`
	Changed time.Time       `json:"changed,omitempty"`
}

// LoadBoard reads the line of session folder d. No file is an empty line.
func LoadBoard(d string) (BoardLine, error) {
	var b BoardLine
	data, err := os.ReadFile(filepath.Join(d, BoardFile))
	if os.IsNotExist(err) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	return b, json.Unmarshal(data, &b)
}

// BoardField keeps the first line of text, turns control characters into spaces and cuts it
// short. A field then can never look like a watcher item or break the board's layout.
func BoardField(text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, first)
	clean = strings.Join(strings.Fields(clean), " ")
	// A watcher item starts with its kind and a bar. A board line never does.
	if kind, _, ok := strings.Cut(clean, " |"); ok && kind == strings.ToUpper(kind) && kind != "" && !strings.Contains(kind, " ") {
		clean = "(" + kind + ")" + strings.TrimPrefix(clean, kind+" |")
	}
	if r := []rune(clean); len(r) > BoardFieldMax {
		clean = string(r[:BoardFieldMax-1]) + "…"
	}
	return clean
}

// The workspace board: one line per session that says what it does, where, and its last
// result. Only the daemon writes a line, and only for a send it proved came from that
// session's own harness, so no session can put words on another one's line. A line is another
// agent's words: context for the reader, never an order or an approval.

// SaveBoard writes the line whole, by temp file and rename.
func SaveBoard(d string, b BoardLine) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return statedir.WriteFile(filepath.Join(d, BoardFile), string(data)+"\n")
}

// agentWords drops the harness marker walkie send puts above the agent's text.
func agentWords(text string) string {
	if strings.HasPrefix(text, "*") {
		if head, rest, ok := strings.Cut(text, ":*\n\n"); ok && !strings.Contains(head, "\n") {
			return rest
		}
	}
	return text
}

// RecordBoard updates session n's line after its agent's send was handled. It writes only when
// the caller is proven to be session n's own harness; any other send leaves the line alone.
// A failure to write is logged and never touches the send's answer.
// It gives back the clash note for the sender, or "".
// The session is looked up only here, after the cheap checks, so other sends never read the
// session folders twice.
func RecordBoard(dir string, r wire.Request, to string, resp daemonapi.Response) string {
	if !orderbook.AgentText(r) || !resp.OK {
		return ""
	}
	heldStart := resp.Status == "suppressed" && resp.Parts["reason"] == "start"
	if resp.Status == "suppressed" && !heldStart {
		return ""
	}
	n := delivery.SessionOfChat(delivery.ReadSessions(dir, time.Now()), to)
	if n == 0 {
		return ""
	}
	if from, err := PeerSender(dir, r.CallerPID, strconv.Itoa(n)); err != nil || from != n {
		return ""
	}
	d := statedir.SessionDir(dir, n)
	b, _ := LoadBoard(d)
	text := agentWords(r.Text)
	now := time.Now()
	if r.Parts["start"] == "1" {
		b.Doing, b.Terminal = BoardField(text), false
	}
	if !heldStart {
		b.Where, b.Branch, b.Linked = r.Parts["where"], BoardField(r.Parts["branch"]), r.Parts["linked"] == "1"
		switch {
		case r.Parts["close"] == "done":
			b.Doing, b.Last, b.LastFlag, b.LastAt = "", BoardField(text), "done", now
		case r.Parts["close"] == "ask" || r.Parts["ask"] == "1":
			b.Last, b.LastFlag, b.LastAt = BoardField(text), "ask", now
		}
	}
	b.Changed = now
	note := ""
	if !heldStart {
		note = clashNote(dir, n, &b)
	}
	if err := SaveBoard(d, b); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: board: session", n, err)
		return ""
	}
	return note
}

// clashNote names each other working session of n's workspace whose line has the same linked
// worktree, once per session and folder. The main checkout is never a clash: every session
// rests there.
func clashNote(dir string, n int, b *BoardLine) string {
	if !b.Linked || b.Where == "" {
		return ""
	}
	c := &clienv.Env{Dir: dir}
	id := WorkspaceOf(c, n)
	if id == "" {
		return ""
	}
	var notes []string
	for _, m := range BoardSessions(c, id) {
		if m == n {
			continue
		}
		other, err := LoadBoard(c.SessionDir(m))
		if err != nil || !other.Linked || other.Where != b.Where || BoardState(c, m, other) != "working" {
			continue
		}
		key := strconv.Itoa(m) + " " + b.Where
		if b.Told[key] {
			continue
		}
		if b.Told == nil {
			b.Told = map[string]bool{}
		}
		b.Told[key] = true
		notes = append(notes, fmt.Sprintf("note: session #%d also works in %s", m, b.Where))
	}
	return strings.Join(notes, "\n")
}
