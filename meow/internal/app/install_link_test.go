package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/installer"
)

// lockedBuffer lets a test read what the wizard wrote while the wizard is still writing.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// linkRig is a wizard that pairs `new`, gets the code C1, and waits for the link. The test
// feeds answers through a pipe, so it decides when a line arrives, and flips the link on.
type linkRig struct {
	t         *testing.T
	rec       *wizardHarness
	out       *lockedBuffer
	in        *io.PipeWriter
	linked    atomic.Bool
	community atomic.Int32
	newCodes  atomic.Int32
	done      chan error
}

// before the wait: all agents, Simple, pairing new, risk yes, the phone, ntfy alerts, apply.
const linkAnswers = "y\n\n1\ny\n62812345678\n1\ny\n"

// lives are the code lifetimes in order, one per code shown; past the list a code lives an
// hour, so it never expires in a test unless asked.
// color turns the accent codes on before the run starts.
func newLinkRig(t *testing.T, communityErr error, next []string, color bool, lives ...time.Duration) *linkRig {
	t.Helper()
	return buildLinkRig(t, communityErr, next, color, false, lives...)
}

// buildLinkRig is newLinkRig with Screen: true makes the wizard clear and redraw like it does
// on a real terminal.
func buildLinkRig(t *testing.T, communityErr error, next []string, color, screen bool, lives ...time.Duration) *linkRig {
	t.Helper()
	return buildLinkRigWith(t, linkAnswers, communityErr, next, color, screen, lives...)
}

// buildLinkRigWith takes the answers before the wait, so a test can pick another layout.
func buildLinkRigWith(t *testing.T, answers string, communityErr error, next []string, color, screen bool, lives ...time.Duration) *linkRig {
	t.Helper()
	pr, pw := io.Pipe()
	out := &lockedBuffer{}
	base := newWizardHarness(t, "")
	h := (&wizardH{home: base.home, in: pr, out: out, dir: base.wizard.StateDir}).wizard()
	r := &linkRig{t: t, rec: h, out: out, in: pw, done: make(chan error, 1)}
	w := h.wizard
	w.StartPairing = func(context.Context, string, string) (installer.PairResult, error) {
		return installer.PairResult{Code: "C1"}, nil
	}
	w.LinkedCheck = func() bool { return r.linked.Load() }
	w.MakeCommunity = func(context.Context) error {
		r.community.Add(1)
		return communityErr
	}
	codes := next
	w.NewCode = func(context.Context, string, string) (installer.PairResult, error) {
		r.newCodes.Add(1)
		if len(codes) == 0 {
			return installer.PairResult{}, nil
		}
		code := codes[0]
		codes = codes[1:]
		return installer.PairResult{Code: code}, nil
	}
	var mu sync.Mutex
	w.CodeLife = func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		if len(lives) == 0 {
			return time.Hour
		}
		life := lives[0]
		lives = lives[1:]
		return life
	}
	w.LinkTick = time.Millisecond
	w.Color, w.Screen = color, screen
	go func() {
		_, err := w.Run(context.Background(), installer.Choices{Custom: true})
		r.done <- err
	}()
	r.send(answers)
	return r
}

func (r *linkRig) send(s string) {
	r.t.Helper()
	if _, err := io.WriteString(r.in, s); err != nil {
		r.t.Fatal(err)
	}
}

func (r *linkRig) await(text string) {
	r.t.Helper()
	waitFor(r.t, "the wizard to print "+text, func() bool { return strings.Contains(r.out.String(), text) })
}

func (r *linkRig) finish() (string, error) {
	r.t.Helper()
	r.in.Close()
	select {
	case err := <-r.done:
		return r.out.String(), err
	case <-time.After(5 * time.Second):
		r.t.Fatalf("the wizard never finished:\n%s", r.out.String())
	}
	return "", nil
}

// Linked while waiting: one Enter goes on, the community is made, and the next answer still
// reaches the next question.
func TestInstallWaitsForTheLink(t *testing.T) {
	r := newLinkRig(t, nil, nil, false)
	r.await("Waiting for the link")
	r.linked.Store(true)
	r.await("Linked. Press Enter to go on.")
	// The wizard waits here: nothing goes on until the Enter arrives.
	if n := r.community.Load(); n != 0 {
		t.Fatalf("the community was made %d times before the go-on Enter", n)
	}
	r.send("\nn\n")
	r.await("Subscribed? Send one test push?")
	got, err := r.finish()
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, got)
	}
	for _, want := range []string{
		"       1. Open WhatsApp on your phone.\n",
		"       4. Tap Link with phone number instead.\n",
		"            C1\n",
		installer.MarkLine("    WhatsApp      linked · community Walkie", "✓"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("output lacks %q:\n%s", want, got)
		}
	}
	if r.community.Load() != 1 || strings.Contains(got, "Link WhatsApp:") {
		t.Fatalf("community made %d times, or a link step is left:\n%s", r.community.Load(), got)
	}
	if strings.Contains(r.rec.wizard.NotificationResult, "confirmed") {
		t.Fatal("the go-on Enter was taken as an answer to the test push")
	}
}

// Enter before the link, or the input ending, skips the wait: the code is dropped and the
// next step names walkie link with the real number.
func TestInstallSkipsTheLinkWait(t *testing.T) {
	for _, how := range []string{"enter", "eof"} {
		t.Run(how, func(t *testing.T) {
			r := newLinkRig(t, nil, nil, false)
			r.await("Waiting for the link")
			if how == "enter" {
				r.send("\nn\n")
			}
			got, err := r.finish()
			if err != nil {
				t.Fatalf("install failed: %v\n%s", err, got)
			}
			if !strings.Contains(got, installer.MarkLine("    WhatsApp      not linked yet", "✓")) ||
				!strings.Contains(got, "Link WhatsApp: walkie link 62812345678.") ||
				strings.Contains(got[strings.Index(got, "Next steps"):], "C1") {
				t.Fatalf("skip left the wrong row or step:\n%s", got)
			}
		})
	}
}

// The input ending at the go-on prompt still makes the community: the link is real.
func TestInstallEndOfInputAfterTheLinkStillMakesTheCommunity(t *testing.T) {
	r := newLinkRig(t, nil, nil, false)
	r.await("Waiting for the link")
	r.linked.Store(true)
	r.await("Linked. Press Enter to go on.")
	got, err := r.finish()
	if err != nil || r.community.Load() != 1 {
		t.Fatalf("err %v, community %d:\n%s", err, r.community.Load(), got)
	}
}

// An expired code asks before it fetches a new one; yes shows the new code and waits again,
// no ends as a skip.
func TestInstallAsksForANewCodeWhenItExpires(t *testing.T) {
	t.Run("yes", func(t *testing.T) {
		r := newLinkRig(t, nil, []string{"C2"}, false, 20*time.Millisecond)
		r.await("Get a new code? [Y/n]")
		r.send("y\n")
		r.await("C2")
		r.linked.Store(true)
		r.await("Linked. Press Enter to go on.")
		r.send("\nn\n")
		got, err := r.finish()
		if err != nil || r.newCodes.Load() != 1 || !strings.Contains(got, "The code expired.") {
			t.Fatalf("err %v, new codes %d:\n%s", err, r.newCodes.Load(), got)
		}
	})
	t.Run("no", func(t *testing.T) {
		r := newLinkRig(t, nil, []string{"C2"}, false, 20*time.Millisecond)
		r.await("Get a new code? [Y/n]")
		r.send("n\nn\n")
		got, err := r.finish()
		if err != nil || r.newCodes.Load() != 0 || !strings.Contains(got, installer.MarkLine("    WhatsApp      not linked yet", "✓")) {
			t.Fatalf("err %v, new codes %d:\n%s", err, r.newCodes.Load(), got)
		}
	})
}

// A community that cannot be made is a warning: the install still succeeds.
func TestInstallCommunityFailureIsAWarning(t *testing.T) {
	r := newLinkRig(t, errors.New("group create refused"), nil, false)
	r.await("Waiting for the link")
	r.linked.Store(true)
	r.await("Linked. Press Enter to go on.")
	r.send("\nn\n")
	got, err := r.finish()
	if err != nil {
		t.Fatalf("a community failure failed the install: %v\n%s", err, got)
	}
	for _, want := range []string{
		installer.MarkLine("    WhatsApp      linked", "✗"),
		"group create refused",
		"Make the community: walkie link 62812345678.",
		"✓ walkie is installed",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("output lacks %q:\n%s", want, got)
		}
	}
}

// With color on, the code carries the accent color, like a choice.
func TestInstallShowsTheCodeInTheAccentColor(t *testing.T) {
	r := newLinkRig(t, nil, nil, true)
	r.await("Waiting for the link")
	got, _ := r.finish()
	if !strings.Contains(got, "\x1b["+installer.SgrAccent+"mC1\x1b[0m") {
		t.Fatalf("code not in the accent color:\n%q", got)
	}
}

// On a terminal the link and alert guides fold away once they are done: the last screen shows
// the Installing rows and no code, phone steps or ntfy steps.
func TestInstallGuidesFoldAwayOnAScreen(t *testing.T) {
	r := buildLinkRig(t, nil, nil, false, true)
	r.await("Waiting for the link")
	r.linked.Store(true)
	r.await("Linked. Press Enter to go on.")
	r.send("\n")
	r.await("Subscribed? Send one test push?")
	afterLink := r.out.String()
	linkScreen := afterLink[strings.LastIndex(afterLink, installer.ClearScreen):]
	for _, gone := range []string{"Enter this code", "Open WhatsApp on your phone", "Waiting for the link", "Linked. Press Enter"} {
		if strings.Contains(linkScreen, gone) {
			t.Fatalf("the link guide stayed after the link (%q):\n%s", gone, linkScreen)
		}
	}
	for _, kept := range []string{"walkie install", "Coding agents", "  Installing\n", "app package", installer.MarkLine("    WhatsApp      linked · community Walkie", "✓")} {
		if !strings.Contains(linkScreen, kept) {
			t.Fatalf("the redrawn screen lacks %q:\n%s", kept, linkScreen)
		}
	}
	r.send("n\n")
	got, err := r.finish()
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, got)
	}
	last := got[strings.LastIndex(got, installer.ClearScreen):]
	for _, gone := range []string{"Install the ntfy app", "Subscribed? Send one test push?", "Enter this code"} {
		if strings.Contains(last, gone) {
			t.Fatalf("a guide stayed after the alerts step (%q):\n%s", gone, last)
		}
	}
	for _, kept := range []string{installer.MarkLine("    WhatsApp      linked · community Walkie", "✓"), "Phone alerts: subscription and test pending", "Next steps"} {
		if !strings.Contains(last, kept) {
			t.Fatalf("the last screen lacks %q:\n%s", kept, last)
		}
	}
}

// By project links WhatsApp without the Walkie community: the wait never asks for one, the row
// says linked alone, and no next step asks to make it.
func TestInstallByProjectLinksWithoutACommunity(t *testing.T) {
	r := buildLinkRigWith(t, "y\n2\nn\n1\ny\n62812345678\n1\ny\n", nil, nil, false, false)
	r.await("Waiting for the link")
	r.linked.Store(true)
	r.await("Linked. Press Enter to go on.")
	r.send("\nn\n")
	got, err := r.finish()
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, got)
	}
	if n := r.community.Load(); n != 0 {
		t.Fatalf("By project made the community %d times", n)
	}
	if len(r.rec.noted) != 2 {
		t.Fatalf("By project sent %q, want both topic notes to the own chat", r.rec.noted)
	}
	if !strings.Contains(got, installer.MarkLine("    WhatsApp      linked", "✓")+"\n") || strings.Contains(got, "community Walkie") || strings.Contains(got, "Make the community") {
		t.Fatalf("the By project link row or steps name a community:\n%s", got)
	}
}

// The wizard's note goes through the daemon to the account's own chat, and a refused send
// comes back as false.
func TestInstallNoteGoesToTheOwnChatThroughTheDaemon(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	w := cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}})
	if !w.SendNote("the topic") {
		t.Fatal("the note was not sent")
	}
	if len(wa.sent) != 1 || wa.sent[0] != "text 62800000001@s.whatsapp.net the topic" {
		t.Fatalf("sent %q, want one text to the own chat", wa.sent)
	}
	wa.sendErr = errors.New("refused")
	if w.SendNote("again") {
		t.Fatal("a refused note counted as sent")
	}
}
