package harnessrt

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
)

// HarnessErrorFile is the session file that holds the last failed turn of the harness.
const HarnessErrorFile = "harness-error"

// HarnessNow is the clock for the error record. A variable, so a test can fake time.
var HarnessNow = time.Now

// ReadHarnessError reads a session's error record. A missing or broken file is no record.
func ReadHarnessError(d string) (*harnesskit.HarnessError, bool) {
	var rec harnesskit.HarnessError
	if json.Unmarshal([]byte(statedir.SessionFile(d, HarnessErrorFile)), &rec) != nil {
		return nil, false
	}
	return &rec, true
}

// harnessEventLimit is the most stdin the command reads. A bigger payload is not one of ours.
const harnessEventLimit = 64 << 10

// harnessKinds are the kinds a hook may report. Anything else is stored as "error".
var harnessKinds = map[string]bool{
	"rate_limit": true, "usage_limit": true, "auth": true, "server_error": true, "network": true, "error": true,
}

// HarnessEvent records one failed turn of a harness, or clears a held one after a good turn.
// It always exits 0 and prints nothing, so a hook that calls it never gets in the harness's way.
func HarnessEvent(c *clienv.Env, in io.Reader, args []string) int {
	harness, event, from := "", "", ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--harness" && i+1 < len(args):
			harness = args[i+1]
			i++
		case args[i] == "--from" && i+1 < len(args):
			from = args[i+1]
			i++
		case event == "":
			event = args[i]
		}
	}
	// With --from the hook payload says whether the turn failed. Without it the word does.
	if in == nil || (from == "" && event != "failed" && event != "ok") {
		return 0
	}
	// One byte past the limit tells a payload that is too big from one that fits exactly.
	data, err := io.ReadAll(io.LimitReader(in, harnessEventLimit+1))
	if err != nil || len(data) > harnessEventLimit {
		return 0
	}
	var payload struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if from != "" {
		hook, ok := harnesskit.MapHarnessHook(from, data)
		if !ok {
			return 0
		}
		event = hook.Event
		payload.ID, payload.Kind, payload.Text = hook.ID, hook.Kind, hook.Text
	} else if json.Unmarshal(data, &payload) != nil {
		return 0
	}
	if payload.ID == "" {
		return 0
	}
	d := sessionForHarnessID(c, payload.ID)
	if d == "" {
		return 0
	}
	path := filepath.Join(d, HarnessErrorFile)
	held, hasRecord := ReadHarnessError(d)
	if event == "ok" {
		// A final error stays: the harness gave up, so a later good turn does not undo it.
		if hasRecord && !held.Final {
			os.Remove(path)
			// The error the daemon was waiting on is gone, so its wait goes too.
			os.Remove(filepath.Join(d, NoticeRetryFile))
		}
		return 0
	}
	kind := payload.Kind
	if !harnessKinds[kind] {
		kind = "error"
	}
	rec := harnesskit.HarnessError{Kind: kind, Text: payload.Text, At: HarnessNow(), Final: harness == "Claude Code"}
	// A retry must not push the hold back, so a held record keeps its first time. A new order
	// since then means a new turn failed, so it starts its own record and its own hold.
	newOrder := hasRecord && OrderSince(d, held.At)
	if hasRecord && !held.Final && !newOrder {
		rec.At = held.At
	}
	// A new turn's notice must not sit behind the wait of the old error.
	if newOrder {
		os.Remove(filepath.Join(d, NoticeRetryFile))
	}
	out, err := json.Marshal(rec)
	if err != nil {
		return 0
	}
	statedir.WriteFile(path, string(out))
	return 0
}

// OrderSince says whether an order or reaction reached the session in folder d after at.
func OrderSince(d string, at time.Time) bool {
	last, ok := clienv.ReadStampIn(d, "last-item")
	return ok && last.After(at)
}

// sessionForHarnessID is the folder of the session that recorded this harness id, empty when
// none did. A paused session (a stop mark) does not count. A running watcher is not needed:
// the Claude Code watcher exits as each order arrives, which is just when a turn may fail.
func sessionForHarnessID(c *clienv.Env, id string) string {
	for n := 1; n <= statedir.MaxSession; n++ {
		d := c.SessionDir(n)
		if strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != id {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
			continue
		}
		return d
	}
	return ""
}
