package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/peers"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// A peer item is one agent talking to another inside the same workspace. It is context for the
// receiving agent, never the user: it cannot answer a permission question, approve a push or a
// deletion, or change what the user asked. The sender is the session whose harness process is
// the caller or sits above it, as the kernel reports; a name in the request only picks between
// sessions that one process owns. Both ends must record the same workspace.

// peerTextLimit is the longest peer message kept: long instructions belong in a file, and a
// queue line must stay one line.
const peerTextLimit = 4000

// peerSend records one peer item on its recipient's queue. It is the only way an agent reaches
// another agent, so every check lives here: both sessions exist, both name the same workspace,
// and neither is the other.
func (s *server) peerSend(ctx context.Context, r wire.Request) daemonapi.Response {
	if len(r.Parts["from"]) > 4 {
		return daemonapi.Fail("a session number is not a path")
	}
	from, err := peers.PeerSender(s.dir, r.CallerPID, strings.TrimSpace(r.Parts["from"]))
	if err != nil {
		return daemonapi.Fail(err.Error())
	}
	to, err := strconv.Atoi(strings.TrimSpace(r.To))
	if err != nil || to <= 0 {
		return daemonapi.Fail("peer needs the receiving session number")
	}
	if from == to {
		return daemonapi.Fail("a session cannot message itself")
	}
	if len(r.To) > 4 {
		return daemonapi.Fail("a session number is not a path")
	}
	// A relay names a user's order by its id, and its text is only an optional note.
	orderID, relay := r.Parts["order"]
	text := strings.TrimSpace(r.Text)
	if text == "" && !relay {
		return daemonapi.Fail("peer needs a message")
	}
	if len(text) > peerTextLimit && relay {
		return daemonapi.Fail(fmt.Sprintf("peer note is over %d bytes", peerTextLimit))
	}
	if len(text) > peerTextLimit {
		return daemonapi.Fail(fmt.Sprintf("peer message is over %d bytes", peerTextLimit))
	}
	sendDir := filepath.Join(s.dir, "sessions", strconv.Itoa(from))
	takeDir := filepath.Join(s.dir, "sessions", strconv.Itoa(to))
	sendWS := strings.TrimSpace(statedir.SessionFile(sendDir, workspaces.File))
	takeWS := strings.TrimSpace(statedir.SessionFile(takeDir, workspaces.File))
	if sendWS == "" || takeWS == "" {
		return daemonapi.Fail("peer needs two sessions bound to a workspace")
	}
	if sendWS != takeWS {
		return daemonapi.Fail("peer target is in another workspace")
	}
	// The recipient's group is what makes it a real session a watcher reads; without it the item
	// would sit in a folder nobody reads.
	takeGroup := strings.TrimSpace(statedir.SessionFile(takeDir, "group"))
	if takeGroup == "" {
		return daemonapi.Fail("peer target has no group")
	}
	// The mark is read only after every check above, so a quiet message is never a way around one.
	_, quiet := r.Parts["fyi"]
	if relay && quiet {
		return daemonapi.Fail("peer --fyi cannot go with --order")
	}
	if relay {
		return s.relayOrder(ctx, relayAsk{from: from, to: to, workspace: sendWS, group: takeGroup, order: orderID, note: text})
	}
	item := delivery.Routed{
		N:             to,
		Kind:          peers.KindPeer,
		ID:            fmt.Sprintf("peer-%d-%d", from, time.Now().UnixNano()),
		Time:          time.Now().Unix(),
		Text:          text,
		PeerSource:    from,
		PeerWorkspace: sendWS,
		Quiet:         quiet,
	}
	if err := s.q.AppendPeer(s.dir, item); err != nil {
		return daemonapi.Fail("cannot record the peer message: " + err.Error())
	}
	// A paused recipient stays paused: the item waits in its queue, and nothing wakes it.
	return daemonapi.Response{OK: true, ID: item.ID}
}
