package queue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/wire"
)

func SaveIncomingMedia(dir string, m *wire.InMsg) {
	if m.Image != nil {
		m.Text = strings.TrimSpace("[image " + saveMedia(dir, m.ID, m.Image, ".jpg") + "] " + m.Text)
	}
	if m.Voice != nil {
		// Only the bare tag. The watcher turns this file into text when it hands the item to the
		// agent, and it transcribes only a tag with nothing before or after it.
		m.Text = "[voice " + saveMedia(dir, m.ID, m.Voice, ".opus") + "]"
	}
	// A download lets the lock of `server` go for a while, so sessions read before it may have changed.
	if m.Attachment != nil {
		receiveAttachment(dir, m)
	}
}

// saveMedia keeps a photo or voice note under state/media, readable by this user only, and returns its path,
// or "(not downloaded)" when it cannot. The file name keeps only safe characters of the
// message id, so an id can never point outside the media folder.
func saveMedia(dir string, id string, fetch func(context.Context) ([]byte, error), ext string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, id)
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.MediaTimeout)
	defer cancel()
	data, err := fetch(ctx)
	if err != nil {
		// Say why, so a download that ran out of time can be told apart from one that is gone.
		fmt.Fprintln(os.Stderr, "walkie: media download failed:", err)
		return "(not downloaded)"
	}
	if name == "" {
		return "(not downloaded)"
	}
	media := filepath.Join(dir, "media")
	path := filepath.Join(media, name+ext)
	if os.MkdirAll(media, 0o700) != nil || os.WriteFile(path, data, 0o600) != nil {
		return "(not downloaded)"
	}
	return path
}

// ChangePending applies the change to a message still pending in the chat's /hold. Nothing
// holds such a message yet, so it changes in place, and the package sent later has the right
// words. It says whether the id was one of them.
func (q *Queues) ChangePending(dir string, n int, chat, target string, drop bool, text string) bool {
	h, err := q.ReadHold(dir, chat)
	if err != nil || !h.Active || h.Session != n {
		return false
	}
	for i, p := range h.Pending {
		if p.Kind != "ORDER" || p.ID != target {
			continue
		}
		pending := slices.Clone(h.Pending)
		if changed, left := changeOrder(p, -1, drop, text); left {
			pending[i] = changed
		} else {
			pending = slices.Delete(pending, i, i+1)
		}
		h.Pending = pending
		if err := delivery.SaveHold(dir, chat, h); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: hold: could not apply the change of", target+":", err)
		} else if drop {
			logTookBack(n, target)
		}
		return true
	}
	return false
}

// changeOrder gives back the order with the user's change applied, and false when nothing is
// left of it. An edit keeps the saved-file tag of a photo, so the agent still finds the
// picture. A package keeps the id it had, and its words follow its last member.
func changeOrder(item delivery.Routed, at int, drop bool, text string) (delivery.Routed, bool) {
	if at < 0 {
		if drop {
			return item, false
		}
		item.Text = delivery.MediaTag.FindString(item.Text) + text
		return item, true
	}
	members := slices.Clone(item.Members)
	if drop {
		members = slices.Delete(members, at, at+1)
		if len(members) == 0 {
			return item, false
		}
	} else {
		members[at].Text = delivery.MediaTag.FindString(members[at].Text) + text
	}
	item.Members = members
	item.Text = members[len(members)-1].Text
	return item, true
}

// logTookBack is the one line that says a queued order left because the user took it back.
func logTookBack(n int, id string) {
	fmt.Fprintf(os.Stderr, "walkie: queue: session #%d: the user took back order %s; dropped it from the queue\n", n, id)
}
