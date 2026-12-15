package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// deliveryTestSession starts one session and returns its state folder and group.
func deliveryTestSession(t *testing.T) (*fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "c-1")
	startSession(t, dir, "work")
	return wa, dir, strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
}

func TestDeliveryRecordsPersistBeforeSubmission(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)

	rec := delivery.Record{Session: 1, Source: "src-1", Group: group, Harness: "Claude Code", HarnessID: "c-1", Text: "hello", State: delivery.AdmissionQueued}
	if err := store.Begin(rec); err != nil {
		t.Fatalf("begin: %v", err)
	}
	// The attempt is on disk before any harness was called, so a crash cannot erase it.
	got, err := store.Load(1, "src-1")
	if err != nil {
		t.Fatalf("load after begin: %v", err)
	}
	if got.State != delivery.AdmissionQueued || got.Text != "hello" || got.Group != group || got.HarnessID != "c-1" {
		t.Fatalf("record is %+v", got)
	}
	// A second attempt on the same source is refused: one record, one history.
	if err := store.Begin(rec); err == nil {
		t.Fatal("a second begin for one source must be refused")
	}
	// A crash at any later point keeps the attempt: the file is the record.
	raw, err := os.ReadFile(store.Path(1, "src-1"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("record file: %v", err)
	}
}

func TestDeliveryRecordsKeepHistoryAcrossStates(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	rec := delivery.Record{Session: 1, Source: "src-2", Group: group, Harness: "Claude Code", Text: "hi", State: delivery.AdmissionQueued}
	if err := store.Begin(rec); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-2", delivery.AdmissionInflight, "submitting"); err != nil {
		t.Fatalf("inflight: %v", err)
	}
	if err := store.Mark(1, "src-2", delivery.AdmissionConfirmed, "harness took it"); err != nil {
		t.Fatalf("confirmed: %v", err)
	}
	got, err := store.Load(1, "src-2")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != delivery.AdmissionConfirmed || len(got.History) < 3 {
		t.Fatalf("record %+v, want a confirmed record with every state kept", got)
	}
	for _, want := range []string{"queued", "inflight", "confirmed"} {
		if !strings.Contains(strings.Join(got.History, "\n"), want) {
			t.Fatalf("history %v, want %q", got.History, want)
		}
	}
	// An unknown record is not a crash: it is a missing attempt.
	if _, err := store.Load(1, "src-none"); err == nil {
		t.Fatal("loading a record that does not exist must fail")
	}
}

func TestDeliveryToldKeepsAHistoryLineAndBumpsUpdated(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	rec := delivery.Record{Session: 1, Source: "src-told", Group: group, Harness: "Claude Code", Text: "hi", State: delivery.AdmissionQueued}
	if err := store.Begin(rec); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(1, "src-told")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Told(1, "src-told"); err != nil {
		t.Fatalf("told: %v", err)
	}
	got, err := store.Load(1, "src-told")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Told || got.State != delivery.AdmissionQueued {
		t.Fatalf("record %+v, want Told set and the state untouched", got)
	}
	if len(got.History) != len(before.History)+1 || !strings.Contains(got.History[len(got.History)-1], "told the daemon") {
		t.Fatalf("history %v, want one new line saying the daemon was told", got.History)
	}
	if !got.Updated.After(before.Updated) {
		t.Fatalf("Updated %v, want it after %v", got.Updated, before.Updated)
	}
}

func TestDeliveryRecordsRefuseWhatTheyCannotTrust(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	for _, source := range []string{"", "../escape", "a/b", "a\\b", "with space\tand tab", strings.Repeat("x", 129)} {
		if _, err := store.Load(1, source); err == nil {
			t.Fatalf("source %q must be refused", source)
		}
	}
	// A record for another session is a mismatch, never a silent adoption.
	rec := delivery.Record{Session: 2, Source: "src-3", Group: group, Harness: "OMP", Text: "hi", State: delivery.AdmissionQueued}
	if err := store.Begin(rec); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := store.Load(2, "src-3"); err != nil {
		t.Fatalf("load: %v", err)
	}
	// Corrupt and oversized files are refused, not half read.
	if err := os.MkdirAll(filepath.Dir(store.Path(1, "src-bad")), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(1, "src-bad"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(1, "src-bad"); err == nil {
		t.Fatal("a corrupt record must be refused")
	}
	big := bytes.Repeat([]byte("x"), delivery.MaxRecordBytes+1)
	if err := os.WriteFile(store.Path(1, "src-big"), big, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(1, "src-big"); err == nil {
		t.Fatal("an oversized record must be refused")
	}
}

func TestDeliveryRecordsClaimOneSubmitter(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	rec := delivery.Record{Session: 1, Source: "src-4", Group: group, Harness: "Claude Code", Text: "hi", State: delivery.AdmissionQueued}
	if err := store.Begin(rec); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make([]bool, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release, err := store.Claim(1, "src-4")
			if err != nil {
				return
			}
			got[i] = true
			time.Sleep(20 * time.Millisecond)
			release()
		}(i)
	}
	wg.Wait()
	winners := 0
	for _, ok := range got {
		if ok {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d claimers ran at once, want exactly one", winners)
	}
	// Once released, the next claimer gets it.
	release, err := store.Claim(1, "src-4")
	if err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	release()
}

func TestDeliveryRecordsRepliesCommand(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	for _, rec := range []delivery.Record{
		{Session: 1, Source: "src-ok", Group: group, Harness: "Claude Code", Text: "done"},
		{Session: 1, Source: "src-maybe", Group: group, Harness: "Claude Code", Text: "did it land?"},
	} {
		if err := store.Begin(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Mark(1, "src-ok", delivery.AdmissionConfirmed, "harness took it"); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-maybe", delivery.AdmissionUncertain, "no answer"); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "replies", "1")
	if code != 0 {
		t.Fatalf("replies: exit %d (%q)", code, errOut)
	}
	for _, want := range []string{"src-maybe", "uncertain"} {
		if !strings.Contains(out, want) {
			t.Fatalf("replies printed %q, want %q", out, want)
		}
	}
	// A confirmed reply is final: it left the list, but show still reads it from done/.
	if strings.Contains(out, "src-ok") {
		t.Fatalf("replies printed %q, want the confirmed src-ok left out", out)
	}
	if code, out, _ := runTestCLI(t, dir, "replies", "1", "show", "src-ok"); code != 0 || !strings.Contains(out, "confirmed") {
		t.Fatalf("replies show of src-ok: exit %d, out %q", code, out)
	}
	// Inspect one attempt.
	if code, out, _ := runTestCLI(t, dir, "replies", "1", "show", "src-maybe"); code != 0 || !strings.Contains(out, "did it land?") {
		t.Fatalf("replies show: exit %d, out %q", code, out)
	}
	// A manual acceptance keeps the history and ends the doubt.
	if code, out, _ := runTestCLI(t, dir, "replies", "1", "accepted", "src-maybe"); code != 0 {
		t.Fatalf("replies accepted: exit %d, out %q", code, out)
	}
	got, err := store.Load(1, "src-maybe")
	if err != nil || got.State != delivery.AdmissionConfirmed || !strings.Contains(strings.Join(got.History, "\n"), "accepted by hand") {
		t.Fatalf("after accepted: %+v %v", got, err)
	}
	// A retry warns about a second delivery and puts the attempt back to queued.
	code, out, _ = runTestCLI(t, dir, "replies", "1", "retry", "src-maybe")
	if code != 0 || !strings.Contains(out, "duplicate") {
		t.Fatalf("replies retry: exit %d, out %q", code, out)
	}
	got, err = store.Load(1, "src-maybe")
	if err != nil || got.State != delivery.AdmissionQueued || got.Attempts != 1 {
		t.Fatalf("after retry: %+v %v", got, err)
	}
	// Unknown ids and bad arguments are mistakes.
	if code, _, _ := runTestCLI(t, dir, "replies", "1", "show", "nope"); code != 1 {
		t.Fatalf("replies show nope: exit %d, want 1", code)
	}
	if code, _, _ := runTestCLI(t, dir, "replies", "1", "sideways", "src-ok"); code != 2 {
		t.Fatalf("replies sideways: exit %d, want 2", code)
	}
	if code, _, _ := runTestCLI(t, dir, "replies", "0"); code != 2 {
		t.Fatalf("replies 0: exit %d, want 2", code)
	}
}

func TestDeliveryRecordsShowInList(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-u", Group: group, Harness: "Claude Code", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-u", delivery.AdmissionUncertain, "no answer"); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "ls")
	if code != 0 {
		t.Fatalf("ls: exit %d (%q)", code, errOut)
	}
	if !strings.Contains(out, "1 reply uncertain") {
		t.Fatalf("ls printed %q, want the uncertain count", out)
	}
}

// deliveryRecordJSON is the on-disk shape the store writes, pinned so a format change shows.
func TestDeliveryRecordsFileShape(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-5", Group: group, Harness: "OMP", Text: "hi", State: delivery.AdmissionQueued}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.Path(1, "src-5"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("record is not JSON: %v", err)
	}
	for _, key := range []string{"v", "session", "source", "group", "harness", "text", "state", "at"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("record has no %q: %s", key, raw)
		}
	}
	// The folder is private sidecar data: nothing the old application reads.
	if st, err := os.Stat(store.Path(1, "src-5")); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("record mode: %v", err)
	}
	// A record far from its session still lives under the delivery folder.
	if !strings.Contains(store.Path(1, "src-5"), filepath.Join("delivery", "1")) {
		t.Fatalf("record path is %q", store.Path(1, "src-5"))
	}
	_ = context.Background()
}

// A refused reply waits for a person just like an uncertain one, so the count and the list
// show it, and retry and accepted settle it.
func TestDeliveryRecordsRefusedStateIsCountedListedAndSettled(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	for id, state := range map[string]delivery.Admission{"src-r": delivery.AdmissionRefused, "src-u": delivery.AdmissionUncertain, "src-c": delivery.AdmissionConfirmed, "src-h": delivery.AdmissionHeld} {
		if err := store.Begin(delivery.Record{Session: 1, Source: id, Group: group, Harness: "Codex", Text: "text of " + id}); err != nil {
			t.Fatal(err)
		}
		if err := store.Mark(1, id, state, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.Uncertain(1); got != 2 {
		t.Fatalf("uncertain counts %d, want 2: the refused and the uncertain reply", got)
	}
	code, out, _ := runTestCLI(t, dir, "replies", "1")
	if code != 0 || !strings.Contains(out, "src-r · refused") {
		t.Fatalf("replies: exit %d, out %q, want the refused reply listed", code, out)
	}
	if code, _, _ := runTestCLI(t, dir, "replies", "1", "accepted", "src-r"); code != 0 {
		t.Fatalf("accepted: exit %d", code)
	}
	if rec, _ := store.Load(1, "src-r"); rec.State != delivery.AdmissionConfirmed {
		t.Fatalf("src-r is %s after accepted, want confirmed", rec.State)
	}
	if got := store.Uncertain(1); got != 1 {
		t.Fatalf("uncertain counts %d after accepted, want 1", got)
	}
}

// A retry gives a reply a fresh count of refusals, so it gets four new tries.
func TestDeliveryRecordsRetryStartsTheRefusalsOver(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-r", Group: group, Harness: "Codex", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := store.Refuse(1, "src-r", "no"); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, _ := runTestCLI(t, dir, "replies", "1", "retry", "src-r"); code != 0 {
		t.Fatalf("retry: exit %d", code)
	}
	n, err := store.Refuse(1, "src-r", "no again")
	if err != nil || n != 1 {
		t.Fatalf("refusals after a retry: %d, %v, want 1", n, err)
	}
}

// Only a lock held elsewhere is delivery.ErrClaimed. A claim that cannot be made says why.
func TestClaimOutcomes(t *testing.T) {
	_, dir, _ := deliveryTestSession(t)
	store := delivery.NewStore(dir)

	release, err := store.Claim(1, "src-free")
	if err != nil {
		t.Fatalf("free claim: %v", err)
	}
	if _, err := store.Claim(1, "src-free"); !errors.Is(err, delivery.ErrClaimed) {
		t.Errorf("held claim gave %v, want delivery.ErrClaimed", err)
	}
	release()

	if err := os.MkdirAll(store.ClaimPath(1, "src-blocked"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(1, "src-blocked"); err == nil || errors.Is(err, delivery.ErrClaimed) {
		t.Errorf("unopenable claim file gave %v, want a real error", err)
	}

	// The folder itself cannot be made when a file sits where it should be.
	if err := os.WriteFile(filepath.Join(dir, "delivery", "7"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(7, "src-x"); err == nil || errors.Is(err, delivery.ErrClaimed) {
		t.Errorf("unmakable folder gave %v, want a real error", err)
	}

	if _, err := store.Claim(1, "../escape"); err == nil || errors.Is(err, delivery.ErrClaimed) {
		t.Errorf("bad source id gave %v, want a real error", err)
	}
}

// A record nobody can read may hold a reply that never reached the harness, so it counts as
// uncertain and its id is named, whatever way it is unreadable.
func TestUnreadableRecordIsUncertain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-ok", Group: group, Harness: "Claude Code", Text: "fine"}); err != nil {
		t.Fatal(err)
	}
	// Left queued: a confirmed record would move to done/ and leave the listing.
	folder := filepath.Dir(store.Path(1, "src-ok"))
	writes := map[string]func(path string){
		"src-corrupt": func(p string) { os.WriteFile(p, []byte("{not json"), 0600) },
		"src-noread":  func(p string) { os.WriteFile(p, []byte("{}"), 0000) },
		"src-big":     func(p string) { os.WriteFile(p, bytes.Repeat([]byte("x"), delivery.MaxRecordBytes+1), 0600) },
		"src-other": func(p string) {
			os.WriteFile(p, []byte(`{"v":1,"session":2,"source":"src-other","state":"confirmed"}`), 0600)
		},
	}
	for id, write := range writes {
		write(filepath.Join(folder, id+".json"))
	}

	if got := store.Uncertain(1); got != len(writes) {
		t.Fatalf("uncertain counts %d, want %d: one for each unreadable record and none for the valid one", got, len(writes))
	}
	if maybe, refused := store.Waiting(1); maybe != len(writes) || refused != 0 {
		t.Fatalf("waiting says maybe %d refused %d, want %d and 0", maybe, refused, len(writes))
	}
	c := &cli{Env: clienv.Env{Dir: dir}}
	var names []string
	for _, rec := range watching.UncertainReplies(&c.Env, 1) {
		names = append(names, rec.Source)
	}
	ids := strings.Join(names, " ")
	for id := range writes {
		if !strings.Contains(ids, id) {
			t.Fatalf("UncertainReplies %q does not name %s", ids, id)
		}
	}
	if strings.Contains(ids, "src-ok") {
		t.Fatalf("UncertainReplies %q names the valid record", ids)
	}
	// A record with no text is never handed over, and the listing names it without crashing.
	if watching.RetryWaiting(&c.Env, 1) {
		t.Fatal("RetryWaiting counted an unreadable record")
	}
	code, out, _ := runTestCLI(t, dir, "replies", "1")
	if code != 0 || !strings.Contains(out, "src-corrupt · unreadable") || !strings.Contains(out, "src-ok · queued") {
		t.Fatalf("replies: exit %d, out %q, want the unreadable record named beside the valid one", code, out)
	}
}

// deliveryFile is where a record file of one session sits, in the open folder or in done/.
func deliveryFile(dir string, n int, source string, done bool) string {
	parts := []string{dir, "delivery", strconv.Itoa(n)}
	if done {
		parts = append(parts, delivery.DoneDir)
	}
	return filepath.Join(append(parts, source+".json")...)
}

// A record that becomes confirmed leaves the open folder; every other state stays in it.
func TestConfirmedRecordMovesToDone(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	states := map[string]delivery.Admission{
		"src-c": delivery.AdmissionConfirmed, "src-u": delivery.AdmissionUncertain, "src-r": delivery.AdmissionRefused,
		"src-h": delivery.AdmissionHeld, "src-i": delivery.AdmissionInflight, "src-q": delivery.AdmissionQueued,
	}
	for id, state := range states {
		if err := store.Begin(delivery.Record{Session: 1, Source: id, Group: group, Harness: "Codex", Text: "text of " + id}); err != nil {
			t.Fatal(err)
		}
		if state != delivery.AdmissionQueued {
			if err := store.Mark(1, id, state, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for id, state := range states {
		wantDone := state == delivery.AdmissionConfirmed
		if got := statedir.FileExists(deliveryFile(dir, 1, id, true)); got != wantDone {
			t.Fatalf("%s (%s): record in done/ is %v, want %v", id, state, got, wantDone)
		}
		if got := statedir.FileExists(deliveryFile(dir, 1, id, false)); got == wantDone {
			t.Fatalf("%s (%s): record in the open folder is %v, want %v", id, state, got, !wantDone)
		}
		if rec, err := store.Load(1, id); err != nil || rec.State != state {
			t.Fatalf("load %s: %+v %v, want state %s", id, rec, err, state)
		}
	}
	// The claim file stays where claimPath says, so the lock keeps its identity.
	if !statedir.FileExists(store.ClaimPath(1, "src-c")) {
		t.Fatal("the claim file of the moved record is gone")
	}
	// The list calls read the open folder only.
	recs, err := store.List(1)
	if err != nil || len(recs) != len(states)-1 {
		t.Fatalf("list holds %d records (%v), want %d without the confirmed one", len(recs), err, len(states)-1)
	}
	for _, rec := range recs {
		if rec.Source == "src-c" {
			t.Fatal("list returned the confirmed record")
		}
	}
	if maybe, refused := store.Waiting(1); maybe != 2 || refused != 1 {
		t.Fatalf("waiting %d/%d, want 2 uncertain or inflight and 1 refused", maybe, refused)
	}
	code, out, _ := runTestCLI(t, dir, "replies", "1")
	if code != 0 || strings.Contains(out, "src-c") || !strings.Contains(out, "src-u · uncertain") {
		t.Fatalf("bare replies: exit %d, out %q, want the open ones without src-c", code, out)
	}
	// show reads both folders.
	code, out, _ = runTestCLI(t, dir, "replies", "1", "show", "src-c")
	if code != 0 || !strings.Contains(out, "text of src-c") {
		t.Fatalf("replies show of a done record: exit %d, out %q", code, out)
	}
}

// Every method that reads a record finds it in done/, and a write keeps it there.
func TestDoneRecordIsFoundAndStaysInDone(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-d", Group: group, Harness: "Codex", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-d", delivery.AdmissionConfirmed, "took it"); err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-d", Group: group, Harness: "Codex", Text: "again"}); err == nil {
		t.Fatal("begin accepted a source whose record sits in done/")
	}
	if err := store.Told(1, "src-d"); err != nil {
		t.Fatalf("told: %v", err)
	}
	if err := store.Mark(1, "src-d", delivery.AdmissionConfirmed, "again"); err != nil {
		t.Fatalf("mark: %v", err)
	}
	rec, err := store.Load(1, "src-d")
	if err != nil || !rec.Told || rec.State != delivery.AdmissionConfirmed {
		t.Fatalf("load: %+v %v", rec, err)
	}
	if !statedir.FileExists(deliveryFile(dir, 1, "src-d", true)) || statedir.FileExists(deliveryFile(dir, 1, "src-d", false)) {
		t.Fatal("a write put the confirmed record back in the open folder")
	}
}

// Anything that takes a record out of confirmed puts it back where the lists look.
func TestRetryOfADoneRecordReopensIt(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-d", Group: group, Harness: "Codex", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-d", delivery.AdmissionConfirmed, "took it"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runTestCLI(t, dir, "replies", "1", "retry", "src-d"); code != 0 {
		t.Fatalf("retry: exit %d", code)
	}
	if !statedir.FileExists(deliveryFile(dir, 1, "src-d", false)) || statedir.FileExists(deliveryFile(dir, 1, "src-d", true)) {
		t.Fatal("a retried record is not alone in the open folder")
	}
	if rec, err := store.Load(1, "src-d"); err != nil || rec.State != delivery.AdmissionQueued || rec.Attempts != 1 {
		t.Fatalf("after retry: %+v %v", rec, err)
	}
	// A reroute can also mark a done record held; it must be listed again.
	if err := store.Mark(1, "src-d", delivery.AdmissionConfirmed, "again"); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-d", delivery.AdmissionUncertain, "unclear"); err != nil {
		t.Fatal(err)
	}
	if got := store.Uncertain(1); got != 1 {
		t.Fatalf("uncertain counts %d, want the reopened record", got)
	}
}

// While another process holds the claim the record is not moved; it stays open, still
// confirmed, and moves at the next write after the lock is free.
func TestConfirmedRecordIsNotMovedWhileClaimed(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "src-l", Group: group, Harness: "Codex", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	release, err := store.Claim(1, "src-l")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-l", delivery.AdmissionConfirmed, "took it"); err != nil {
		t.Fatal(err)
	}
	if !statedir.FileExists(deliveryFile(dir, 1, "src-l", false)) || statedir.FileExists(deliveryFile(dir, 1, "src-l", true)) {
		t.Fatal("the record moved while its claim was held")
	}
	if rec, err := store.Load(1, "src-l"); err != nil || rec.State != delivery.AdmissionConfirmed {
		t.Fatalf("held record: %+v %v, want it saved as confirmed", rec, err)
	}
	release()
	if err := store.Told(1, "src-l"); err != nil {
		t.Fatal(err)
	}
	if !statedir.FileExists(deliveryFile(dir, 1, "src-l", true)) || statedir.FileExists(deliveryFile(dir, 1, "src-l", false)) {
		t.Fatal("the record did not move once the claim was free")
	}
}

// accepted --all confirms every reply that only waits for the agent to say it read it, and
// leaves every reply a person must look at.
func TestRepliesAcceptedAllConfirmsOnlyPlainUncertainReplies(t *testing.T) {
	dir := t.TempDir()
	store := delivery.NewStore(dir)
	begin := func(id string) {
		t.Helper()
		if err := store.Begin(delivery.Record{Session: 1, Source: id, Harness: "Claude Code", Text: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"u1", "u2", "parked", "refused", "inflight", "queued", "done"} {
		begin(id)
	}
	for id, st := range map[string]delivery.Admission{"u1": delivery.AdmissionUncertain, "u2": delivery.AdmissionUncertain, "refused": delivery.AdmissionRefused, "inflight": delivery.AdmissionInflight, "done": delivery.AdmissionConfirmed} {
		if err := store.Mark(1, id, st, "set up"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Park(1, "parked", delivery.AdmissionUncertain, "set aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(1, "broken"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "replies", "1", "accepted", "--all")
	if code != 0 {
		t.Fatalf("exit %d (%q %q)", code, out, errOut)
	}
	if !strings.Contains(out, "u1 accepted") || !strings.Contains(out, "u2 accepted") {
		t.Fatalf("out %q, want both plain uncertain replies named", out)
	}
	want := map[string]delivery.Admission{"u1": delivery.AdmissionConfirmed, "u2": delivery.AdmissionConfirmed, "parked": delivery.AdmissionUncertain, "refused": delivery.AdmissionRefused, "inflight": delivery.AdmissionInflight, "queued": delivery.AdmissionQueued, "done": delivery.AdmissionConfirmed}
	for id, st := range want {
		rec, err := store.Load(1, id)
		if err != nil || rec.State != st {
			t.Errorf("%s is %v %v, want %v", id, rec.State, err, st)
		}
	}
	if strings.Contains(out, "parked") || strings.Contains(out, "broken") {
		t.Fatalf("out %q names a reply a person must look at", out)
	}
	// The one-id form still works.
	begin("one")
	store.Mark(1, "one", delivery.AdmissionUncertain, "set up")
	if code, out, _ := runTestCLI(t, dir, "replies", "1", "accepted", "one"); code != 0 || !strings.Contains(out, "one accepted") {
		t.Fatalf("one-id accept: exit %d %q", code, out)
	}
}
