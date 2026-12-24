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

	// At exactly two minutes it is told once.
	due := checkBase.Add(time.Second)
	r.at(due)
	want := r.wantText()
	r.s.checkHarnesses(due)
	r.wantOneSend(want)
	if r.has(harnessrt.HarnessErrorFile) {
		t.Fatal("the due error file stayed")
	}
	if sent, ok := clienv.ReadStamp(&(&cli{Env: clienv.Env{Dir: r.dir}}).Env, 1, "harness-error-sent"); !ok || !sent.Equal(due) {
		t.Fatalf("harness-error-sent = %v, %v; want %v", sent, ok, due)
	}

	// A final error is not held at all.
	r = newCheckRig(t)
	r.failAt(checkBase, true)
	want = r.wantText()
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(want)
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
	// The loud push goes out while pushes are off too.
	r.put("notify-off", "")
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
	if len(r.pushes) != 1 || !r.pushes[0].high || r.pushes[0].note != "*walkie:* Claude Code stopped." {
		t.Fatalf("pushes = %+v", r.pushes)
	}
	r.s.checkHarnesses(checkBase)
	(&server{dir: r.dir}).checkHarnesses(checkBase)
	if len(r.sends) != 1 {
		t.Fatalf("sends = %+v, want still one after a second check and a fresh server", r.sends)
	}

	// An agent that came back and died again is told again.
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
	// A failed turn is still told while walkie cannot tell if the owner lives.
	r.failAt(checkBase, true)
	want := r.wantText()
	r.s.checkHarnesses(checkBase)
	r.wantOneSend(want)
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

func TestHarnessCheckEndsATurnWaitWhenANewerOrderDropsTheErrorEvenWithALiveOwner(t *testing.T) {
	r := newCheckRig(t)
	r.withOwner()
	r.owner(true, true)
	r.wantNextTurnToldAtOnce(r.topTurnWait())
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
