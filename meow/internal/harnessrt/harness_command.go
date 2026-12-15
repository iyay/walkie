package harnessrt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
)

// CommandAdapter hands a reply to a harness through a command that harness owns. Its output
// is the evidence, not its exit status: codex queue 0.164.0 reports a failed handoff as an
// "Error: failed to queue ..." line on stderr, so the text decides before the status does.
type CommandAdapter struct {
	Dir string
	// Name is the harness this adapter speaks for, for the record.
	Name string
	// Run executes the command and returns its combined output.
	Run func(ctx context.Context, args ...string) (string, error)
}

// Admit queues the reply in the harness's own queue.
func (a CommandAdapter) Admit(ctx context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
	return a.AdmitCarrying(ctx, item, rec, nil)
}

// CarriesQuiet is true: each reply is one queue call, and so one message.
func (CommandAdapter) CarriesQuiet() bool { return true }

// AdmitCarrying queues the reply with lines added after its own, all in one queue call.
func (a CommandAdapter) AdmitCarrying(ctx context.Context, item delivery.Routed, rec delivery.Record, lines []string) (delivery.Admission, error) {
	ctx, cancel := context.WithTimeout(ctx, HarnessTimeout)
	defer cancel()
	// The prompt names WhatsApp and the session, so the agent answers in the group and not in
	// the terminal. One --message=<text> argument, so the text is never read as a flag.
	message := fmt.Sprintf("WhatsApp, walkie session #%d:\n%s", rec.Session, harnesskit.ReplyLine(item, rec))
	if len(item.Members) > 0 && len(message) > delivery.MaxRecordBytes {
		if a.Dir == "" || rec.Session < 1 || rec.Session > statedir.MaxSession {
			return delivery.AdmissionQueued, fmt.Errorf("cannot save package: missing or invalid session state")
		}
		if err := delivery.CheckSourceID(rec.Source); err != nil {
			return delivery.AdmissionQueued, err
		}
		path, err := filepath.Abs(filepath.Join(statedir.SessionDir(a.Dir, rec.Session), "packages", rec.Source+".txt"))
		if err != nil {
			return delivery.AdmissionQueued, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return delivery.AdmissionQueued, err
		}
		if err := statedir.WriteFileSynced(path, []byte(rec.Text)); err != nil {
			return delivery.AdmissionQueued, err
		}
		// Keep one order below the OS argument limit without dropping any package content.
		rec.Text = fmt.Sprintf("Held package file: %q. Read the complete file before acting. It contains the ordered messages and their owner or forwarded-reference labels.", path)
		message = fmt.Sprintf("WhatsApp, walkie session #%d:\n%s", rec.Session, harnesskit.ReplyLine(item, rec))
	}
	message = strings.Join(append([]string{message}, lines...), "\n")
	out, err := a.Run(ctx, "queue", "--thread", rec.HarnessID, "--message="+message)
	// A refusal is text: the harness says it could not queue the message.
	if line := RefusalLine(out); line != "" {
		return delivery.AdmissionQueued, errors.New(line)
	}
	// A program that never started cannot have taken the reply, so the next watch may try
	// it again.
	if errors.Is(err, ErrNotStarted) {
		return delivery.AdmissionQueued, fmt.Errorf("%s queue: %v", a.Name, err)
	}
	if err != nil {
		// No answer, a timeout or a killed process: the reply may or may not have landed.
		return delivery.AdmissionUncertain, fmt.Errorf("%s queue: %v", a.Name, err)
	}
	return delivery.AdmissionConfirmed, nil
}

// RunHarnessCommand runs one harness command and returns its combined output.
func RunHarnessCommand(ctx context.Context, args ...string) (string, error) {
	return RunCommandEnv(ctx, nil, args...)
}
