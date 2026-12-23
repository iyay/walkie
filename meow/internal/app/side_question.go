package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"walkie/internal/brief"
	"walkie/internal/delivery"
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

// The parts of a reply to a /btw, and to a ! command. They are saved with it in the outbox, so a
// reply that waits, even over a restart, still quotes the question and still closes its mark.
const (
	sideQuestionIDPart   = "btw-id"
	sideQuestionTextPart = "btw-text" // what the quote shows; no quote without it
	sideQuestionMarkPart = "btw-mark" // what takes the place of the 💭 once the reply is there
)

// sideQuestions holds what the daemon keeps for /btw.
type sideQuestions struct {
	// runs lets one question run at a time per session.
	runs  lifecycle.Runs
	limit time.Duration // sideQuestionLimit, or less in a test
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

// statusWord says whether a message is a bare "?".
func statusWord(m wire.InMsg) bool {
	return typedAlone(m) && strings.TrimSpace(m.Text) == "?"
}

// canCopy says whether a copy of this harness's conversation can answer. So far only a copy of a
// Claude Code conversation was seen to answer.
func canCopy(harness string) bool { return harness == "Claude Code" }

// catchStatusQuestion answers a bare "?" as if the user had typed "/btw status". Where no copy can
// answer, it leaves the "?" to the agent.
func (s *server) catchStatusQuestion(n int, m wire.InMsg) bool {
	if !canCopy(harnessOf(s.dir, n)) {
		return false
	}
	s.mu.Lock()
	account, _ := s.wa.Self()
	s.mu.Unlock()
	// This "?" is never routed, so nothing else keeps the status tip from a user who knows it.
	delivery.NoteOnboardingUse(s.dir, account, "status")
	s.catchSideQuestion(n, m, "status")
	return true
}

// harnessOf is the harness session n runs, by its full name. dir is the state folder.
func harnessOf(dir string, n int) string {
	return installer.CanonicalHarness(strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, n), "harness")))
}

// catchSideQuestion answers a /btw for session n from a copy of its conversation, or says why it
// cannot. The copy works in the background: the agent and the next messages do not wait for it.
func (s *server) catchSideQuestion(n int, m wire.InMsg, question string) {
	refuse := func(why string) { s.replyToSideQuestion(m.Chat, "/btw: "+why, nil) }
	harness := harnessOf(s.dir, n)
	switch {
	case !canCopy(harness):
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
	parts := map[string]string{sideQuestionIDPart: m.ID, sideQuestionTextPart: orderbook.QuoteText(m.Text), sideQuestionMarkPart: mark}
	if !s.replyToSideQuestion(m.Chat, text, parts) {
		// The outbox is full or cannot be written. The record stays, so the next daemon tells the group.
		s.queueReaction(orderbook.ReactJob{Chat: m.Chat, Target: m.ID, Emoji: orderbook.NoEmoji, Move: true})
		return
	}
	dropSideQuestionRecord(record)
}

// replyToSideQuestion hands a reply to the outbox and says whether it is safe there. A direct send
// would lose it when WhatsApp is down for a moment; the outbox waits and tries again.
func (s *server) replyToSideQuestion(chat, text string, parts map[string]string) bool {
	if err := s.queueOwnText(chat, text, parts, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: side question reply:", err)
		return false
	}
	return true
}

// closeSideQuestion puts mark where the 💭 of a question is, once its reply left the outbox. It does
// nothing for any other item. Move keeps the mark out of the hourly cap, or an answered question
// could look open.
func (s *server) closeSideQuestion(it delivery.OutboxItem, mark string) {
	if id := it.Req.Parts[sideQuestionIDPart]; id != "" {
		s.queueReaction(orderbook.ReactJob{Chat: it.Req.To, Target: id, Emoji: mark, Move: true})
	}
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
	return harnesskit.CutRunes(text, wire.MaxText-1) + "…"
}

// sideQuestionQuote is the quote an answer to a /btw carries: the user's own message.
func sideQuestionQuote(sender string, r wire.Request) (wire.QuoteRef, bool) {
	text := r.Parts[sideQuestionTextPart]
	return wire.QuoteRef{ID: r.Parts[sideQuestionIDPart], Text: text, Sender: sender}, text != ""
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
			lost := map[string]string{sideQuestionIDPart: id, sideQuestionMarkPart: orderbook.NoEmoji}
			if !s.replyToSideQuestion(chat, "/btw: walkie restarted before the answer came; send the question again.", lost) {
				continue
			}
		}
		dropSideQuestionRecord(record)
	}
}

// dropSideQuestionRecord removes the file of a question that needs no more words. The session
// folder may be gone by now, and the file with it.
func dropSideQuestionRecord(record string) {
	if err := os.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "walkie: side question:", err)
	}
}
