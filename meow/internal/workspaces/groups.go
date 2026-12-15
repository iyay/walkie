package workspaces

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/statedir"
)

// ParkedGroup is one free group: it waits, archived and still in its community, for a new
// session to take it. Number is the k in its name, so two parked groups never share a name.
// Community is the community WhatsApp said the group was in when it was parked, so a start
// only takes a group of the community it wants. Older entries have none. ArchiveOwed says the
// archive step of its dress failed, so the group still shows in the chat list and the retry
// pass archives it later. Older entries have none and owe nothing.
type ParkedGroup struct {
	ID          string    `json:"id"`
	Number      int       `json:"number"`
	Parked      time.Time `json:"parked"`
	Community   string    `json:"community,omitempty"`
	ArchiveOwed bool      `json:"archive_owed,omitempty"`
	// Look is the look of the photo the park or the icon sweep set. An entry of another look,
	// or of none, still shows an older picture.
	Look string `json:"look,omitempty"`
}

// ParkedClaimsFile holds the groups a start took from the parked list and has not bound to a
// session yet.
const ParkedClaimsFile = "parked-claims.json"

// ParkedClaim is one parked group a start is dressing for a new session. It keeps the park
// record, so a start that fails can put the group back exactly as it was.
type ParkedClaim struct {
	ParkedGroup
	Claimed time.Time `json:"claimed"`
}

// LoadClaims reads the claims. A missing file is none. A file nobody can read is an error:
// treating it as empty could hand one group to two sessions.
func LoadClaims(dir string) ([]ParkedClaim, error) {
	data, err := os.ReadFile(filepath.Join(dir, ParkedClaimsFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the parked claims: %w", err)
	}
	var claims []ParkedClaim
	if err := json.Unmarshal(data, &claims); err != nil {
		return nil, fmt.Errorf("cannot read the parked claims: %w", err)
	}
	return claims, nil
}

// OrphanLockWait is how long a writer waits for the orphan-groups lock. The lock is held only
// for a read and a write, so a wait this long means something is stuck.
var OrphanLockWait = 30 * time.Second

// LockOrphanGroups takes the lock that every writer of orphan-groups holds while it changes the
// file. Never hold it across a call to WhatsApp or the daemon.
func LockOrphanGroups(dir string) (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), OrphanLockWait)
	defer cancel()
	return statedir.LockPathCtx(ctx, filepath.Join(dir, "orphan-groups.lock"), "orphan-groups")
}

// AddOrphanGroup keeps a group id in orphan-groups for prune to leave later.
func AddOrphanGroup(dir, id string) error {
	unlock, err := LockOrphanGroups(dir)
	if err != nil {
		return err
	}
	defer unlock()
	return statedir.AppendLine(filepath.Join(dir, "orphan-groups"), id)
}

// Routing a workspace chat goes by ids, never by a title or a label: a workspace record names
// its worker groups and its Announcement channel, and the session bound to that workspace is
// the only one that may act there. A channel with no valid binding, or one two workspaces
// claim, is refused rather than guessed.

// Channels decides which chats a workspace record authorizes and for which session.
// A registered group whose session is bound elsewhere, a group two workspaces both list, and
// an Announcement with no bound session are refused. The third result names each bound
// Announcement's dispatcher and never holds a refused chat.
func Channels(state string, groups map[string]int, workspaceOf map[int]string, dispatchers map[int]bool) (map[string]int, map[string]bool, map[string]int) {
	channel := map[string]int{}
	refused := map[string]bool{}
	announcement := map[string]int{}
	claim := func(chat string, n int) {
		// A refused chat stays refused: a later record may not re-authorize it after another
		// workspace's claim was rejected, whatever order the records are read in.
		if refused[chat] {
			return
		}
		if have, ok := channel[chat]; ok && have != n {
			refused[chat] = true
			delete(channel, chat)
			return
		}
		channel[chat] = n
	}
	entries, err := os.ReadDir(filepath.Join(state, DirName))
	if err != nil {
		return channel, refused, announcement
	}
	for _, entry := range entries {
		name := entry.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok {
			continue
		}
		// A record nobody can read grants nothing: it is skipped, never guessed at.
		w, err := LoadIn(state, id)
		if err != nil {
			continue
		}
		for _, group := range w.Groups {
			n, ok := groups[group]
			if !ok {
				continue
			}
			if workspaceOf[n] != w.ID {
				refused[group] = true
				delete(channel, group)
				continue
			}
			claim(group, n)
		}
		if w.Announcement == "" {
			continue
		}
		if n := w.DispatcherSession; n <= 0 || workspaceOf[n] != w.ID || !dispatchers[n] {
			refused[w.Announcement] = true
			delete(channel, w.Announcement)
			continue
		} else {
			claim(w.Announcement, n)
			announcement[w.Announcement] = n
		}
	}
	// A refused Announcement names no dispatcher, so no word sent there acts on one. Any
	// refusal counts, in whatever order the records were read.
	for chat := range refused {
		delete(announcement, chat)
	}
	return channel, refused, announcement
}
