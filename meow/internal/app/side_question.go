package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"walkie/internal/brief"
	"walkie/internal/harnesskit"
	"walkie/internal/installer"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// sideQuestionLimit is how long one copy may take. An answer takes seconds, so after this the
// copy hangs.
const sideQuestionLimit = 2 * time.Minute

// sideQuestionFile is in the session folder while a question runs. It holds the chat and the id of
// the user's message, one per line, for the next daemon if this one stops before the answer.
const sideQuestionFile = "btw"

// The parts that carry the user's own message with an answer, so an answer that waits in the
// outbox, even over a restart, still quotes it.
const (
	quoteIDPart   = "quote-id"
	quoteTextPart = "quote-text"
)

// sideQuestions holds what the daemon keeps for /btw.
type sideQuestions struct {
	// runs lets one question run at a time per session.
	runs  lifecycle.Runs
	limit time.Duration // sideQuestionLimit, or less in a test

	mu   sync.Mutex
	lost []orderbook.ReactJob // the 💭 marks a stopped daemon left, taken off once WhatsApp is up
}

func (q *sideQuestions) addLost(mark orderbook.ReactJob) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.lost = append(q.lost, mark)
}

// takeLost hands each lost mark out once.
func (q *sideQuestions) takeLost() []orderbook.ReactJob {
	q.mu.Lock()
	defer q.mu.Unlock()
	lost := q.lost
	q.lost = nil
	return lost
}

// sideQuestionWord is the question of a /btw message, and whether the message is one. It needs
// its slash, since many normal messages start with btw.
func sideQuestionWord(m wire.InMsg) (string, bool) {
	if !typedAlone(m) {
		return "", false
	}
	text := strings.TrimSpace(m.Text)
	end := strings.IndexFunc(text, unicode.IsSpace)
	if end < 0 {
		end = len(text)
	}
	return strings.TrimSpace(text[end:]), strings.EqualFold(text[:end], "/btw")
}

// catchSideQuestion answers a /btw for session n from a copy of its conversation, or says why it
// cannot. The copy works in the background: the agent and the next messages do not wait for it.
func (s *server) catchSideQuestion(n int, m wire.InMsg, question string) {
	refuse := func(why string) { s.background(func() { s.groupNote(m.Chat, "/btw: "+why) }) }
	harness := installer.CanonicalHarness(strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(s.dir, n), "harness")))
	switch {
	case harness != "Claude Code":
		refuse("not yet for " + brief.OrUnknown(harness))
	case question == "":
		refuse(`write the question after the word, like "/btw which branch is this on?"`)
	case !s.side.runs.Begin(n):
		refuse("still answering the last one; send this again after it.")
	default:
		// Counted, so a daemon that stops waits until the copy is ended.
		s.posts.Add(1)
		s.background(func() {
			defer s.posts.Done()
			defer s.side.runs.End(n)
			s.answerSideQuestion(n, m, question)
		})
	}
}

// answerSideQuestion asks the copy and sends what comes of it as a reply to the question. The
// question never keeps its 💭: it becomes a ✅, or goes away when there is no answer.
func (s *server) answerSideQuestion(n int, m wire.InMsg, question string) {
	d := statedir.SessionDir(s.dir, n)
	record := filepath.Join(d, sideQuestionFile)
	if err := statedir.WriteFile(record, m.Chat+"\n"+m.ID+"\n"); err != nil {
		// Only the word about a restart is lost with it, so the question still goes on.
		fmt.Fprintln(os.Stderr, "walkie: side question:", err)
	}
	s.react(m.Chat, m.ID, orderbook.ThinkingEmoji)
	ctx, cancel := context.WithTimeout(context.Background(), s.side.limit)
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-s.quit:
			stop(errDaemonStops)
		case <-ctx.Done():
		}
	}()
	answer, err := askSession(ctx, d, question)
	if errors.Is(err, errDaemonStops) {
		// The record stays, so the next daemon tells the group.
		return
	}
	text, mark := cutToLimit("*btw:* "+answer), orderbook.CloseEmojis["done"]
	if err != nil {
		text, mark = "/btw: "+sideQuestionFailure(err), orderbook.NoEmoji
	}
	r := s.handle(wire.Request{Cmd: "send", To: m.Chat, Text: text, Parts: map[string]string{
		quoteIDPart: m.ID, quoteTextPart: orderbook.QuoteText(m.Text),
	}})
	if !r.OK {
		// Nothing was said, so a ✅ would be a lie.
		fmt.Fprintln(os.Stderr, "walkie: side question answer:", brief.Line(r.Error))
		mark = orderbook.NoEmoji
	}
	// Move keeps the closing mark out of the hourly cap, or an answered question could look open.
	s.queueReaction(orderbook.ReactJob{Chat: m.Chat, Target: m.ID, Emoji: mark, Move: true})
	dropSideQuestionRecord(record)
}

// Why a question gets no answer, apart from what claude itself says.
var (
	errNoConversation   = errors.New("this session has no conversation yet")
	errConversationGone = errors.New("walkie cannot find this session's conversation")
	errDaemonStops      = errors.New("the daemon stops")
)

// askSession asks a copy of the conversation the Claude Code session in folder d has open.
func askSession(ctx context.Context, d, question string) (string, error) {
	read := func(name string) string { return strings.TrimSpace(statedir.SessionFile(d, name)) }
	id := read("harness-id")
	if id == "" {
		return "", errNoConversation
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	// Looked up here, so the user reads walkie's plain words and not the ones claude has for it. Glob
	// fails only on an id that is no file name, and such an id has no file either.
	if found, _ := filepath.Glob(harnesskit.HistoryPattern(home, "Claude Code", id, "")); len(found) == 0 {
		return "", errConversationGone
	}
	return launcher.AskCopy(ctx, launcher.SideQuestion{ID: id, Dir: read("start-dir"), Path: read("path"), Question: question})
}

// sideQuestionFailure is what the user reads when there is no answer.
func sideQuestionFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("no answer in %d minutes, so walkie stopped it.", int(sideQuestionLimit/time.Minute))
	case errors.Is(err, errNoConversation), errors.Is(err, errConversationGone), errors.Is(err, launcher.ErrNoClaude):
		return err.Error() + "."
	}
	return "could not answer: " + err.Error()
}

// cutToLimit is text with its end left out when WhatsApp would not take it whole.
func cutToLimit(text string) string {
	if utf8.RuneCountInString(text) <= wire.MaxText {
		return text
	}
	return string([]rune(text)[:wire.MaxText-1]) + "…"
}

// sideQuestionQuote is the quote an answer to a /btw carries: the user's own message.
func sideQuestionQuote(sender string, r wire.Request) (wire.QuoteRef, bool) {
	id := r.Parts[quoteIDPart]
	return wire.QuoteRef{ID: id, Text: r.Parts[quoteTextPart], Sender: sender}, id != ""
}

// tellLostSideQuestions runs once when the daemon starts, before any message comes in. Each
// question the last daemon left without an answer gets a word in its group.
func (s *server) tellLostSideQuestions() {
	// Glob fails only on a bad pattern, and this one is fixed.
	records, _ := filepath.Glob(filepath.Join(s.dir, "sessions", "*", sideQuestionFile))
	for _, record := range records {
		data, err := os.ReadFile(record)
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: lost side question:", err)
			continue
		}
		if chat, id, ok := strings.Cut(strings.TrimSpace(string(data)), "\n"); ok {
			s.queueNotice(chat, "/btw: walkie restarted before the answer came; send the question again.", time.Now())
			s.side.addLost(orderbook.ReactJob{Chat: chat, Target: id, Emoji: orderbook.NoEmoji, Move: true})
		}
		dropSideQuestionRecord(record)
	}
}

// clearLostSideQuestions takes the 💭 off the questions tellLostSideQuestions found. It runs each
// time WhatsApp connects, since a reaction cannot go before that, and does its work once.
func (s *server) clearLostSideQuestions() {
	for _, mark := range s.side.takeLost() {
		s.queueReaction(mark)
	}
}

// dropSideQuestionRecord removes the file of a question that needs no more words. The session
// folder may be gone by now, and the file with it.
func dropSideQuestionRecord(record string) {
	if err := os.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "walkie: side question:", err)
	}
}
