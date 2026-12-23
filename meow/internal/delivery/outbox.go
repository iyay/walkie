package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"walkie/internal/wire"

	"walkie/internal/statedir"
)

// OutboxCap is how many sends may wait for one group. A loop that sends without end stops
// here instead of filling the disk.
const OutboxCap = 200

// The kinds of queued sends. A file is copied into the outbox when it is queued.
const (
	OutboxText     = "text"
	OutboxDocument = "document"
	OutboxImage    = "image"
	// A pin is the start or /new intro of a session group; Pin holds its words.
	OutboxPin = "pin"
	// An Announcement pin names its workspace and session in Parts.
	OutboxAnnouncementPin = "announcement-pin"
)

// PrivatePart marks an item whose text can hold secrets, like the output of a command. Such an
// item is deleted when it cannot be sent.
const PrivatePart = "private"

// FailedDir holds items that will never go out, kept so the user can still read them.
const FailedDir = "failed"

// FailedKeep is how many failed items one group keeps. Without a cap, failed/ grows for ever.
const FailedKeep = 50

// ErrQueueFull is the answer when a group already has OutboxCap sends waiting.
var ErrQueueFull = errors.New("queue full")

// OutboxGroupID is the shape of a group id that may name a folder. Anything else could climb
// out of the outbox folder, so it is refused.
var OutboxGroupID = regexp.MustCompile(`^[0-9]+(-[0-9]+)?@g\.us$`)

// OutboxItem is one send that waits for a slot. Req is the send request as it came in, so the
// item goes out through the same code as a send that never waited.
type OutboxItem struct {
	Seq    int          `json:"seq"`
	ID     string       `json:"id"`
	Kind   string       `json:"kind"`
	Req    wire.Request `json:"request"`
	Closes []string     `json:"closes,omitempty"`
	Queued time.Time    `json:"queued"`
	Tries  int          `json:"tries,omitempty"`
	// After is the id of the text this file belongs to. When the text fails, the file fails too.
	After string `json:"after,omitempty"`
	// NotBefore is the earliest time a refused send is tried again.
	NotBefore time.Time `json:"not_before,omitempty"`
}

// Private says whether the text of the item can hold secrets.
func (it OutboxItem) Private() bool { return it.Req.Parts[PrivatePart] != "" }

// Outbox keeps waiting sends on disk, one folder per group and one file per send, so a
// restart of the daemon loses none of them.
//
// mu makes every list-then-write step one piece. Some callers hold the daemon lock and some
// do not, so the outbox guards itself. Public methods lock; the helpers under them do not.
type Outbox struct {
	Root string
	mu   sync.Mutex
}

func NewOutbox(stateDir string) *Outbox {
	return &Outbox{Root: filepath.Join(stateDir, "outbox")}
}

func (o *Outbox) GroupDir(group string) (string, error) {
	if !OutboxGroupID.MatchString(group) {
		return "", fmt.Errorf("outbox: %q is not a group id", group)
	}
	return filepath.Join(o.Root, group), nil
}

// ItemName puts the queue number first, padded, so the file names sort in queue order.
func ItemName(it OutboxItem) string {
	return fmt.Sprintf("%06d-%s.json", it.Seq, it.ID)
}

// Add queues one item at the end of its group. The item is written whole by temp file and
// rename, so a crash never leaves half of it.
func (o *Outbox) Add(it OutboxItem) (OutboxItem, error) {
	return o.AddWithRoom(it, nil, 1)
}

// AddFile queues a file send with its bytes. The copy is written in full before the item, so
// an item on disk always has its file. room is how many items must fit.
func (o *Outbox) AddFile(it OutboxItem, data []byte, room int) (OutboxItem, error) {
	return o.AddWithRoom(it, data, room)
}

func (o *Outbox) AddWithRoom(it OutboxItem, data []byte, room int) (OutboxItem, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	dir, err := o.GroupDir(it.Req.To)
	if err != nil {
		return it, err
	}
	if it.ID == "" || strings.ContainsAny(it.ID, `/\`) {
		return it, fmt.Errorf("outbox: bad message id %q", it.ID)
	}
	names, err := ItemFiles(dir)
	if err != nil {
		return it, err
	}
	if len(names)+room > OutboxCap {
		return it, ErrQueueFull
	}
	it.Seq = 1
	if len(names) > 0 {
		it.Seq = seqOf(names[len(names)-1]) + 1
	}
	if it.Queued.IsZero() {
		it.Queued = time.Now()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return it, err
	}
	if data != nil {
		copyDir := filepath.Join(dir, strings.TrimSuffix(ItemName(it), ".json"))
		if err := os.MkdirAll(copyDir, 0o700); err != nil {
			return it, err
		}
		it.Req.File = filepath.Join(copyDir, filepath.Base(it.Req.Name))
		if err := statedir.WriteFileSynced(it.Req.File, data); err != nil {
			return it, err
		}
	}
	if err := o.write(dir, it); err != nil {
		// No item points at the copy now, so nothing would ever clean it up before the next start.
		if data != nil {
			os.RemoveAll(filepath.Join(dir, strings.TrimSuffix(ItemName(it), ".json")))
		}
		return it, err
	}
	return it, nil
}

func (o *Outbox) write(dir string, it OutboxItem) error {
	data, err := json.Marshal(it)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(filepath.Join(dir, ItemName(it)), data)
}

// Update saves a changed item in its place, like its try count.
func (o *Outbox) Update(it OutboxItem) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	dir, err := o.GroupDir(it.Req.To)
	if err != nil {
		return err
	}
	return o.write(dir, it)
}

// ItemFiles lists a group's item files in queue order. A missing folder is an empty queue.
func ItemFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func seqOf(name string) int {
	head, _, _ := strings.Cut(name, "-")
	n, _ := strconv.Atoi(head)
	return n
}

// Items reads a group's waiting sends in queue order. An item that cannot be read moves to
// failed/, so one broken file never holds up the sends behind it.
func (o *Outbox) Items(group string) ([]OutboxItem, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	dir, err := o.GroupDir(group)
	if err != nil {
		return nil, err
	}
	names, err := ItemFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []OutboxItem
	for _, name := range names {
		var it OutboxItem
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = json.Unmarshal(data, &it)
		}
		if err != nil || it.Req.To != group || ItemName(it) != name {
			if moveErr := o.moveToFailed(dir, name); moveErr != nil {
				return nil, moveErr
			}
			fmt.Fprintf(os.Stderr, "walkie: outbox: %s/%s cannot be read; moved to %s\n", group, name, FailedDir)
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// Count is how many sends wait for a group.
func (o *Outbox) Count(group string) int {
	dir, err := o.GroupDir(group)
	if err != nil {
		return 0
	}
	names, _ := ItemFiles(dir)
	return len(names)
}

// Groups lists the groups that have at least one send waiting.
func (o *Outbox) Groups() ([]string, error) {
	entries, err := os.ReadDir(o.Root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && OutboxGroupID.MatchString(e.Name()) && o.Count(e.Name()) > 0 {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Has says whether an item still waits in its queue.
func (o *Outbox) Has(it OutboxItem) bool {
	dir, err := o.GroupDir(it.Req.To)
	if err != nil {
		return false
	}
	// Only "not there" means gone. Any other error, like a folder that cannot be read, keeps
	// the item, so its send is tried and counted like any failure instead of skipped.
	_, err = os.Stat(filepath.Join(dir, ItemName(it)))
	return !os.IsNotExist(err)
}

// Remove takes a sent item off its queue.
func (o *Outbox) Remove(it OutboxItem) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	dir, err := o.GroupDir(it.Req.To)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, ItemName(it))); err != nil && !os.IsNotExist(err) {
		return err
	}
	// A sent file's copy goes with it.
	return os.RemoveAll(filepath.Join(dir, strings.TrimSuffix(ItemName(it), ".json")))
}

// Fail moves an item that will never go out into failed/, where the user can still read it. A
// private one is deleted.
func (o *Outbox) Fail(it OutboxItem) error {
	if it.Private() {
		return o.Remove(it)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	dir, err := o.GroupDir(it.Req.To)
	if err != nil {
		return err
	}
	// The item stays readable in failed/, but the push token has no reason to stay on disk.
	if it.Req.Push != nil && it.Req.Push.Token != "" {
		push := *it.Req.Push
		push.Token = ""
		it.Req.Push = &push
		if err := o.write(dir, it); err != nil {
			return err
		}
	}
	// A file's copy goes to failed/ too, so the user can still find what did not go out.
	copyName := strings.TrimSuffix(ItemName(it), ".json")
	if _, err := os.Stat(filepath.Join(dir, copyName)); err == nil {
		if err := o.moveToFailed(dir, copyName); err != nil {
			return err
		}
	}
	if err := o.moveToFailed(dir, ItemName(it)); err != nil {
		return err
	}
	return o.trimFailed(dir)
}

// trimFailed keeps the newest FailedKeep items in failed/ and drops the rest with their copies.
// Newest is by the Queued time inside each item, because the queue numbers start again at 1
// when the queue empties, so names from different days cannot be compared. An item that cannot
// be read counts as oldest.
func (o *Outbox) trimFailed(dir string) error {
	failed := filepath.Join(dir, FailedDir)
	names, err := ItemFiles(failed)
	if err != nil || len(names) <= FailedKeep {
		return err
	}
	queued := make(map[string]time.Time, len(names))
	for _, name := range names {
		var it OutboxItem
		if data, err := os.ReadFile(filepath.Join(failed, name)); err == nil && json.Unmarshal(data, &it) == nil {
			queued[name] = it.Queued
		}
	}
	// The name breaks a tie, so the order is the same on every run.
	sort.SliceStable(names, func(i, j int) bool {
		return queued[names[i]].Before(queued[names[j]])
	})
	for _, name := range names[:len(names)-FailedKeep] {
		if err := os.Remove(filepath.Join(failed, name)); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(failed, strings.TrimSuffix(name, ".json"))); err != nil {
			return err
		}
	}
	return nil
}

func (o *Outbox) moveToFailed(dir, name string) error {
	if err := os.MkdirAll(filepath.Join(dir, FailedDir), 0o700); err != nil {
		return err
	}
	return os.Rename(filepath.Join(dir, name), filepath.Join(dir, FailedDir, name))
}

// Clean runs at start. A crash can leave a temp file, or an item's folder whose item was never
// renamed into place. Neither is a send, so both go.
func (o *Outbox) Clean() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	groups, err := os.ReadDir(o.Root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, g := range groups {
		if !g.IsDir() || !OutboxGroupID.MatchString(g.Name()) {
			continue
		}
		dir := filepath.Join(o.Root, g.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			switch {
			case !e.IsDir() && strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp-"):
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					return err
				}
			case e.IsDir() && name != FailedDir:
				if _, err := os.Stat(filepath.Join(dir, name+".json")); os.IsNotExist(err) {
					if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// FirstReady says whether a group's first waiting send could go now: it is readable and holds
// no retry time in the future. It reads without moving anything.
func (o *Outbox) FirstReady(group string, now time.Time) bool {
	dir, err := o.GroupDir(group)
	if err != nil {
		return false
	}
	names, err := ItemFiles(dir)
	if err != nil || len(names) == 0 {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil {
		// An unreadable item is set aside when the outbox reaches it, so it counts as next.
		return true
	}
	var it OutboxItem
	if json.Unmarshal(data, &it) != nil {
		return true
	}
	return !it.NotBefore.After(now)
}

func (o *Outbox) DropSent(it OutboxItem) {
	if err := o.Remove(it); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: outbox:", err)
	}
}

// AnnouncementPinWaits says whether this session's Announcement pin already waits in the outbox.
func (o *Outbox) AnnouncementPinWaits(announcement, wsID string, n int) bool {
	items, _ := o.Items(announcement)
	for _, it := range items {
		if it.Kind == OutboxAnnouncementPin && it.Req.Parts["workspace"] == wsID && it.Req.Parts["session"] == strconv.Itoa(n) {
			return true
		}
	}
	return false
}

// QueuedETA guesses when the newest send for a chat goes out: after every send queued ahead of
// it, in its own group and in the others, as the caps let them through.
func (o *Outbox) QueuedETA(limit *Limiter, now time.Time, to string) time.Time {
	ahead := 0
	groups, _ := o.Groups()
	for _, g := range groups {
		ahead += o.Count(g)
	}
	return limit.NextSlot(now, to, ahead, o.Count(to))
}
