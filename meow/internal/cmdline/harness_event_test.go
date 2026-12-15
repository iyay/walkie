package cmdline

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// harnessEventRig is a state folder with one session numbered 1 that holds a harness id and no
// watcher.
type harnessEventRig struct {
	dir string
}

func newHarnessEventRig(t *testing.T, harnessID string) *harnessEventRig {
	t.Helper()
	dir := t.TempDir()
	d := newCLI(dir).SessionDir(1)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteFile(filepath.Join(d, "harness-id"), harnessID+"\n"); err != nil {
		t.Fatal(err)
	}
	return &harnessEventRig{dir: dir}
}

// run feeds stdin to one harness-event command and returns its exit code and both outputs.
func (r *harnessEventRig) run(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("WALKIE_STATE", r.dir)
	var out, errOut bytes.Buffer
	code := RunCLI(context.Background(), append([]string{"harness-event"}, args...), strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func (r *harnessEventRig) session() string { return newCLI(r.dir).SessionDir(1) }

// stored is the error record of session 1, or nil when there is none.
func (r *harnessEventRig) stored(t *testing.T) *harnesskit.HarnessError {
	t.Helper()
	rec, ok := harnessrt.ReadHarnessError(r.session())
	if !ok {
		return nil
	}
	return rec
}

// fakeHarnessClock fixes the clock of the error record for one test.
func fakeHarnessClock(t *testing.T, now time.Time) {
	t.Helper()
	old := harnessrt.HarnessNow
	harnessrt.HarnessNow = func() time.Time { return now }
	t.Cleanup(func() { harnessrt.HarnessNow = old })
}

var harnessEventStart = time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)

func TestHarnessEventFailedWritesTheRecordWithoutAWatcher(t *testing.T) {
	fakeHarnessClock(t, harnessEventStart)
	r := newHarnessEventRig(t, "own-id")
	code, out, _ := r.run(t, `{"id":"own-id","kind":"rate_limit","text":"429 slow down"}`, "--harness", "Claude Code", "failed")
	if code != 0 || out != "" {
		t.Fatalf("exit %d, stdout %q; want 0 and nothing", code, out)
	}
	got := r.stored(t)
	if got == nil {
		t.Fatal("no harness-error file was written")
	}
	want := harnesskit.HarnessError{Kind: "rate_limit", Text: "429 slow down", At: harnessEventStart, Final: true}
	if *got != want {
		t.Fatalf("record %+v, want %+v", *got, want)
	}
}

// files lists every file under the state folder, so a test can see nothing else was written.
func (r *harnessEventRig) files(t *testing.T) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(r.dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(r.dir, path)
			found = append(found, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestHarnessEventWritesNothingWhenNoSessionTakesTheInput(t *testing.T) {
	fakeHarnessClock(t, harnessEventStart)
	oversize := `{"id":"own-id","kind":"error","text":"` + strings.Repeat("x", 64<<10) + `"}`
	cases := []struct {
		name  string
		stdin string
		stop  bool
	}{
		{"no session holds that harness id", `{"id":"other-id","kind":"error","text":"boom"}`, false},
		{"session is paused with a stop mark", `{"id":"own-id","kind":"error","text":"boom"}`, true},
		{"empty stdin", ``, false},
		{"broken json", `{"id":"own-id","kind":`, false},
		{"json array, not an object", `["own-id"]`, false},
		{"json string, not an object", `"own-id"`, false},
		{"empty id", `{"id":"","kind":"error","text":"boom"}`, false},
		{"missing id", `{"kind":"error","text":"boom"}`, false},
		{"stdin over 64 KiB", oversize, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newHarnessEventRig(t, "own-id")
			if tc.stop {
				if err := statedir.WriteFile(filepath.Join(r.session(), "stop"), ""); err != nil {
					t.Fatal(err)
				}
			}
			before := strings.Join(r.files(t), ",")
			code, out, _ := r.run(t, tc.stdin, "--harness", "Claude Code", "failed")
			if code != 0 || out != "" {
				t.Fatalf("exit %d, stdout %q; want 0 and nothing", code, out)
			}
			if after := strings.Join(r.files(t), ","); after != before {
				t.Fatalf("files changed from %q to %q", before, after)
			}
		})
	}
}

func TestHarnessEventStoresAnUnknownKindAsError(t *testing.T) {
	fakeHarnessClock(t, harnessEventStart)
	for _, kind := range []string{"rate_limit", "usage_limit", "auth", "server_error", "network", "error"} {
		r := newHarnessEventRig(t, "own-id")
		r.run(t, `{"id":"own-id","kind":"`+kind+`","text":"boom"}`, "--harness", "Codex", "failed")
		if got := r.stored(t); got == nil || got.Kind != kind {
			t.Fatalf("kind %q stored as %+v", kind, got)
		}
	}
	for _, kind := range []string{"", "weird", "Rate_Limit"} {
		r := newHarnessEventRig(t, "own-id")
		r.run(t, `{"id":"own-id","kind":"`+kind+`","text":"boom"}`, "--harness", "Codex", "failed")
		if got := r.stored(t); got == nil || got.Kind != "error" {
			t.Fatalf("kind %q stored as %+v, want error", kind, got)
		}
	}
}

func TestHarnessEventOnlyClaudeCodeIsFinal(t *testing.T) {
	fakeHarnessClock(t, harnessEventStart)
	for harness, final := range map[string]bool{"Claude Code": true, "Codex": false, "omp": false, "pi": false, "OpenCode": false} {
		r := newHarnessEventRig(t, "own-id")
		r.run(t, `{"id":"own-id","kind":"auth","text":"boom"}`, "--harness", harness, "failed")
		if got := r.stored(t); got == nil || got.Final != final {
			t.Fatalf("%s: record %+v, want final %v", harness, got, final)
		}
	}
}

func TestHarnessEventSecondFailureKeepsTheFirstTimeOfAHeldRecord(t *testing.T) {
	r := newHarnessEventRig(t, "own-id")
	fakeHarnessClock(t, harnessEventStart)
	r.run(t, `{"id":"own-id","kind":"network","text":"first"}`, "--harness", "omp", "failed")
	fakeHarnessClock(t, harnessEventStart.Add(90*time.Second))
	r.run(t, `{"id":"own-id","kind":"rate_limit","text":"second"}`, "--harness", "omp", "failed")
	want := harnesskit.HarnessError{Kind: "rate_limit", Text: "second", At: harnessEventStart, Final: false}
	if got := r.stored(t); got == nil || *got != want {
		t.Fatalf("record %+v, want %+v", got, want)
	}
}

func TestHarnessEventOkClearsAHeldRecordAndKeepsAFinalOne(t *testing.T) {
	fakeHarnessClock(t, harnessEventStart)
	held := newHarnessEventRig(t, "own-id")
	held.run(t, `{"id":"own-id","kind":"network","text":"boom"}`, "--harness", "omp", "failed")
	code, out, _ := held.run(t, `{"id":"own-id"}`, "--harness", "omp", "ok")
	if code != 0 || out != "" {
		t.Fatalf("ok: exit %d, stdout %q", code, out)
	}
	if got := held.stored(t); got != nil {
		t.Fatalf("a held record survived ok: %+v", got)
	}

	final := newHarnessEventRig(t, "own-id")
	final.run(t, `{"id":"own-id","kind":"auth","text":"boom"}`, "--harness", "Claude Code", "failed")
	final.run(t, `{"id":"own-id"}`, "--harness", "Claude Code", "ok")
	if got := final.stored(t); got == nil || !got.Final {
		t.Fatalf("a final record did not survive ok: %+v", got)
	}

	none := newHarnessEventRig(t, "own-id")
	if code, out, _ := none.run(t, `{"id":"own-id"}`, "--harness", "omp", "ok"); code != 0 || out != "" {
		t.Fatalf("ok with no record: exit %d, stdout %q", code, out)
	}
}

// holdStamp writes a time file into the folder of session 1, with the clock moved so the stamp
// is not in the future.
func (r *harnessEventRig) holdStamp(t *testing.T, name string, at time.Time) {
	t.Helper()
	old := clienv.RetryNow
	clienv.RetryNow = func() time.Time { return at }
	t.Cleanup(func() { clienv.RetryNow = old })
	watching.TouchStamp(&newCLI(r.dir).Env, 1, name)
}

func TestHarnessEventStartsAFreshRecordWhenAnOrderCameAfterTheHeldOne(t *testing.T) {
	r := newHarnessEventRig(t, "own-id")
	fakeHarnessClock(t, harnessEventStart)
	r.run(t, `{"id":"own-id","kind":"network","text":"first"}`, "--harness", "omp", "failed")
	// The user sends a new order after the held record.
	r.holdStamp(t, "last-item", harnessEventStart.Add(30*time.Second))
	fakeHarnessClock(t, harnessEventStart.Add(90*time.Second))
	r.run(t, `{"id":"own-id","kind":"rate_limit","text":"second"}`, "--harness", "omp", "failed")
	want := harnesskit.HarnessError{Kind: "rate_limit", Text: "second", At: harnessEventStart.Add(90 * time.Second)}
	if got := r.stored(t); got == nil || *got != want {
		t.Fatalf("record %+v, want a fresh one %+v", got, want)
	}
}

func TestHarnessEventKeepsTheTimeOfAHeldRecordWhenNoOrderCameAfterIt(t *testing.T) {
	r := newHarnessEventRig(t, "own-id")
	fakeHarnessClock(t, harnessEventStart)
	r.run(t, `{"id":"own-id","kind":"network","text":"first"}`, "--harness", "omp", "failed")
	r.holdStamp(t, "last-item", harnessEventStart.Add(-30*time.Second))
	fakeHarnessClock(t, harnessEventStart.Add(90*time.Second))
	r.run(t, `{"id":"own-id","kind":"rate_limit","text":"second"}`, "--harness", "omp", "failed")
	if got := r.stored(t); got == nil || !got.At.Equal(harnessEventStart) {
		t.Fatalf("record %+v, want the first time %v kept", got, harnessEventStart)
	}
}

// holdRetryFile puts a notice back-off file in the folder of session 1.
func (r *harnessEventRig) holdRetryFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(r.session(), harnessrt.NoticeRetryFile)
	if err := statedir.WriteFile(path, `{"next":987654321,"wait":30}`); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHarnessEventClearsTheNoticeWaitOnlyWhenItEndsTheError(t *testing.T) {
	const failedBody = `{"id":"own-id","kind":"network","text":"boom"}`
	cases := []struct {
		name string
		// setup runs before the event under test and may hold a record and a newer order.
		setup     func(t *testing.T, r *harnessEventRig)
		event     string
		harness   string
		wantRetry bool
	}{
		{"ok removes a held record and the retry file", func(t *testing.T, r *harnessEventRig) {
			r.run(t, failedBody, "--harness", "omp", "failed")
		}, "ok", "omp", false},
		{"ok on a final record keeps the retry file", func(t *testing.T, r *harnessEventRig) {
			r.run(t, failedBody, "--harness", "Claude Code", "failed")
		}, "ok", "Claude Code", true},
		{"ok with no record keeps the retry file", func(t *testing.T, r *harnessEventRig) {}, "ok", "omp", true},
		{"failed after a newer order removes the retry file", func(t *testing.T, r *harnessEventRig) {
			r.run(t, failedBody, "--harness", "omp", "failed")
			r.holdStamp(t, "last-item", harnessEventStart.Add(30*time.Second))
		}, "failed", "omp", false},
		{"failed after a newer order on a final record removes the retry file", func(t *testing.T, r *harnessEventRig) {
			r.run(t, failedBody, "--harness", "Claude Code", "failed")
			r.holdStamp(t, "last-item", harnessEventStart.Add(30*time.Second))
		}, "failed", "Claude Code", false},
		{"failed that keeps the held time keeps the retry file", func(t *testing.T, r *harnessEventRig) {
			r.run(t, failedBody, "--harness", "omp", "failed")
			r.holdStamp(t, "last-item", harnessEventStart.Add(-30*time.Second))
		}, "failed", "omp", true},
		{"failed with no held record keeps the retry file", func(t *testing.T, r *harnessEventRig) {
			r.holdStamp(t, "last-item", harnessEventStart.Add(30*time.Second))
		}, "failed", "omp", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newHarnessEventRig(t, "own-id")
			fakeHarnessClock(t, harnessEventStart)
			tc.setup(t, r)
			retry := r.holdRetryFile(t)
			fakeHarnessClock(t, harnessEventStart.Add(90*time.Second))
			r.run(t, failedBody, "--harness", tc.harness, tc.event)
			if got := statedir.FileExists(retry); got != tc.wantRetry {
				t.Fatalf("retry file present %v, want %v", got, tc.wantRetry)
			}
		})
	}
}
