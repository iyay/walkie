package outbound

import (
	"fmt"
	"os"
	"strconv"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/push"
	"walkie/internal/workspaces"
)

// PushAbout is a push to the user about a queued item, sent where the item's own push would
// go, with its title. An item with no push of its own goes to the daemon's server, titled with
// its session, so the user knows which chat to check.
func PushAbout(dir string, it delivery.OutboxItem, st delivery.SessionState, note string, high bool) func() {
	server, title := push.NtfyURL(dir), "walkie"
	token := push.NtfyToken(dir, server)
	if n := delivery.SessionOfChat(st, it.Req.To); n != 0 {
		title = TitleFor(&clienv.Env{Dir: dir}, n)
	}
	if p := it.Req.Push; p != nil {
		server, token = PushTarget(dir, p)
		title = p.Title
	}
	return func() {
		if err := push.NtfyTo(server, token, dir, title, note, "", high); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: push:", err)
		}
	}
}

// SetAsideGroup moves every send that waits for a group to failed/ without a push, and opens
// the orders they would have answered again. /new uses it: a cleared chat must not fill up with
// answers to the old one.
func SetAsideGroup(dir string, orders *orderbook.OrderBook, out *delivery.Outbox, n int, group, why string) {
	items, err := out.Items(group)
	if err != nil || len(items) == 0 {
		return
	}
	for _, it := range items {
		if err := out.Fail(it); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: outbox:", err)
		}
		if len(it.Closes) > 0 {
			if err := orders.ClearQueuedAnswer(dir, n, it.ID); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: outbox: cannot open the orders again:", err)
			}
		}
		if it.Req.Parts["start"] == "1" {
			orderbook.ReopenStart(dir, it.Req.To)
		}
	}
	fmt.Fprintf(os.Stderr, "walkie: outbox: %d waiting sends for %s set aside: %s\n", len(items), group, why)
}

// SetAside moves a send that will never go out into failed/. Its orders open again, so the Stop
// hook asks the agent for the answer, and the user hears of it by push. The push is returned
// to run with the daemon's request lock let go.
func SetAside(dir string, orders *orderbook.OrderBook, out *delivery.Outbox, it delivery.OutboxItem, st delivery.SessionState, why string) func() {
	if err := out.Fail(it); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: outbox:", err)
	}
	// The text that came with a file says what the file is; alone it would make no sense.
	if items, err := out.Items(it.Req.To); err == nil {
		for _, next := range items {
			if next.After == it.ID {
				// One push about the file is enough, so the text's own push is dropped.
				SetAside(dir, orders, out, next, st, "its file could not be sent")
			}
		}
	}
	// A queued Announcement pin that never went up frees its record, so a later bind pins again.
	if it.Kind == delivery.OutboxAnnouncementPin {
		session, _ := strconv.Atoi(it.Req.Parts["session"])
		if _, err := workspaces.Update(dir, it.Req.Parts["workspace"], func(cur *workspaces.Workspace) {
			if cur.AnnouncementPin == session {
				cur.AnnouncementPin = 0
			}
		}); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: outbox: cannot free the Announcement pin record:", err)
		}
	}
	if n := delivery.SessionOfChat(st, it.Req.To); n != 0 && len(it.Closes) > 0 {
		if err := orders.ClearQueuedAnswer(dir, n, it.ID); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: outbox: cannot open the orders again:", err)
		}
	}
	// A queued start report that never went out is owed again, like a queued answer.
	if it.Req.Parts["start"] == "1" {
		orderbook.ReopenStart(dir, it.Req.To)
	}
	fmt.Fprintf(os.Stderr, "walkie: outbox: %s %s set aside: %s\n", it.Req.To, it.ID, why)
	lost := "A queued message could not be sent and is kept in the outbox: "
	if it.Private() {
		lost = "The result of a command could not be sent: "
	}
	return PushAbout(dir, it, st, lost+brief.Line(why), true)
}
