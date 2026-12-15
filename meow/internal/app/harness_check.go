package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/outbound"
	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// harnessHold is how long a failed turn waits for a good turn to cancel it. A retry that works
// inside this time means the user never needs to hear about the failure.
const harnessHold = 2 * time.Minute

// noticeKind says which notice a wait belongs to. It has its own type, so it is never mixed up
// with the notice text or with an error kind.
type noticeKind string

// The first wait of harnessrt.NoticeRetryFile is noticeWaitFirst, each new failure doubles it,
// and it never passes noticeWaitMax.
const (
	noticeWaitFirst = 30 * time.Second
	noticeWaitMax   = 30 * time.Minute
)

const (
	noticeOwner noticeKind = "owner"
	noticeTurn  noticeKind = "turn"
)

// harnessSend and harnessPush are what the check does outside the state folder.
// Variables, so a test records the calls and never reaches the daemon or the net.
//
// The text goes out as it is: harnesskit.FailureMessage already wrote the *walkie:* marker, and wakeReply
// would add a second one and cut the message to one line.
var harnessSend = func(s *server, group, text string) error {
	return harnessSendError(s.handle(wire.Request{Cmd: "send", To: group, Text: text}))
}

// harnessSendError reads the daemon's answer to a send. A reply with an ID may have gone out:
// the daemon gives the ID back when WhatsApp was too slow to answer. That counts as sent, or
// the notice could reach the group twice. Only a reply with no ID is a plain refusal.
func harnessSendError(r daemonapi.Response) error {
	if r.OK || r.ID != "" {
		return nil
	}
	return errors.New(r.Error)
}

// The push is always loud: the user must hear about a dead turn even with pushes turned off.
var harnessPush = push.Ntfy

// harnessOwnerKey names the owner walkie can watch, so a new owner of the same session counts
// as a new one. It is empty for a harness walkie cannot check (OpenCode keeps no owner record)
// and for a session that has no owner record yet.
func harnessOwnerKey(d, harness string) string {
	switch harness {
	case "Codex":
		thread, home := strings.TrimSpace(statedir.SessionFile(d, "harness-id")), strings.TrimSpace(statedir.SessionFile(d, "codex-home"))
		if thread == "" || home == "" {
			return ""
		}
		return thread + " " + home
	case "Claude Code", "OMP", "pi", "Agent":
		return strings.TrimSpace(statedir.SessionFile(d, "owner"))
	}
	return ""
}

// checkHarnesses looks at every session that has a group and no stop mark, once. A failed turn
// that is due is told to the group, at most once per order. Its file is removed once it is sent,
// or when the one-per-order rule holds it back. An error from before the latest order is never
// sent: the user has moved on, and a late notice would land in the middle of the new turn. A
// send that is plainly refused leaves the file as it is, and it tries again once the retry time
// comes. A dropped error also ends the retry wait, because that wait was for the dropped error
// and must not hold back a later turn. A wait written by the owner message stays, because that
// message may still go out.
func (s *server) checkHarnesses(now time.Time) {
	c := &cli{Env: clienv.Env{Dir: s.dir, Out: io.Discard, Err: io.Discard}}
	for n := 1; n <= statedir.MaxSession; n++ {
		d := c.SessionDir(n)
		group := strings.TrimSpace(statedir.SessionFile(d, "group"))
		if group == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
			continue
		}
		if s.checkOwnerGone(c, n, d, group, now) {
			continue
		}
		rec, ok := harnessrt.ReadHarnessError(d)
		if !ok || !(rec.Final || now.Sub(rec.At) >= harnessHold) {
			continue
		}
		if !harnessrt.OrderSince(d, rec.At) && harnessrt.ErrorWanted(&c.Env, n) {
			if !s.tellHarnessError(c, n, d, group, rec, now) {
				continue
			}
		} else {
			// The wait was for the dropped error, unless the owner message wrote it. That one can
			// be here when the owner check was unknown this tick, so its wait must stay. A file
			// with no name is an older one and counts as a turn wait.
			if prev, waiting := readNoticeRetry(d); !waiting || prev.For != noticeOwner {
				os.Remove(filepath.Join(d, harnessrt.NoticeRetryFile))
			}
		}
		os.Remove(filepath.Join(d, harnessrt.HarnessErrorFile))
	}
}

// checkOwnerGone tells the group once when an owner walkie saw alive is gone. It says whether
// B must be skipped: true when the owner is gone and its message went out, was sent before, or
// failed and waits for its retry time. Two files keep it to one message, owner-seen (the owner
// was alive once) and owner-gone-sent (the message went out), so a daemon restart sends nothing
// twice. An owner seen alive again clears the second one, so the next death is told too, and
// ends a wait the owner message left, since that message will not go out now.
func (s *server) checkOwnerGone(c *cli, n int, d, group string, now time.Time) bool {
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	key := harnessOwnerKey(d, harness)
	if key == "" {
		return false
	}
	alive, known := harnessrt.HarnessOwnerAlive(d, harness)
	if !known {
		return false
	}
	if alive {
		if strings.TrimSpace(statedir.SessionFile(d, "owner-seen")) != key {
			statedir.WriteFile(filepath.Join(d, "owner-seen"), key+"\n")
		}
		os.Remove(filepath.Join(d, "owner-gone-sent"))
		if prev, waiting := readNoticeRetry(d); waiting && prev.For == noticeOwner {
			os.Remove(filepath.Join(d, harnessrt.NoticeRetryFile))
		}
		return false
	}
	// An owner never seen alive may have died long before this ran, or may be a stale record.
	if strings.TrimSpace(statedir.SessionFile(d, "owner-seen")) != key {
		return false
	}
	if strings.TrimSpace(statedir.SessionFile(d, "owner-gone-sent")) == key {
		return true
	}
	// The error, due or not, rides in this message. B would only repeat it.
	rec, _ := harnessrt.ReadHarnessError(d)
	text := harnesskit.FailureMessage(harness, true, rec, harnesskit.HarnessResumeCommand(harness, strings.TrimSpace(statedir.SessionFile(d, "harness-id"))))
	if !s.sendHarnessNotice(n, d, group, noticeOwner, text, now) {
		return true
	}
	if err := statedir.WriteFile(filepath.Join(d, "owner-gone-sent"), key+"\n"); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: cannot record that session #%d was told its harness stopped: %v\n", n, err)
	}
	os.Remove(filepath.Join(d, harnessrt.HarnessErrorFile))
	s.finishHarnessNotice(c, n, d, text)
	return true
}

// tellHarnessError sends the message, then ends the open orders and rings the phone. A send that
// fails leaves no stamp, and says false so the caller keeps the file.
func (s *server) tellHarnessError(c *cli, n int, d, group string, rec *harnesskit.HarnessError, now time.Time) bool {
	text := harnesskit.FailureMessage(strings.TrimSpace(statedir.SessionFile(d, "harness")), false, rec, "")
	// The stamp is the time before the send. A send can be slow, and an order that lands during it
	// must still read as newer than the notice, or the next failed turn would be held back.
	before := clienv.RetryNow()
	if !s.sendHarnessNotice(n, d, group, noticeTurn, text, now) {
		return false
	}
	clienv.WriteStamp(&c.Env, n, "harness-error-sent", before)
	s.finishHarnessNotice(c, n, d, text)
	return true
}

// noticeRetry is the content of harnessrt.NoticeRetryFile, in seconds: the next try time (Unix), the
// wait that led to it, and the notice that wrote it (noticeOwner or noticeTurn). A file with no
// notice name is an older one.
type noticeRetry struct {
	Next float64    `json:"next"`
	Wait float64    `json:"wait"`
	For  noticeKind `json:"for,omitempty"`
}

// readNoticeRetry reads the retry file of session folder d. A missing or broken file, or one
// with no wait in it, says false: that counts as no wait.
func readNoticeRetry(d string) (noticeRetry, bool) {
	var rec noticeRetry
	if json.Unmarshal([]byte(statedir.SessionFile(d, harnessrt.NoticeRetryFile)), &rec) != nil || rec.Wait <= 0 {
		return noticeRetry{}, false
	}
	return rec, true
}

// sendHarnessNotice sends one notice to the group and says whether it went out. While the
// session waits after a failed notice, it sends nothing and says false, so the caller keeps its
// files. A failed send doubles the wait, from 30 seconds up to 30 minutes, and a sent notice
// ends the wait. Both the owner message and the turn message pass here, so they share one wait;
// notice says which of the two is sending, and the wait file keeps it. A wait the owner message
// started stays the owner's when a turn notice fails and doubles it, or a later check that drops
// the turn error would end the wait the owner message still needs.
func (s *server) sendHarnessNotice(n int, d, group string, notice noticeKind, text string, now time.Time) bool {
	prev, waiting := readNoticeRetry(d)
	nowSec := float64(now.UnixMilli()) / 1000
	// No wait is longer than the top. A retry time further off than that came from a clock that
	// jumped, so it is ignored instead of blocking notices for hours.
	if waiting && prev.Next > nowSec+noticeWaitMax.Seconds() {
		waiting = false
	}
	if waiting && nowSec < prev.Next {
		return false
	}
	file := filepath.Join(d, harnessrt.NoticeRetryFile)
	if err := harnessSend(s, group, text); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: harness notice for session #%d: %v\n", n, err)
		wait := noticeWaitFirst
		if waiting {
			wait = min(time.Duration(prev.Wait*float64(time.Second))*2, noticeWaitMax)
			if prev.For == noticeOwner {
				notice = noticeOwner
			}
		}
		rec := noticeRetry{Next: float64(now.Add(wait).UnixMilli()) / 1000, Wait: wait.Seconds(), For: notice}
		data, _ := json.Marshal(rec)
		if err := statedir.WriteFile(file, string(data)+"\n"); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: cannot save the retry time of session #%d: %v\n", n, err)
		}
		return false
	}
	os.Remove(file)
	return true
}

// finishHarnessNotice runs after a notice went out: the open orders end and the phone rings.
func (s *server) finishHarnessNotice(c *cli, n int, d, text string) {
	// The agent will not answer the orders it had, so their 💭 turns to ⚠️.
	s.closeOrders(n, "⚠️", s.orders.Open(s.dir, n))
	s.closeHeld(n, "⚠️")
	click := "whatsapp://"
	if link := strings.TrimSpace(statedir.SessionFile(d, "link")); link != "" {
		click = link
	}
	if err := harnessPush(s.dir, outbound.TitleFor(&c.Env, n), brief.FirstLine(text), click, true); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: harness push for session #%d: %v\n", n, err)
	}
}
