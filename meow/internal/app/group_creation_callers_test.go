package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// plainDaemon answers the walkie protocol from a table, so a test can describe a daemon
// that is not this release: one without the creation guard, or one that is blocked.
type plainDaemon struct {
	status  daemonapi.Response
	answer  func(r wire.Request) daemonapi.Response
	mkgroup int
	// photos is every group icon a start asked for, in order.
	photos []struct{ harness, group string }
}

func servePlain(t *testing.T, d *plainDaemon) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "meow.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				dec := json.NewDecoder(bufio.NewReader(conn))
				for {
					var r wire.Request
					if err := dec.Decode(&r); err != nil {
						return
					}
					resp := d.reply(r)
					if r.Cmd == "mkgroup" || r.Cmd == "mkcommunity" {
						d.mkgroup++
					}
					if r.Cmd == "groupphoto" {
						d.photos = append(d.photos, struct{ harness, group string }{r.Parts["harness"], r.To})
					}
					json.NewEncoder(conn).Encode(resp)
				}
			}(conn)
		}
	}()
	return dir
}

func (d *plainDaemon) reply(r wire.Request) daemonapi.Response {
	if d.answer != nil {
		return d.answer(r)
	}
	switch r.Cmd {
	case "status":
		return d.status
	case "mkgroup":
		return daemonapi.Response{OK: true, ID: "120363000000000001@g.us", Attempt: "gc_1"}
	case "groupregistered":
		return daemonapi.Response{OK: true}
	case "invitelink":
		return daemonapi.Response{OK: true, ID: "https://chat.whatsapp.com/X"}
	}
	return daemonapi.Response{OK: true}
}

func TestGroupCreateCallersRefuseALegacyDaemon(t *testing.T) {
	// A daemon that answers status without the guard capability gets no create: it could not
	// fence a retry, so a second start would make a second group.
	d := &plainDaemon{status: daemonapi.Response{OK: true, Status: "linked"}}
	dir := servePlain(t, d)
	clearHarnessEnv(t)
	code, out, errOut := runTestCLI(t, dir, "start", "work")
	if code == 0 {
		t.Fatalf("start against a legacy daemon succeeded: %q", out)
	}
	if !strings.Contains(errOut, "does not guard group creation") {
		t.Fatalf("start said %q, want the guard guidance", errOut)
	}
	if d.mkgroup != 0 {
		t.Fatalf("a legacy daemon was asked to create %d groups", d.mkgroup)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a refused start must free its session: %v", err)
	}
}

func TestGroupCreateCallersPropagateABlock(t *testing.T) {
	// A daemon that guards creation says so, and its refusal reaches the caller once.
	d := &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		switch r.Cmd {
		case "status":
			return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
		case "mkgroup":
			return daemonapi.Fail("NOT CREATED: WhatsApp rate-limited group creation until 2026-10-29T09:00:00Z; do not retry")
		}
		return daemonapi.Response{OK: true}
	}}
	dir := servePlain(t, d)
	clearHarnessEnv(t)
	code, _, errOut := runTestCLI(t, dir, "start", "work")
	if code == 0 {
		t.Fatal("start during a block must fail")
	}
	if !strings.Contains(errOut, "rate-limited") || !strings.Contains(errOut, "do not retry") {
		t.Fatalf("start said %q, want the daemon's reason", errOut)
	}
	if d.mkgroup != 1 {
		t.Fatalf("the blocked create was attempted %d times, want once", d.mkgroup)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a blocked start must free its session: %v", err)
	}
}

func TestGroupCreateCallersConfirmAfterSaving(t *testing.T) {
	// The successful path confirms exactly the attempt it was given, after the group is saved.
	var confirmed []string
	d := &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		switch r.Cmd {
		case "status":
			if r.To == "" {
				return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
			}
			return daemonapi.Response{OK: true}
		case "mkgroup":
			return daemonapi.Response{OK: true, ID: "120363000000000001@g.us", Attempt: "gc_7"}
		case "groupregistered":
			confirmed = append(confirmed, r.To)
			return daemonapi.Response{OK: true}
		}
		return daemonapi.Response{OK: true}
	}}
	dir := servePlain(t, d)
	clearHarnessEnv(t)
	if code, out, errOut := runTestCLI(t, dir, "start", "work"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	if len(confirmed) != 1 || confirmed[0] != "gc_7" {
		t.Fatalf("confirmations %v, want the attempt the daemon named", confirmed)
	}
	if got := strings.TrimSpace(statedir.SessionFile(filepath.Join(dir, "sessions", "1"), "group")); got != "120363000000000001@g.us" {
		t.Fatalf("session group is %q", got)
	}
}

func TestGroupCreateCallersKeepAnUnownedGroup(t *testing.T) {
	// The daemon made the group but could not own it: the start fails, the id is kept for
	// cleanup, and the attempt is never confirmed.
	var confirmed []string
	d := &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		switch r.Cmd {
		case "status":
			if r.To == "" {
				return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
			}
			return daemonapi.Response{OK: true}
		case "mkgroup":
			return daemonapi.Response{ID: "120363000000000001@g.us", Attempt: "gc_9", Error: "group 120363000000000001@g.us made but not saved: disk full"}
		case "groupregistered":
			confirmed = append(confirmed, r.To)
			return daemonapi.Response{OK: true}
		}
		return daemonapi.Response{OK: true}
	}}
	dir := servePlain(t, d)
	clearHarnessEnv(t)
	code, out, errOut := runTestCLI(t, dir, "start", "work")
	if code == 0 {
		t.Fatalf("start with an unowned group succeeded: %q", out)
	}
	if !strings.Contains(errOut, "could not own it") {
		t.Fatalf("start said %q, want the daemon's warning", errOut)
	}
	if len(confirmed) != 0 {
		t.Fatalf("an unowned group must not be confirmed: %v", confirmed)
	}
	orphans, _ := os.ReadFile(filepath.Join(dir, "orphan-groups"))
	if !strings.Contains(string(orphans), "120363000000000001@g.us") {
		t.Fatalf("the group id must be kept for cleanup: %q", orphans)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a failed start must free its session: %v", err)
	}
}

// A new community shows the glass W on its own colour; a refused picture keeps the
// community, and a plain group gets no picture here. No other test reads the photos.
func TestCommunityCreateSetsItsPicture(t *testing.T) {
	s, wa, _ := newTestServer(t)
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "skills"})
	want, _ := chatgroups.CommunityPicture("skills")
	if !c.OK || len(wa.photos) != 1 || !bytes.Equal(wa.photos[0], want) {
		t.Fatalf("community %+v photos %d", c, len(wa.photos))
	}
	makeGroup(t, s, "@1 · qa")
	if len(wa.photos) != 1 {
		t.Fatalf("plain group set a photo: %d", len(wa.photos))
	}

	s2, wa2, _ := newTestServer(t)
	wa2.photoErr = true
	if c := s2.handle(wire.Request{Cmd: "mkcommunity", Name: "skills"}); !c.OK || c.ID == "" {
		t.Fatalf("refused picture lost the community: %+v", c)
	}
}
