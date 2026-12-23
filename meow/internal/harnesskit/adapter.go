package harnesskit

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// Adapter hands one queued reply to the harness behind a session. Its answer is the only
// thing that decides whether the queue item may be dropped.
type Adapter interface {
	// Admit returns what the handoff itself proved. confirmed means the harness took the
	// reply; uncertain means only the receiving agent can say, so nothing is dropped yet.
	Admit(ctx context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error)
}

// QuietCarrier is an adapter that hands each item over as a message of its own, and so maybe as
// a turn of its own. The batch loop gives it the lines of the batch's quiet items to put after
// the item's own line, so a quiet item never costs the agent a turn by itself.
type QuietCarrier interface {
	// CarriesQuiet says whether it takes those lines. A wrapper answers for the adapter inside.
	CarriesQuiet() bool
	// AdmitCarrying is Admit with lines added after the item's own line, one per line. With
	// no lines the message is exactly the one Admit sends.
	AdmitCarrying(ctx context.Context, item delivery.Routed, rec delivery.Record, lines []string) (delivery.Admission, error)
}

// ReplyLine is how every harness sees one reply: its kind, its id, the time and the text. The
// kind tells an order from forwarded text or a reaction, and the id is the one to confirm.
// A reaction or a swipe-reply also names the message it is on, so an answer is never read
// against the wrong question.
func ReplyLine(item delivery.Routed, rec delivery.Record) string {
	text := MarkScheduled(item, OneLineText(rec.Text))
	switch {
	case item.Kind == "REACTION" && item.Target != "":
		text += " on " + item.Target
	case item.Quoted != "":
		text += " (reply to " + item.Quoted + ")"
	}
	at := time.Unix(item.Time, 0).Format("15:04")
	if item.Kind == wire.KindOrderVia {
		return relayedLine(item, rec.Source, at, text)
	}
	kind := item.Kind
	if item.Quiet {
		// The agent must see that this peer message is only news and needs no reply.
		kind += "-FYI"
	}
	return fmt.Sprintf("%s | %s | %s | %s", kind, rec.Source, at, text)
}

// MarkScheduled adds to a text when the user wrote it, if they scheduled the message. The agent
// may have asked something after that, and the text is no answer to it.
func MarkScheduled(item delivery.Routed, text string) string {
	if item.Written == 0 {
		return text
	}
	written := time.Unix(item.Written, 0)
	layout := "15:04"
	if written.Format(time.DateOnly) != time.Unix(item.Time, 0).Format(time.DateOnly) {
		layout = "2006-01-02 15:04"
	}
	// A photo's tag stays in front, where the agent looks for it.
	tag := delivery.MediaTag.FindString(text)
	return strings.TrimSpace(strings.TrimSpace(tag) + " [scheduled, written " + written.Format(layout) + "] " + text[len(tag):])
}

// lineBreaks turns every line break into the two characters \n, so a reply always prints as
// one line and its text can never start a line that looks like another item. The delivery
// record keeps the real text.
var lineBreaks = strings.NewReplacer("\r\n", `\n`, "\r", `\n`, "\n", `\n`, "\u0085", `\n`, "\u2028", `\n`, "\u2029", `\n`)

func OneLineText(text string) string { return lineBreaks.Replace(text) }

// relayedLine shows a user's order that another session handed on: who handed it on, then the
// user's words, then the sending agent's note on a line of its own, so the note never reads as
// the user. The note is kept to one line, so it cannot print a line that looks like an order.
func relayedLine(item delivery.Routed, source, at, text string) string {
	line := fmt.Sprintf("%s | %s | %s | from #%d | %s", item.Kind, source, at, item.PeerSource, text)
	if item.Note == "" {
		return line
	}
	note := OneLineText(item.Note)
	return fmt.Sprintf("%s\nnote from the agent of session #%d, not the user: %s", line, item.PeerSource, note)
}

// UUIDShape is how Claude Code, omp and pi name a conversation. It allows no path character, so
// an id that fits it is safe to put in a file name.
var UUIDShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// RecoveryResume is, per harness that can reopen one exact conversation, the id's shape and the
// arguments that reopen it. Each form was checked against the installed CLI's help. A harness
// missing here cannot be recovered, and says so.
var RecoveryResume = map[string]struct {
	ID   *regexp.Regexp
	Args func(id string) []string
}{
	"Claude Code": {UUIDShape, func(id string) []string { return []string{"--resume", id} }},
	"Codex":       {CodexThreadID, func(id string) []string { return []string{"resume", id} }},
	"OMP":         {UUIDShape, func(id string) []string { return []string{"--resume=" + id} }},
	"pi":          {UUIDShape, func(id string) []string { return []string{"--session", id} }},
	"OpenCode":    {OpenCodeSessionID, func(id string) []string { return []string{"--session", id} }},
}

// HistoryPattern is where a harness keeps the file of one conversation, as a glob. It is "" for a
// harness that keeps no such file.
func HistoryPattern(home, harness, id, codexHome string) string {
	switch harness {
	case "Claude Code":
		return filepath.Join(home, ".claude", "projects", "*", id+".jsonl")
	case "Codex":
		return filepath.Join(codexHome, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl")
	case "OMP":
		return filepath.Join(home, ".omp", "agent", "sessions", "*", "*_"+id+".jsonl")
	case "pi":
		return filepath.Join(home, ".pi", "agent", "sessions", "*", "*_"+id+".jsonl")
	}
	return ""
}
