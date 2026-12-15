package delivery

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// SessionOfChat is the session a chat belongs to: its own group, or the dispatcher bound to
// an Announcement. It is 0 for a chat no session owns.
func SessionOfChat(st SessionState, chat string) int {
	if n, ok := st.Group[chat]; ok {
		return n
	}
	return st.Announcement[chat]
}

// AgentHasOrder says whether session n got the user's order with this id: a delivery record,
// open or done, names an ORDER of this chat with that id, alone or as a member of a package.
func AgentHasOrder(dir string, n int, chat, id string) bool {
	store := NewStore(dir)
	open := filepath.Dir(store.Path(n, "x"))
	for _, folder := range []string{open, filepath.Join(open, DoneDir)} {
		sources, _ := RecordSources(folder)
		for _, source := range sources {
			rec, err := store.Load(n, source)
			if err != nil || rec.Item == nil || rec.Item.Chat != "" && rec.Item.Chat != chat {
				continue
			}
			if _, ok := FindOrder(*rec.Item, id); ok {
				return true
			}
		}
	}
	return false
}

// FindOrder says whether item is the user's order with this id, or holds it as a member of a
// package. at is the member's place, or -1 for a single order. A reaction, a status ask, a
// relayed order and a forwarded message are never the user's order.
func FindOrder(item Routed, id string) (at int, ok bool) {
	if item.Kind != "ORDER" {
		return 0, false
	}
	if len(item.Members) == 0 {
		return -1, item.ID == id
	}
	for k, m := range item.Members {
		if m.ID == id && m.Kind == "ORDER" {
			return k, true
		}
	}
	return 0, false
}

func AppendInbox(dir string, m wire.InMsg) {
	f, err := os.OpenFile(filepath.Join(dir, "inbox.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: inbox:", err)
		return
	}
	defer f.Close()
	line, _ := json.Marshal(m)
	if _, err := f.Write(append(line, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: inbox:", err)
	}
}

// RegisterSent adds ids to a session's sent-ids and syncs the file, so the router knows them
// as the session's own before WhatsApp can echo them back.
func RegisterSent(dir string, ids ...string) error {
	f, err := os.OpenFile(filepath.Join(dir, "sent-ids"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(ids, "\n") + "\n")
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return capSentIDs(filepath.Join(dir, "sent-ids"))
}

// sentIDsMax and sentIDsKeep bound sent-ids: the router reads the whole file on every event,
// and only recent ids can still come back as echoes or reactions.
const (
	sentIDsMax  = 2000
	sentIDsKeep = 1000
)

// capSentIDs rewrites sent-ids with its newest ids once it has grown past the limit.
func capSentIDs(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) <= sentIDsMax {
		return nil
	}
	return statedir.WriteFileSynced(path, []byte(strings.Join(lines[len(lines)-sentIDsKeep:], "\n")+"\n"))
}
