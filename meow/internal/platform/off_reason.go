package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/statedir"
)

// OffReason says why the daemon turned itself off. Empty means the user did it with walkie
// daemon off, or the mark could not be read.
type OffReason string

// The three ways WhatsApp refuses the link. After each the library does not connect again on
// its own, so the daemon stops and waits for the user.
const (
	// OffReplaced: another client took this linked device's connection.
	OffReplaced OffReason = "replaced"
	// OffBanned: WhatsApp banned the account for a while.
	OffBanned OffReason = "banned"
	// OffOutdated: WhatsApp no longer takes this version of the library.
	OffOutdated OffReason = "outdated"
)

// BanHoldWithNoEnd is how long a ban with no end time keeps walkie daemon on from running.
// WhatsApp can send a ban with no end. One hour is a guess: long enough that a quick daemon
// on does not hit the ban again at once, short enough that the user is not stuck for a day.
const BanHoldWithNoEnd = time.Hour

// maxOffMarkBytes is the most a mark may hold. A real one is under 100 bytes, so a bigger
// file is not a mark walkie wrote and is not read.
const maxOffMarkBytes = 512

// offTimeLayout is how a ban's end is shown: local time, to the minute, with the zone.
const offTimeLayout = "2006-01-02 15:04 MST"

// OffState is what the off mark says.
type OffState struct {
	Reason  OffReason
	Stopped time.Time
	// Until is the end WhatsApp gave for a ban. It is zero when it gave none.
	Until time.Time
}

// offMarkJSON is the mark on disk, in whole seconds.
type offMarkJSON struct {
	Reason  OffReason `json:"reason"`
	Stopped int64     `json:"stopped"`
	Until   int64     `json:"until,omitempty"`
}

func offMarkPath(dir string) string { return filepath.Join(dir, "meow-off") }

// WriteOffMark writes the off mark with a reason in it. The mark is what keeps every start
// down, so it is flushed to disk before the daemon exits.
func WriteOffMark(dir string, st OffState) error {
	rec := offMarkJSON{Reason: st.Reason, Stopped: st.Stopped.Unix()}
	if !st.Until.IsZero() {
		rec.Until = st.Until.Unix()
	}
	if !rec.valid() {
		return fmt.Errorf("cannot write the off mark: %q is not a reason walkie knows", st.Reason)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("cannot write the off mark: %w", err)
	}
	if err := statedir.WriteTemp(offMarkPath(dir), data, true); err != nil {
		return fmt.Errorf("cannot write the off mark: %w", err)
	}
	return nil
}

// ReadOffMark says whether the off mark is there and what it holds. A mark that is there is
// always off. One walkie cannot read, the user's empty one among them, is off with no reason.
func ReadOffMark(dir string) (OffState, bool) {
	path := offMarkPath(dir)
	if _, err := os.Stat(path); err != nil {
		return OffState{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return OffState{}, true
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxOffMarkBytes+1))
	if err != nil || len(data) > maxOffMarkBytes {
		return OffState{}, true
	}
	var rec offMarkJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	// A second value after the first means the file is not one mark.
	if dec.Decode(&rec) != nil || dec.Decode(&struct{}{}) != io.EOF || !rec.valid() {
		return OffState{}, true
	}
	st := OffState{Reason: rec.Reason, Stopped: time.Unix(rec.Stopped, 0)}
	if rec.Until != 0 {
		st.Until = time.Unix(rec.Until, 0)
	}
	return st, true
}

// valid says the mark is one walkie writes: a known reason, a stop time, and an end only on
// a ban, never before its stop.
func (r offMarkJSON) valid() bool {
	switch r.Reason {
	case OffReplaced, OffOutdated:
		return r.Stopped > 0 && r.Until == 0
	case OffBanned:
		return r.Stopped > 0 && (r.Until == 0 || r.Until >= r.Stopped)
	}
	return false
}

// banEnd is when a ban stops holding walkie daemon on back. A ban with no end holds for
// BanHoldWithNoEnd from the stop.
func (st OffState) banEnd() time.Time {
	if !st.Until.IsZero() {
		return st.Until
	}
	return st.Stopped.Add(BanHoldWithNoEnd)
}

// BanHolds says whether a ban still keeps the daemon off at now.
func (st OffState) BanHolds(now time.Time) bool {
	return st.Reason == OffBanned && now.Before(st.banEnd())
}

// Line is the one line a user sees for this mark: why the daemon is off and the next step.
// A mark with no reason gives the line the user's own off always gave.
func (st OffState) Line(now time.Time) string {
	const off = "walkie daemon is off: "
	switch st.Reason {
	case OffReplaced:
		return off + "another walkie took the WhatsApp link; run walkie daemon on here to take it back"
	case OffOutdated:
		return off + "WhatsApp no longer takes this walkie; run walkie update, then walkie daemon on"
	case OffBanned:
		end := st.banEnd().Local().Format(offTimeLayout)
		switch {
		case !st.BanHolds(now):
			return off + "WhatsApp banned this account until " + end + "; that time has passed, so run walkie daemon on"
		case st.Until.IsZero():
			return off + "WhatsApp banned this account and gave no end time; walkie stays off until " + end
		}
		return off + "WhatsApp banned this account until " + end + "; walkie stays off until then"
	}
	return ErrMeowOff.Error()
}

// Err is the error a start gives for this mark. It is ErrMeowOff for the user's own off, and
// for a reason it says the reason while errors.Is still finds ErrMeowOff.
func (st OffState) Err(now time.Time) error {
	if st.Reason == "" {
		return ErrMeowOff
	}
	return &offError{line: st.Line(now)}
}

// offError is ErrMeowOff with the line of the mark's reason.
type offError struct{ line string }

func (e *offError) Error() string { return e.line }

func (e *offError) Unwrap() error { return ErrMeowOff }
