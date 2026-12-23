package delivery

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// LiveFor is how long a session counts as live after it was last seen. A session that sent,
// waited or was handed an item in that time is live.
const LiveFor = 6 * time.Hour

// A photo's text starts with its tag; a "?" after the tag still asks for a status.
var MediaTag = regexp.MustCompile(`^\[(image|voice|video|document) [^\]]*\]\s*`)

// SessionState is what routing needs to know about the sessions on disk.
type SessionState struct {
	// NotKept says a message came from a session's own group but could not be kept, so the
	// group should hear "send it again". Only keepMessage sets it.
	NotKept bool
	Live    []int          // live session numbers, lowest first
	Owner   map[string]int // stanza id of a message the skill sent -> the session that sent it
	Group   map[string]int // group JID -> the session it belongs to
	// Name is the word of each named session. A session made before names has none here.
	Name map[int]string
	// WorkspaceOf is the workspace each bound session records, empty for a legacy session.
	WorkspaceOf map[int]string
	// Dispatchers are the sessions started for the dispatcher role. Only one of them may
	// hold an Announcement, so a worker that reused an old dispatcher's number never does.
	Dispatchers map[int]bool
	// Channel is the chat a workspace record authorizes and the session that may act there,
	// and Refused is a chat that claims a workspace channel without a valid binding.
	Channel map[string]int
	Refused map[string]bool
	// Announcement is the bound Announcement channel of each workspace and its dispatcher.
	Announcement map[string]int
	// quiet are messages walkie sent that nobody answers, like the Announcement's session line:
	// a reaction on one reaches no session.
	quiet map[string]bool
}

// ReadSessions reads state/sessions. A session is live when it has no stop file and was seen
// within LiveFor.
func ReadSessions(state string, now time.Time) SessionState {
	SessionScans.Add(1)
	st := SessionState{Owner: map[string]int{}, Group: map[string]int{}, Name: map[int]string{}, WorkspaceOf: map[int]string{}, Dispatchers: map[int]bool{}, Channel: map[string]int{}, Refused: map[string]bool{}, Announcement: map[string]int{}, quiet: map[string]bool{}}
	for n := 1; n <= statedir.MaxSession; n++ {
		d := filepath.Join(state, "sessions", strconv.Itoa(n))
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			continue
		}
		if f, err := os.Open(filepath.Join(d, "sent-ids")); err == nil {
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if id := strings.TrimSpace(sc.Text()); id != "" {
					st.Owner[id] = n
				}
			}
			if err := sc.Err(); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: sessions/"+strconv.Itoa(n)+"/sent-ids:", err)
			}
			f.Close()
		}
		for _, id := range strings.Fields(statedir.SessionFile(d, "quiet-ids")) {
			st.quiet[id] = true
		}
		if g, err := os.ReadFile(filepath.Join(d, "group")); err == nil {
			if jid := strings.TrimSpace(string(g)); jid != "" {
				st.Group[jid] = n
			}
		}
		if name := strings.TrimSpace(statedir.SessionFile(d, "name")); name != "" {
			st.Name[n] = name
		}
		if b, err := os.ReadFile(filepath.Join(d, "workspace")); err == nil {
			if id := strings.TrimSpace(string(b)); id != "" {
				st.WorkspaceOf[n] = id
			}
		}
		st.Dispatchers[n] = statedir.IsDispatcherRole(d)
		if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
			continue
		}
		if now.Sub(LastSeen(d)) < LiveFor {
			st.Live = append(st.Live, n)
		}
	}
	sort.Ints(st.Live)
	st.Channel, st.Refused, st.Announcement = workspaces.Channels(state, st.Group, st.WorkspaceOf, st.Dispatchers)
	return st
}

// LastSeen is when a session was last active: its seen file,
// or the time its folder was made when seen is missing, empty or not a number, so a start in
// progress, or a seen being rewritten, never reads as a dead session.
func LastSeen(d string) time.Time {
	if b, err := os.ReadFile(filepath.Join(d, "seen")); err == nil {
		if at, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
			return time.Unix(at, 0)
		}
	}
	if fi, err := os.Stat(d); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// Route decides which session gets an item. Only a session's own group is a channel:
//   - a reaction goes to the session that sent the message it is on;
//   - a message in a session's group goes to that session, unless the skill sent it, and a
//     bare "?" there asks that session for its status;
//   - anything else, the self chat included, goes nowhere.
func Route(st SessionState, m wire.InMsg) []Routed {
	one := func(n int, kind string) []Routed {
		if m.Forwarded && kind != "REACTION" {
			kind = "REFERENCE"
		}
		r := Routed{Attachment: m.Attachment, N: n, Chat: m.Chat, Kind: kind, ID: m.ID, Time: m.Time, Text: m.Text, Forwarded: m.Forwarded}
		if kind != "STATUS" {
			r.Written = m.Written
		}
		if kind == "REACTION" {
			r.Target = m.Target
		} else {
			r.Quoted = m.Quoted
		}
		return []Routed{r}
	}
	if m.Kind == "reaction" {
		if st.quiet[m.Target] {
			return nil
		}
		if n, ok := st.Owner[m.Target]; ok && strings.TrimSpace(m.Text) != "" {
			return one(n, "REACTION")
		}
		return nil
	}
	// A chat that claims a workspace channel without a valid binding executes nothing, so an
	// unbound Announcement, a group two workspaces both list, or a stale dispatcher claim is
	// inert instead of falling back to some other session.
	if st.Refused[m.Chat] {
		return nil
	}
	n, ok := st.Group[m.Chat]
	if !ok {
		// A workspace's Announcement channel belongs to no session group: only the bound
		// dispatcher reads it.
		bound, found := st.Channel[m.Chat]
		if !found || st.Owner[m.ID] != 0 || strings.TrimSpace(m.Text) == "" {
			return nil
		}
		// A threaded reply in the Announcement could carry text this daemon has not decoded, so
		// it stays inert. Media reaches the dispatcher as it reaches a session from its group.
		if st.Announcement[m.Chat] != 0 && m.Quoted != "" {
			return nil
		}
		return one(bound, kindOf(m))
	}
	// A session bound to a workspace acts only in a channel that workspace registered.
	if bound := st.WorkspaceOf[n]; bound != "" {
		if got, found := st.Channel[m.Chat]; !found || got != n {
			return nil
		}
	}
	// The skill's own group messages are known by the id a session recorded, never by text.
	if st.Owner[m.ID] != 0 || strings.TrimSpace(m.Text) == "" {
		return nil
	}
	return one(n, kindOf(m))
}

// kindOf says whether a message asks for status or gives an order. Only real media carries a
// tag, so typed text that looks like one stays plain text.
func kindOf(m wire.InMsg) string {
	tag := ""
	if m.Image != nil || m.Voice != nil || m.Attachment != nil {
		tag = MediaTag.FindString(m.Text)
	}
	if strings.TrimSpace(m.Text[len(tag):]) == "?" {
		return "STATUS"
	}
	return "ORDER"
}

// SessionScans counts ReadSessions calls. A scan reads every session folder under the daemon
// lock, so a test holds each event to one.
var SessionScans atomic.Int64
