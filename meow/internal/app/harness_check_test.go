package app

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/orderbook"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

var checkBase = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

type sentCall struct{ group, text string }
type pushCall struct {
	dir, title, note, click string
	high                    bool
}

// checkRig is a state folder with one session, and fakes for what the check does outside.
type checkRig struct {
	t       *testing.T
	s       *server
	dir     string
	sd      string
	sends   []sentCall
	pushes  []pushCall
	sendErr error
	pushErr error
	// What the fake owner check answers. Unknown until a test says otherwise.
	ownerAlive, ownerKnown bool
}

// newCheckRig makes session 1 with a group and fakes the clock, the send, the rename and the push.
func newCheckRig(t *testing.T) *checkRig {
	t.Helper()
	dir := t.TempDir()
	// The rig skips newServer, so it sets the reaction cap the daemon copies from the default
	// hourly send limit of 120.
	r := &checkRig{t: t, s: &server{dir: dir, orders: orderbook.OrderBook{PerHour: 120}}, dir: dir, sd: filepath.Join(dir, "sessions", "1")}
	if err := os.MkdirAll(r.sd, 0o700); err != nil {
		t.Fatal(err)
	}
	r.put("group", "120363000000000001@g.us\n")
	r.put("harness", "Claude Code\n")
	r.put("label", "api\n")
	oldNow, oldSend, oldPush, oldOwner := clienv.RetryNow, harnessSend, harnessPush, harnessrt.HarnessOwnerAlive
	harnessrt.HarnessOwnerAlive = func(_, _ string) (bool, bool) { return r.ownerAlive, r.ownerKnown }
	clienv.RetryNow = func() time.Time { return checkBase }
	harnessSend = func(_ *server, group, text string) error {
		r.sends = append(r.sends, sentCall{group, text})
		return r.sendErr
	}
	harnessPush = func(dir, title, note, click string, high bool) error {
		r.pushes = append(r.pushes, pushCall{dir, title, note, click, high})
		return r.pushErr
	}
	t.Cleanup(func() {
		clienv.RetryNow, harnessSend, harnessPush, harnessrt.HarnessOwnerAlive = oldNow, oldSend, oldPush, oldOwner
	})
	return r
}

func (r *checkRig) put(name, data string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.sd, name), []byte(data), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *checkRig) has(name string) bool {
	_, err := os.Stat(filepath.Join(r.sd, name))
	return err == nil
}

// failAt holds a failed turn that began at the given time.
func (r *checkRig) failAt(at time.Time, final bool) {
	r.t.Helper()
	rec := &harnesskit.HarnessError{Kind: "rate_limit", Text: "429 slow down", At: at, Final: final}
	r.put(harnessrt.HarnessErrorFile, mustJSON(r.t, rec))
}

// stamp writes a time file the way the watcher does, at a chosen time.
func (r *checkRig) stamp(name string, at time.Time) {
	r.t.Helper()
	old := clienv.RetryNow
	clienv.RetryNow = func() time.Time { return at }
	defer func() { clienv.RetryNow = old }()
	watching.TouchStamp(&clienv.Env{Dir: r.dir}, 1, name)
}

// at moves the clock the stamps are read against.
func (r *checkRig) at(t time.Time) {
	clienv.RetryNow = func() time.Time { return t }
}

func (r *checkRig) wantText() string {
	rec, _ := harnessrt.ReadHarnessError(r.sd)
	return harnesskit.FailureMessage("Claude Code", false, rec, "")
}

func (r *checkRig) wantNoSend() {
	r.t.Helper()
	if len(r.sends) != 0 {
		r.t.Fatalf("sent %d messages, want none: %+v", len(r.sends), r.sends)
	}
}

func (r *checkRig) wantOneSend(want string) {
	r.t.Helper()
	if len(r.sends) != 1 || r.sends[0].text != want || r.sends[0].group != "120363000000000001@g.us" {
		r.t.Fatalf("sends = %+v, want one to the group with %q", r.sends, want)
	}
}

func TestHarnessCheckHoldsAnErrorUnderTwoMinutes(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-2*time.Minute+time.Second), false)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if !r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("a held error was removed before it was due")
	}
}

func TestHarnessCheckSendsAnErrorHeldTwoMinutes(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-2*time.Minute), false)
	want := r.wantText()
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(want)
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the due error file stayed")
	}
	sent, ok := clienv.ReadStamp(&(&cli{Env: clienv.Env{Dir: r.dir}}).Env, 1, "harness-error-sent")
	if !ok || !sent.Equal(checkBase) {
		t.Fatalf("harness-error-sent = %v, %v; want %v", sent, ok, checkBase)
	}
}

func TestHarnessCheckStampsTheNoticeFromBeforeASlowSendSoAnOrderDuringItIsNewer(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-2*time.Minute), false)
	during := checkBase.Add(5 * time.Second)
	// A slow send: the clock moves on and an order lands while the notice is still going out.
	harnessSend = func(_ *server, group, text string) error {
		r.sends = append(r.sends, sentCall{group, text})
		r.at(during)
		r.stamp("last-item", during)
		return nil
	}
	r.s.checkHarnesses(checkBase)
	sent, ok := clienv.ReadStamp(&(&cli{Env: clienv.Env{Dir: r.dir}}).Env, 1, "harness-error-sent")
	if !ok || !sent.Equal(checkBase) {
		t.Fatalf("harness-error-sent = %v, %v; want the time before the send, %v", sent, ok, checkBase)
	}
	// The turn that order started fails too. Its notice must go out, not be taken as already told.
	r.sends = nil
	r.failAt(during.Add(time.Second), true)
	want := r.wantText()
	r.s.checkHarnesses(during.Add(time.Second))
	r.wantOneSend(want)
}

func TestHarnessCheckSendsNothingWhenOkRemovedTheError(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-30*time.Second), false)
	os.Remove(filepath.Join(r.sd, harnessrt.HarnessErrorFile))
	r.s.checkHarnesses(checkBase.Add(10 * time.Minute))
	r.wantNoSend()
}

func TestHarnessCheckSendsAFinalErrorOnTheNextCheck(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase, true)
	want := r.wantText()
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(want)
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the final error file stayed")
	}
}

func TestHarnessCheckRemovesADueErrorWithoutSendingWhenSentIsNewerThanLastItem(t *testing.T) {
	r := newCheckRig(t)
	r.stamp("last-item", checkBase.Add(-10*time.Minute))
	r.stamp("harness-error-sent", checkBase.Add(-5*time.Minute))
	r.failAt(checkBase.Add(-3*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the due error file stayed, so it could go out for a later turn")
	}
	if len(r.pushes) != 0 {
		t.Fatalf("pushed %+v with nothing sent", r.pushes)
	}
}

func TestHarnessCheckSendsAgainAfterANewerLastItem(t *testing.T) {
	r := newCheckRig(t)
	r.stamp("harness-error-sent", checkBase.Add(-10*time.Minute))
	r.stamp("last-item", checkBase.Add(-5*time.Minute))
	r.failAt(checkBase.Add(-3*time.Minute), false)
	want := r.wantText()
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(want)
}

func TestHarnessCheckSendsNothingForAStoppedOrGrouplessSession(t *testing.T) {
	for name, hide := range map[string]func(r *checkRig){
		"stop mark": func(r *checkRig) { r.put("stop", "") },
		"no group":  func(r *checkRig) { os.Remove(filepath.Join(r.sd, "group")) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCheckRig(t)
			r.failAt(checkBase.Add(-5*time.Minute), true)
			hide(r)
			r.s.checkHarnesses(checkBase)
			r.wantNoSend()
		})
	}
}

func TestHarnessCheckPushesLoudWhilePushesAreOff(t *testing.T) {
	r := newCheckRig(t)
	c := &cli{Env: clienv.Env{Dir: r.dir, Out: io.Discard, Err: io.Discard}}
	plain := clienv.GroupNameFor(&c.Env, 1, "api")
	r.put("notify-off", "")
	r.put("link", "https://chat.whatsapp.com/abc\n")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	if len(r.pushes) != 1 {
		t.Fatalf("pushes = %+v, want one", r.pushes)
	}
	p := r.pushes[0]
	if !p.high || p.dir != r.dir || p.title != plain || p.note != brief.FirstLine(r.sends[0].text) || p.click != "https://chat.whatsapp.com/abc" {
		t.Fatalf("push = %+v", p)
	}
}

func TestHarnessCheckPushClicksThroughToWhatsApp(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	if len(r.pushes) != 1 || !r.pushes[0].high || r.pushes[0].click != "whatsapp://" {
		t.Fatalf("pushes = %+v", r.pushes)
	}
}

func TestHarnessCheckLogsAFailedPush(t *testing.T) {
	r := newCheckRig(t)
	r.pushErr = errors.New("ntfy said 429")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	logged := stderrOf(t, func() { r.s.checkHarnesses(checkBase) })
	if !strings.Contains(logged, "session #1") || !strings.Contains(logged, "ntfy said 429") {
		t.Fatalf("stderr = %q, want the failed push named with its session and reason", logged)
	}
}

func TestHarnessCheckWritesNoStampWhenTheSendFails(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	want := r.wantText()
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want one try", r.sends)
	}
	if r.has("harness-error-sent") {
		t.Fatal("harness-error-sent written for a send that failed")
	}
	if !r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the due error file was removed after a failed send, so the failed turn is never told")
	}
	if len(r.pushes) != 0 {
		t.Fatalf("a failed send still pushed %+v", r.pushes)
	}
	// The next check tries again once the 30 s wait is over, and the send works now.
	r.sendErr = nil
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 || r.sends[1].text != want {
		t.Fatalf("sends = %+v, want the retry to carry the same message", r.sends)
	}
	if r.has(harnessrt.HarnessErrorFile) || !r.has("harness-error-sent") {
		t.Fatal("the retry that went out left the error file or wrote no stamp")
	}
	if len(r.pushes) != 1 {
		t.Fatalf("the retry pushed %+v, want one", r.pushes)
	}
}

func TestHarnessCheckDropsARefusedErrorOnceANewerOrderArrivedAndTellsTheNewTurn(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.stamp("last-item", checkBase.Add(-6*time.Minute))
	before := statedir.SessionFile(r.sd, harnessrt.HarnessErrorFile)
	r.s.checkHarnesses(checkBase)
	if got := statedir.SessionFile(r.sd, harnessrt.HarnessErrorFile); got != before {
		t.Fatalf("record after a refused send = %q, want the file left exactly as it was: %q", got, before)
	}
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want the one refused try", r.sends)
	}
	// Order 2 arrives, then the send works again. The old error must not go out for turn 2.
	r.sendErr = nil
	r.stamp("last-item", checkBase.Add(10*time.Second))
	r.at(checkBase.Add(30 * time.Second))
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want the stale error dropped unsent", r.sends)
	}
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the stale refused error stayed after a newer order")
	}
	// Turn 2 fails and is told on its own once due.
	r.failAt(checkBase.Add(40*time.Second), false)
	want := r.wantText()
	r.at(checkBase.Add(40*time.Second + harnessHold))
	r.s.checkHarnesses(checkBase.Add(40*time.Second + harnessHold))
	if len(r.sends) != 2 || r.sends[1].text != want {
		t.Fatalf("sends = %+v, want the new turn's failure told", r.sends)
	}
}

func TestHarnessCheckDropsADueErrorUnsentWhenAnOrderCameDuringTheHoldAndTellsTheNewTurnLater(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-3*time.Minute), false)
	r.stamp("last-item", checkBase.Add(-time.Minute))
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the old error stayed, so it could go out during the new turn")
	}
	if r.has("harness-error-sent") || len(r.pushes) != 0 {
		t.Fatalf("dropping an error stamped or pushed %+v", r.pushes)
	}
	// The new turn fails too. Nothing hides it, and it goes out once its own hold is over.
	failedAt := checkBase.Add(time.Minute)
	r.failAt(failedAt, false)
	want := r.wantText()
	r.at(failedAt.Add(harnessHold))
	r.s.checkHarnesses(failedAt.Add(harnessHold))
	r.wantOneSend(want)
}

func TestHarnessCheckRetriesARefusedErrorWhenNoNewerOrderCame(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.stamp("last-item", checkBase.Add(-10*time.Minute))
	r.failAt(checkBase.Add(-5*time.Minute), false)
	want := r.wantText()
	before := statedir.SessionFile(r.sd, harnessrt.HarnessErrorFile)
	r.s.checkHarnesses(checkBase)
	if got := statedir.SessionFile(r.sd, harnessrt.HarnessErrorFile); got != before {
		t.Fatalf("record after a refused send = %q, want it left as it was: %q", got, before)
	}
	r.sendErr = nil
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 || r.sends[1].text != want {
		t.Fatalf("sends = %+v, want the retry to carry the same message", r.sends)
	}
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the error file stayed after the retry went out")
	}
}

func TestHarnessCheckLeavesNoFileWhenOkClearsItDuringARefusedSend(t *testing.T) {
	r := newCheckRig(t)
	r.failAt(checkBase.Add(-5*time.Minute), false)
	// The good turn's hook removes the file while the send is still going, and then the send fails.
	harnessSend = func(_ *server, group, text string) error {
		r.sends = append(r.sends, sentCall{group, text})
		os.Remove(filepath.Join(r.sd, harnessrt.HarnessErrorFile))
		return errors.New("NOT SENT: timed out")
	}
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want the one refused try", r.sends)
	}
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the check wrote the error file back after ok had removed it")
	}
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want no second try for an error that ok cleared", r.sends)
	}
}

func TestHarnessCheckStillDropsARefusedErrorAfterASameTurnHookRetryAndANewerOrder(t *testing.T) {
	r := newCheckRig(t)
	r.put("harness-id", "own-id\n")
	hook := func(at time.Time) {
		old := harnessrt.HarnessNow
		harnessrt.HarnessNow = func() time.Time { return at }
		defer func() { harnessrt.HarnessNow = old }()
		harnessrt.HarnessEvent(&clienv.Env{Dir: r.dir}, strings.NewReader(`{"id":"own-id","kind":"network","text":"boom"}`), []string{"--harness", "omp", "failed"})
	}
	hook(checkBase.Add(-5 * time.Minute))
	r.sendErr = errors.New("NOT SENT: timed out")
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || !r.has(harnessrt.HarnessErrorFile) {
		t.Fatalf("sends = %+v, file kept %v; want one refused try and the file kept", r.sends, r.has(harnessrt.HarnessErrorFile))
	}
	// The same turn fails again, then the user sends a new order and the send works.
	hook(checkBase.Add(10 * time.Second))
	r.sendErr = nil
	r.stamp("last-item", checkBase.Add(20*time.Second))
	r.at(checkBase.Add(30 * time.Second))
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want the old turn's error dropped unsent", r.sends)
	}
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the old error stayed after a newer order")
	}
}

func TestHarnessSendDecisionCountsAReplyWithAnIDAsSent(t *testing.T) {
	for name, tc := range map[string]struct {
		reply   daemonapi.Response
		wantErr bool
	}{
		"ok":                  {daemonapi.Response{OK: true, ID: "m1"}, false},
		"slow answer, has id": {daemonapi.Response{ID: "m1", Error: "no answer from WhatsApp in time; the message may have gone out"}, false},
		"refused, no id":      {daemonapi.Response{Error: "NOT SENT: rate limit"}, true},
		"refused, empty":      {daemonapi.Response{}, true},
		"ok without an id":    {daemonapi.Response{OK: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := harnessSendError(tc.reply)
			if (err != nil) != tc.wantErr {
				t.Fatalf("harnessSendError(%+v) = %v, want error %v", tc.reply, err, tc.wantErr)
			}
		})
	}
}

// owner sets what the fake owner check answers for the next check.
func (r *checkRig) owner(alive, known bool) {
	r.ownerAlive, r.ownerKnown = alive, known
}

// withOwner gives session 1 a Claude Code owner record and its session id, and returns the
// record text, which is the owner key.
func (r *checkRig) withOwner() string {
	r.put("harness-id", "c-1\n")
	rec := mustJSON(r.t, ownership.Record{Pid: 4242, Start: 987654321})
	r.put("owner", rec+"\n")
	return rec
}

func (r *checkRig) read(name string) string {
	return strings.TrimSpace(statedir.SessionFile(r.sd, name))
}

func TestHarnessCheckTellsTheGroupOnceWhenAnOwnerSeenAliveIsGone(t *testing.T) {
	r := newCheckRig(t)
	key := r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if got := r.read("owner-seen"); got != key {
		t.Fatalf("owner-seen = %q, want %q", got, key)
	}
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	want := harnesskit.FailureMessage("Claude Code", true, nil, harnesskit.HarnessResumeCommand("Claude Code", "c-1"))
	r.wantOneSend(want)
	if !strings.Contains(r.sends[0].text, "Claude Code stopped.") || !strings.Contains(r.sends[0].text, "- start it again: ") {
		t.Fatalf("text = %q", r.sends[0].text)
	}
	if got := r.read("owner-gone-sent"); got != key {
		t.Fatalf("owner-gone-sent = %q, want %q", got, key)
	}
	r.s.checkHarnesses(checkBase)
	(&server{dir: r.dir}).checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want still one after a second check and a fresh server", r.sends)
	}
}

func TestHarnessCheckSendsNoOwnerMessageForAnOwnerNeverSeenAlive(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if r.has("owner-gone-sent") {
		t.Fatal("owner-gone-sent written for an owner never seen alive")
	}
}

func TestHarnessCheckTellsAgainWhenTheOwnerComesBackAndDiesAgain(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || !r.has("owner-gone-sent") {
		t.Fatalf("first death: sends = %+v", r.sends)
	}
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	if r.has("owner-gone-sent") {
		t.Fatal("an owner seen alive again left owner-gone-sent in place")
	}
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 2 {
		t.Fatalf("sends = %+v, want a second message for the second death", r.sends)
	}
}

func TestHarnessCheckTellsAgainWhenANewOwnerIsSeenAliveThenGone(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	// A resume gives the session a new owner record. It dies before walkie sees it alive.
	r.put("owner", mustJSON(t, ownership.Record{Pid: 5151, Start: 987654421})+"\n")
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want none for a new owner never seen alive", r.sends)
	}
}

func (r *checkRig) withCodex(home string) {
	r.put("harness", "Codex\n")
	r.put("harness-id", "019aaaaa-0bad-7bad-8bad-aaaaaaaaaaaa\n")
	r.put("codex-home", home+"\n")
	os.Remove(filepath.Join(r.sd, "owner"))
}

func TestHarnessCheckKeysACodexOwnerOnTheThreadAndItsHome(t *testing.T) {
	r := newCheckRig(t)
	r.withCodex("/home/me/.codex")
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	if got := r.read("owner-seen"); !strings.Contains(got, "019aaaaa-0bad-7bad-8bad-aaaaaaaaaaaa") || !strings.Contains(got, "/home/me/.codex") {
		t.Fatalf("owner-seen = %q, want the thread and the home", got)
	}
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(harnesskit.FailureMessage("Codex", true, nil, harnesskit.HarnessResumeCommand("Codex", "019aaaaa-0bad-7bad-8bad-aaaaaaaaaaaa")))
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want one", r.sends)
	}
	// The thread comes back: A is armed for its next death.
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	if r.has("owner-gone-sent") {
		t.Fatal("a Codex thread that came back left owner-gone-sent in place")
	}
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 2 {
		t.Fatalf("sends = %+v, want a second message", r.sends)
	}
}

func TestHarnessCheckSendsNothingForACodexSessionBoundToAnotherHome(t *testing.T) {
	r := newCheckRig(t)
	r.withCodex("/home/me/.codex")
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.put("codex-home", "/home/other/.codex\n")
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
}

func TestHarnessCheckSendsNoOwnerMessageWhenTheOwnerStateIsUnknown(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.owner(false, false)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if r.has("owner-gone-sent") {
		t.Fatal("owner-gone-sent written for an unknown answer")
	}
}

func TestHarnessCheckSendsNoOwnerMessageForAnOpenCodeSession(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.put("harness", "OpenCode\n")
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	r.wantNoSend()
	if r.has("owner-seen") {
		t.Fatal("owner-seen written for an OpenCode session")
	}
}

func TestHarnessCheckPutsTheLastErrorInTheOwnerMessageAndSendsNoTurnMessage(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	// A final error is due now, so B alone would send it on this very check.
	r.failAt(checkBase, true)
	rec, _ := harnessrt.ReadHarnessError(r.sd)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(harnesskit.FailureMessage("Claude Code", true, rec, harnesskit.HarnessResumeCommand("Claude Code", "c-1")))
	if !strings.Contains(r.sends[0].text, "- last error: rate_limit") {
		t.Fatalf("text = %q", r.sends[0].text)
	}
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the harness-error file stayed after the owner message carried it")
	}
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want no turn message", r.sends)
	}
}

func TestHarnessCheckWritesNoGoneMarkWhenTheOwnerMessageFailsAndRetriesLater(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.failAt(checkBase, true)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || r.has("owner-gone-sent") || !r.has(harnessrt.HarnessErrorFile) {
		t.Fatalf("sends = %+v, gone-sent = %v, error file = %v", r.sends, r.has("owner-gone-sent"), r.has(harnessrt.HarnessErrorFile))
	}
	if len(r.pushes) != 0 {
		t.Fatalf("a failed send still pushed %+v", r.pushes)
	}
	r.sendErr = nil
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 || !r.has("owner-gone-sent") || r.has(harnessrt.HarnessErrorFile) {
		t.Fatalf("retry: sends = %+v", r.sends)
	}
}

func TestHarnessCheckPushesLoudAfterTheOwnerMessage(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.put("notify-off", "")
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.pushes) != 1 || !r.pushes[0].high || r.pushes[0].note != "*walkie:* Claude Code stopped." {
		t.Fatalf("pushes = %+v", r.pushes)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ownerDir is a session folder with the given files, for the real owner check.
func ownerDir(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(d, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestHarnessOwnerAliveReadsTheOwnerRecordOfAHarness(t *testing.T) {
	const pid, start = 900001, 987654321
	rec := mustJSON(t, ownership.Record{Pid: pid, Start: start})
	startText := lstart(time.Unix(start, 0))
	for name, tc := range map[string]struct {
		owner               string
		procs               map[int]fakeProc
		pidRuns             bool
		wantAlive, wantKnow bool
	}{
		"alive":                {rec, map[int]fakeProc{pid: {start: startText}}, true, true, true},
		"gone":                 {rec, map[int]fakeProc{}, false, false, true},
		"pid reused":           {rec, map[int]fakeProc{pid: {start: lstart(time.Unix(start+60, 0))}}, true, false, true},
		"start cannot be read": {rec, map[int]fakeProc{pid: {}}, true, false, false},
		"broken record":        {"not json", map[int]fakeProc{pid: {start: startText}}, true, false, false},
		"no record":            {"", map[int]fakeProc{pid: {start: startText}}, true, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			useFakeProcs(t, tc.procs)
			old := statedir.ProcessAliveFunc
			statedir.ProcessAliveFunc = func(int) bool { return tc.pidRuns }
			t.Cleanup(func() { statedir.ProcessAliveFunc = old })
			for _, harness := range []string{"Claude Code", "OMP", "pi", "Agent"} {
				d := ownerDir(t, map[string]string{"owner": tc.owner})
				alive, known := harnessrt.HarnessOwnerAlive(d, harness)
				if alive != tc.wantAlive || known != tc.wantKnow {
					t.Errorf("%s: alive %v known %v, want alive %v known %v", harness, alive, known, tc.wantAlive, tc.wantKnow)
				}
			}
		})
	}
}

func TestHarnessOwnerAliveReadsTheThreadLockOfCodex(t *testing.T) {
	home := t.TempDir()
	d := ownerDir(t, map[string]string{"codex-home": home + "\n", "harness-id": "t1\n"})

	// No lock file means nobody writes the thread: gone, and walkie can tell.
	if alive, known := harnessrt.HarnessOwnerAlive(d, "Codex"); alive || !known {
		t.Fatalf("missing lock: alive %v known %v, want gone and known", alive, known)
	}
	release := holdThreadLock(t, home, "t1")
	if alive, known := harnessrt.HarnessOwnerAlive(d, "Codex"); !alive || !known {
		t.Fatalf("held lock: alive %v known %v, want alive and known", alive, known)
	}
	release()
	if alive, known := harnessrt.HarnessOwnerAlive(d, "Codex"); alive || !known {
		t.Fatalf("free lock: alive %v known %v, want gone and known", alive, known)
	}
	// A thread id that cannot name a lock is no proof either way.
	bad := ownerDir(t, map[string]string{"codex-home": home + "\n", "harness-id": "../t1\n"})
	if alive, known := harnessrt.HarnessOwnerAlive(bad, "Codex"); alive || known {
		t.Fatalf("bad thread id: alive %v known %v, want unknown", alive, known)
	}
}

// retryFile reads harness-notice-retry: when the next try may run, and the wait that led to it.
func (r *checkRig) retryFile() (next time.Time, wait time.Duration) {
	r.t.Helper()
	var rec struct{ Next, Wait float64 }
	if err := json.Unmarshal([]byte(statedir.SessionFile(r.sd, "harness-notice-retry")), &rec); err != nil {
		r.t.Fatalf("harness-notice-retry is missing or broken: %v", err)
	}
	return time.UnixMilli(int64(rec.Next * 1000)), time.Duration(rec.Wait * float64(time.Second))
}

func TestHarnessCheckWaitsThirtySecondsAfterAFailedSendThenTriesAgain(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	next, wait := r.retryFile()
	if wait != 30*time.Second || !next.Equal(checkBase.Add(30*time.Second)) {
		t.Fatalf("retry file = next %v wait %v, want next %v wait 30s", next, wait, checkBase.Add(30*time.Second))
	}
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	r.s.checkHarnesses(checkBase.Add(29 * time.Second))
	if len(r.sends) != 1 {
		t.Fatalf("sends = %d, want no try before 30 s", len(r.sends))
	}
	if !r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the error file went away while the notice waited")
	}
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 {
		t.Fatalf("sends = %d, want a try at 30 s", len(r.sends))
	}
}

func TestHarnessCheckDoublesTheWaitEachFailureUpToThirtyMinutes(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	now := checkBase
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 30 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, w := range want {
		r.s.checkHarnesses(now)
		if len(r.sends) != i+1 {
			t.Fatalf("round %d: sends = %d, want %d", i, len(r.sends), i+1)
		}
		next, wait := r.retryFile()
		if wait != w || !next.Equal(now.Add(w)) {
			t.Fatalf("round %d: next %v wait %v, want next %v wait %v", i, next, wait, now.Add(w), w)
		}
		r.s.checkHarnesses(now.Add(w - time.Second))
		if len(r.sends) != i+1 {
			t.Fatalf("round %d: a try ran one second early", i)
		}
		now = now.Add(w)
	}
}

func TestHarnessCheckRemovesTheRetryFileOnSuccessAndTheNextFailureWaitsThirtySeconds(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if _, wait := r.retryFile(); wait != time.Minute {
		t.Fatalf("wait = %v, want 1m after two failures", wait)
	}
	r.sendErr = nil
	r.s.checkHarnesses(checkBase.Add(90 * time.Second))
	if len(r.sends) != 3 || r.has("harness-notice-retry") {
		t.Fatalf("sends = %d, retry file kept = %v; want the third try sent and the file gone", len(r.sends), r.has("harness-notice-retry"))
	}
	// A new order, then a new failed turn whose send fails again.
	later := checkBase.Add(10 * time.Minute)
	r.stamp("last-item", later)
	r.failAt(later.Add(time.Second), false)
	r.sendErr = errors.New("NOT SENT: timed out")
	due := later.Add(time.Second + harnessHold)
	r.at(due)
	r.s.checkHarnesses(due)
	next, wait := r.retryFile()
	if len(r.sends) != 4 || wait != 30*time.Second || !next.Equal(due.Add(30*time.Second)) {
		t.Fatalf("sends = %d, next %v wait %v; want the new failure to wait 30 s", len(r.sends), next, wait)
	}
}

func TestHarnessCheckDelaysATurnNoticeWhileAFailedOwnerMessageWaits(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.failAt(checkBase, true)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || r.has("owner-gone-sent") {
		t.Fatalf("sends = %d, gone-sent = %v; want one failed owner message", len(r.sends), r.has("owner-gone-sent"))
	}
	// One tick cannot tell if the owner lives, so the turn notice is next in line. The owner
	// message wait still holds it. An owner seen alive again would end that wait instead.
	r.sendErr = nil
	r.owner(false, false)
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	if len(r.sends) != 1 || !r.has(harnessrt.HarnessErrorFile) {
		t.Fatalf("sends = %d, error file kept = %v; want the turn notice held and kept", len(r.sends), r.has(harnessrt.HarnessErrorFile))
	}
	want := r.wantText()
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 || r.sends[1].text != want || r.has("harness-notice-retry") {
		t.Fatalf("sends = %+v, want the turn notice at 30 s and the retry file gone", r.sends)
	}
}

func TestHarnessCheckDelaysAnOwnerMessageWhileAFailedTurnNoticeWaits(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %d, want one failed turn notice", len(r.sends))
	}
	r.sendErr = nil
	r.owner(false, true)
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	if len(r.sends) != 1 || r.has("owner-gone-sent") {
		t.Fatalf("sends = %d, gone-sent = %v; want the owner message held", len(r.sends), r.has("owner-gone-sent"))
	}
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 || !r.has("owner-gone-sent") {
		t.Fatalf("sends = %d, gone-sent = %v; want the owner message at 30 s", len(r.sends), r.has("owner-gone-sent"))
	}
}

func TestHarnessCheckStillDropsAnErrorUnsentForANewerOrderDuringAWait(t *testing.T) {
	r := newCheckRig(t)
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	r.sendErr = nil
	r.stamp("last-item", checkBase.Add(5*time.Second))
	r.at(checkBase.Add(10 * time.Second))
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	if len(r.sends) != 1 || r.has(harnessrt.HarnessErrorFile) {
		t.Fatalf("sends = %d, error file kept = %v; want the stale error dropped with no send", len(r.sends), r.has(harnessrt.HarnessErrorFile))
	}
}

func TestHarnessCheckKeepsOwnerSeenBookkeepingDuringAWait(t *testing.T) {
	r := newCheckRig(t)
	key := r.withOwner()
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	r.owner(true, true)
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	if got := r.read("owner-seen"); got != key {
		t.Fatalf("owner-seen = %q during a wait, want %q", got, key)
	}
}

func TestHarnessCheckCountsABrokenRetryFileAsNoWait(t *testing.T) {
	for name, data := range map[string]string{
		"not json":      "garbage\n",
		"empty object":  "{}",
		"zero wait":     `{"next": 999999999, "wait": 0}`,
		"negative wait": `{"next": 999999999, "wait": -5}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newCheckRig(t)
			r.sendErr = errors.New("NOT SENT: timed out")
			r.put("harness-notice-retry", data)
			r.failAt(checkBase.Add(-5*time.Minute), false)
			r.s.checkHarnesses(checkBase)
			if len(r.sends) != 1 {
				t.Fatalf("sends = %d, want a try despite the broken file", len(r.sends))
			}
			next, wait := r.retryFile()
			if wait != 30*time.Second || !next.Equal(checkBase.Add(30*time.Second)) {
				t.Fatalf("after the failed try: next %v wait %v, want a fresh 30 s wait", next, wait)
			}
		})
	}
}

// topTurnWait fails seven turn notices in a row, so the wait is at its 30 minute top, and
// returns the time of the last try. The error from five minutes before checkBase stays held.
func (r *checkRig) topTurnWait() time.Time {
	r.t.Helper()
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	now := checkBase
	for i := 0; i < 7; i++ {
		r.s.checkHarnesses(now)
		_, wait := r.retryFile()
		if i < 6 {
			now = now.Add(wait)
		}
	}
	if _, wait := r.retryFile(); wait != 30*time.Minute || len(r.sends) != 7 {
		r.t.Fatalf("setup: wait %v after %d sends, want 30m after 7", wait, len(r.sends))
	}
	return now
}

// wantNextTurnToldAtOnce drops the held error with a newer order, fails the next turn and checks
// its notice goes out at its first due check, not after the old wait.
func (r *checkRig) wantNextTurnToldAtOnce(now time.Time) {
	r.t.Helper()
	// A newer order drops the old error unsent. The wait was for that error, so it ends too.
	r.sendErr = nil
	r.stamp("last-item", now.Add(10*time.Second))
	r.at(now.Add(time.Minute))
	r.s.checkHarnesses(now.Add(time.Minute))
	if r.has(harnessrt.HarnessErrorFile) || len(r.sends) != 7 {
		r.t.Fatalf("error kept = %v, sends = %d; want the old error dropped with no send", r.has(harnessrt.HarnessErrorFile), len(r.sends))
	}
	// The next turn fails. Its notice goes out at its first due check, not 30 minutes later.
	failedAt := now.Add(2 * time.Minute)
	r.failAt(failedAt, false)
	want := r.wantText()
	due := failedAt.Add(harnessHold)
	r.at(due)
	r.s.checkHarnesses(due)
	if len(r.sends) != 8 || r.sends[7].text != want {
		r.t.Fatalf("sends = %d, want the new turn's notice at its first due check", len(r.sends))
	}
}

func TestHarnessCheckEndsAWaitWhenANewerOrderDropsTheErrorSoALaterTurnIsTold(t *testing.T) {
	r := newCheckRig(t)
	r.wantNextTurnToldAtOnce(r.topTurnWait())
}

func TestHarnessCheckEndsATurnWaitWhenANewerOrderDropsTheErrorEvenWithALiveOwner(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.wantNextTurnToldAtOnce(r.topTurnWait())
}

func TestHarnessCheckCountsAWaitWithNoNoticeNameAsATurnWait(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	// An older file, from before the notice name was written.
	r.put("harness-notice-retry", `{"next": `+strconv.FormatInt(checkBase.Add(30*time.Minute).Unix(), 10)+`, "wait": 1800}`+"\n")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.stamp("last-item", checkBase.Add(-time.Minute))
	r.at(checkBase)
	r.s.checkHarnesses(checkBase)
	if r.has(harnessrt.HarnessErrorFile) || r.has("harness-notice-retry") {
		t.Fatalf("error kept = %v, retry file kept = %v; want both gone", r.has(harnessrt.HarnessErrorFile), r.has("harness-notice-retry"))
	}
}

func TestHarnessCheckEndsAnOwnerMessageWaitWhenTheOwnerIsSeenAliveAgain(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	// The owner dies and the owner message fails to send, so it waits 30 seconds.
	r.sendErr = errors.New("NOT SENT: timed out")
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || !r.has("harness-notice-retry") {
		t.Fatalf("setup: sends = %d, retry file kept = %v; want one failed owner message and a wait", len(r.sends), r.has("harness-notice-retry"))
	}
	// The owner is back. That message will never go out, so its wait must not hold a turn notice.
	r.sendErr = nil
	r.owner(true, true)
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	if r.has("harness-notice-retry") {
		t.Fatal("the owner message wait stayed after the owner came back")
	}
	r.failAt(checkBase.Add(10*time.Second), true)
	want := r.wantText()
	r.s.checkHarnesses(checkBase.Add(20 * time.Second))
	if len(r.sends) != 2 || r.sends[1].text != want {
		t.Fatalf("sends = %d, want the turn notice at once", len(r.sends))
	}
}

func TestHarnessCheckKeepsAnOwnerMessageWaitWhenAnUnknownTickDropsATurnError(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	// The owner dies and the owner message fails to send, so it waits 30 seconds.
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), false)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || r.has("owner-gone-sent") {
		t.Fatalf("setup: sends = %d, gone-sent = %v; want one failed owner message", len(r.sends), r.has("owner-gone-sent"))
	}
	// One tick cannot tell if the owner lives, and a newer order drops the old turn error.
	r.sendErr = nil
	r.owner(false, false)
	r.stamp("last-item", checkBase.Add(5*time.Second))
	r.at(checkBase.Add(10 * time.Second))
	r.s.checkHarnesses(checkBase.Add(10 * time.Second))
	if r.has(harnessrt.HarnessErrorFile) || !r.has("harness-notice-retry") {
		t.Fatalf("error kept = %v, retry file kept = %v; want the error dropped and the wait kept", r.has(harnessrt.HarnessErrorFile), r.has("harness-notice-retry"))
	}
	// The owner answers again. Its message still waits for the full 30 seconds.
	r.owner(false, true)
	r.s.checkHarnesses(checkBase.Add(20 * time.Second))
	if len(r.sends) != 1 || r.has("owner-gone-sent") {
		t.Fatalf("sends = %d, gone-sent = %v; want the owner message held until 30 s", len(r.sends), r.has("owner-gone-sent"))
	}
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 || !r.has("owner-gone-sent") || r.has("harness-notice-retry") {
		t.Fatalf("sends = %d, gone-sent = %v, retry file kept = %v; want the owner message sent at 30 s", len(r.sends), r.has("owner-gone-sent"), r.has("harness-notice-retry"))
	}
}

func TestHarnessCheckCountsARetryTimeMoreThanThirtyMinutesAheadAsNoWait(t *testing.T) {
	for name, tc := range map[string]struct {
		ahead time.Duration
		sends int
	}{
		"one year ahead":            {365 * 24 * time.Hour, 1},
		"just over the top":         {noticeWaitMax + time.Second, 1},
		"exactly the top is a wait": {noticeWaitMax, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCheckRig(t)
			r.put("harness-notice-retry", `{"next": `+strconv.FormatInt(checkBase.Add(tc.ahead).Unix(), 10)+`, "wait": 1800}`+"\n")
			r.failAt(checkBase.Add(-5*time.Minute), false)
			r.s.checkHarnesses(checkBase)
			if len(r.sends) != tc.sends {
				t.Fatalf("sends = %d, want %d", len(r.sends), tc.sends)
			}
		})
	}
}

func TestHarnessCheckKeepsTheOwnerMarkWhenAFailedTurnNoticeDoublesAnOwnerWait(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.s.checkHarnesses(checkBase)
	// The owner dies and its message fails, so it waits 30 seconds.
	r.sendErr = errors.New("NOT SENT: timed out")
	r.failAt(checkBase.Add(-5*time.Minute), true)
	r.owner(false, true)
	r.s.checkHarnesses(checkBase)
	if len(r.sends) != 1 || r.has("owner-gone-sent") {
		t.Fatalf("setup: sends = %d, gone-sent = %v; want one failed owner message", len(r.sends), r.has("owner-gone-sent"))
	}
	// The owner check cannot tell at 30 s. The turn notice is due and fails too, so the wait doubles.
	r.owner(false, false)
	r.s.checkHarnesses(checkBase.Add(30 * time.Second))
	if len(r.sends) != 2 {
		t.Fatalf("setup: sends = %d, want the turn notice tried once at 30 s", len(r.sends))
	}
	// Again unknown, and a newer order drops the turn error. The wait is still the owner's.
	r.sendErr = nil
	r.stamp("last-item", checkBase.Add(40*time.Second))
	r.at(checkBase.Add(50 * time.Second))
	r.s.checkHarnesses(checkBase.Add(50 * time.Second))
	if r.has(harnessrt.HarnessErrorFile) || !r.has("harness-notice-retry") {
		t.Fatalf("error kept = %v, retry file kept = %v; want the error dropped and the owner wait kept", r.has(harnessrt.HarnessErrorFile), r.has("harness-notice-retry"))
	}
	// The owner is known dead. The doubled wait runs to 90 s, so the owner message is held until then.
	r.owner(false, true)
	r.s.checkHarnesses(checkBase.Add(60 * time.Second))
	r.s.checkHarnesses(checkBase.Add(89 * time.Second))
	if len(r.sends) != 2 || r.has("owner-gone-sent") {
		t.Fatalf("sends = %d, gone-sent = %v; want the owner message held until 90 s", len(r.sends), r.has("owner-gone-sent"))
	}
	r.s.checkHarnesses(checkBase.Add(90 * time.Second))
	if len(r.sends) != 3 || !r.has("owner-gone-sent") || r.has("harness-notice-retry") {
		t.Fatalf("sends = %d, gone-sent = %v, retry file kept = %v; want the owner message sent at 90 s", len(r.sends), r.has("owner-gone-sent"), r.has("harness-notice-retry"))
	}
}
