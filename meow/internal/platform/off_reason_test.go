package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every mark the daemon can write, and every mark it cannot read, is read back here. None
// may read as on, and none may show its raw bytes to the user.
func TestOffMarkReadsBackEveryContent(t *testing.T) {
	t.Parallel()
	now := time.Unix(time.Now().Unix(), 0)
	banEnd := now.Add(3 * time.Hour)
	passedEnd := now.Add(-time.Hour)
	noEndHold := now.Add(-10 * time.Minute).Add(BanHoldWithNoEnd)
	// A file far larger than a mark: a good mark padded with spaces, so only the size is wrong.
	huge := `{"reason":"replaced","stopped":5}` + strings.Repeat(" ", 64*1024)
	rows := []struct {
		name string
		// write is the mark the daemon writes; raw is used instead when it is nil.
		write *OffState
		raw   *string
		// off says the mark is there at all.
		off bool
		// reason is what the mark reads as; empty is off with no reason.
		reason OffReason
		// holds says a ban still keeps walkie daemon on from running.
		holds bool
		// line must be the whole line when exact, or appear in it when not.
		line  string
		exact bool
	}{
		{name: "no file", off: false},
		{name: "an empty file", raw: ptr(""), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "replaced", write: &OffState{Reason: OffReplaced, Stopped: now}, off: true, reason: OffReplaced, line: "another walkie took the WhatsApp link; run walkie daemon on here to take it back"},
		{name: "outdated", write: &OffState{Reason: OffOutdated, Stopped: now}, off: true, reason: OffOutdated, line: "WhatsApp no longer takes this walkie; run walkie update, then walkie daemon on"},
		{name: "banned with an end", write: &OffState{Reason: OffBanned, Stopped: now, Until: banEnd}, off: true, reason: OffBanned, holds: true, line: "WhatsApp banned this account until " + banEnd.Local().Format(offTimeLayout) + "; walkie stays off until then"},
		{name: "banned with no end", write: &OffState{Reason: OffBanned, Stopped: now.Add(-10 * time.Minute)}, off: true, reason: OffBanned, holds: true, line: "until " + noEndHold.Local().Format(offTimeLayout)},
		{name: "banned with no end, an hour later", write: &OffState{Reason: OffBanned, Stopped: now.Add(-2 * time.Hour)}, off: true, reason: OffBanned, line: "run walkie daemon on"},
		{name: "banned and the end has passed", write: &OffState{Reason: OffBanned, Stopped: now.Add(-2 * time.Hour), Until: passedEnd}, off: true, reason: OffBanned, line: "run walkie daemon on"},
		{name: "cut-off JSON", raw: ptr(`{"reason":"banned","stoppedXQZ`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "JSON with a field walkie does not know", raw: ptr(`{"reason":"replaced","stopped":5,"extraXQZ":1}`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "a JSON list", raw: ptr(`["replaced","XQZ"]`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "a reason walkie does not know", raw: ptr(`{"reason":"XQZ","stopped":5}`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "a reason with no stop time", raw: ptr(`{"reason":"replaced"}`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "a ban end before its stop", raw: ptr(`{"reason":"banned","stopped":500,"until":400}`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "an end on a mark that is no ban", raw: ptr(`{"reason":"replaced","stopped":5,"until":9}`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "two marks in one file", raw: ptr(`{"reason":"replaced","stopped":5}{"reason":"XQZ"}`), off: true, line: ErrMeowOff.Error(), exact: true},
		{name: "a file far larger than a mark", raw: &huge, off: true, line: ErrMeowOff.Error(), exact: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestMark(t, dir, row.write, row.raw)
			st, off := ReadOffMark(dir)
			if off != row.off {
				t.Fatalf("off = %v, want %v", off, row.off)
			}
			if !off {
				return
			}
			if st.Reason != row.reason {
				t.Fatalf("reason = %q, want %q", st.Reason, row.reason)
			}
			if got := st.BanHolds(now); got != row.holds {
				t.Fatalf("ban holds = %v, want %v", got, row.holds)
			}
			line := st.Line(now)
			if row.exact && line != row.line || !strings.Contains(line, row.line) {
				t.Fatalf("line = %q, want %q", line, row.line)
			}
			// A user never sees the bytes of a mark walkie could not read.
			if strings.Contains(line, "XQZ") || !strings.HasPrefix(line, "walkie daemon is off") {
				t.Fatalf("line %q is not one walkie wrote", line)
			}
		})
	}
}

// The daemon writes the mark through a temp file at 0600, like every state file.
func TestOffMarkIsWrittenPrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := WriteOffMark(dir, OffState{Reason: OffOutdated, Stopped: time.Now()}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "meow-off"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mark mode = %v, want 0600", info.Mode().Perm())
	}
	if err := WriteOffMark(dir, OffState{Reason: "XQZ", Stopped: time.Now()}); err == nil {
		t.Fatal("a reason walkie does not know must not be written")
	}
}

// Whatever bytes the mark holds, it reads as off, with a reason walkie knows or none.
func FuzzReadOffMark(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte(`{"reason":"banned","stopped":5,"until":9}`))
	f.Add([]byte(`{"reason":"replaced","stopped":5}`))
	f.Add([]byte(`{"reason":"banned","stopp`))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "meow-off"), data, 0600); err != nil {
			t.Fatal(err)
		}
		st, off := ReadOffMark(dir)
		if !off {
			t.Fatal("a mark that is there read as on")
		}
		switch st.Reason {
		case "", OffReplaced, OffBanned, OffOutdated:
		default:
			t.Fatalf("read a reason walkie does not know: %q", st.Reason)
		}
		if !strings.HasPrefix(st.Line(time.Now()), "walkie daemon is off") {
			t.Fatalf("line %q is not one walkie wrote", st.Line(time.Now()))
		}
	})
}

// writeTestMark puts a mark in dir: the daemon's own write, raw bytes, or nothing.
func writeTestMark(t *testing.T, dir string, st *OffState, raw *string) {
	t.Helper()
	switch {
	case st != nil:
		if err := WriteOffMark(dir, *st); err != nil {
			t.Fatal(err)
		}
	case raw != nil:
		if err := os.WriteFile(filepath.Join(dir, "meow-off"), []byte(*raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func ptr(s string) *string { return &s }
