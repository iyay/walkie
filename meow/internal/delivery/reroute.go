package delivery

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// A reply for a Codex thread that stopped is held here instead of being queued to a thread
// nobody reads. Each held reply is its own record, <state>/codex-reroute/<item>.json, so two
// replies never overwrite or delete each other. The user picks a live session for it, and
// `walkie reroute` hands it over. These functions never lock: the caller holds the item's
// claim from the delivery store, the same claim the watcher uses for that reply.

// RerouteState is where a held reply stands.
type RerouteState string

const (
	RerouteHeld       RerouteState = "held"
	RerouteAttempting RerouteState = "attempting"
	RerouteUncertain  RerouteState = "uncertain"
	RerouteDone       RerouteState = "done"
)

// RerouteOrigin is the session the reply was meant for, kept as it was when the reply was
// held. A later session with the same number never changes it.
type RerouteOrigin struct {
	Session int    `json:"session"`
	Thread  string `json:"thread"`
	Home    string `json:"home"`
	Label   string `json:"label,omitempty"`
}

// RerouteCandidate is one live session an offer named, as it was at that moment. The thread
// and home say which agent it is; the number is only how the user calls it.
type RerouteCandidate struct {
	Session int    `json:"session"`
	Label   string `json:"label,omitempty"`
	Thread  string `json:"thread"`
	Home    string `json:"home"`
}

// RerouteOffer is one question to the user: which of these sessions should take the reply.
// It never changes once made; a refresh makes a new offer and marks this one superseded.
type RerouteOffer struct {
	ID         string             `json:"id"`
	Created    time.Time          `json:"created"`
	Candidates []RerouteCandidate `json:"candidates"`
	// Notice is the WhatsApp message that asked, so a reply quoting it picks this offer.
	Notice     string `json:"notice,omitempty"`
	Superseded bool   `json:"superseded,omitempty"`
}

// RerouteItem is one held reply.
type RerouteItem struct {
	Version int    `json:"v"`
	ID      string `json:"id"`
	// Source is the queue item id of the reply; its delivery record is the receipt.
	Source  string         `json:"source"`
	Origin  RerouteOrigin  `json:"origin"`
	Payload Routed         `json:"payload"`
	Created time.Time      `json:"created"`
	State   RerouteState   `json:"state"`
	Offers  []RerouteOffer `json:"offers,omitempty"`
	// Attempts is every handoff tried, kept after the item is done, so a repeated reply and a
	// person can see where it went.
	Attempts []RerouteAttempt `json:"attempts,omitempty"`
}

// RerouteAttempt is one handoff of the item to one chosen session.
type RerouteAttempt struct {
	ID      string           `json:"id"`
	Offer   string           `json:"offer"`
	Target  RerouteCandidate `json:"target"`
	Started time.Time        `json:"started"`
	// Outcome is "confirmed", "refused: <why>" or "uncertain: <why>"; empty while it runs.
	Outcome string `json:"outcome,omitempty"`
}

// FindOffer is one of the item's offers by id, superseded ones included.
func (it RerouteItem) FindOffer(id string) (RerouteOffer, bool) {
	for _, o := range it.Offers {
		if o.ID == id {
			return o, true
		}
	}
	return RerouteOffer{}, false
}

// ActiveOffers are the offers a reply may still use.
func (it RerouteItem) ActiveOffers() []RerouteOffer {
	var out []RerouteOffer
	for _, o := range it.Offers {
		if !o.Superseded {
			out = append(out, o)
		}
	}
	return out
}

// ErrRerouteAmbiguous says a reply could mean more than one held item or offer, so the agent
// must ask which one before anything is handed over.
var ErrRerouteAmbiguous = errors.New("the reply could mean more than one held reply; ask which one")

// RerouteStore is the folder of held replies.
type RerouteStore struct{ Dir string }

func NewRerouteStore(state string) *RerouteStore {
	return &RerouteStore{Dir: filepath.Join(state, "codex-reroute")}
}

// Path is where one item lives. The id is the reply's queue item id, checked the same way
// the delivery store checks it, so it can never leave the folder.
func (rs *RerouteStore) Path(id string) string {
	return filepath.Join(rs.Dir, id+".json")
}

// Hold keeps a reply for rerouting. A second hold of the same reply returns the record it
// already has, so a retry never makes a second item or changes where the reply came from.
func (rs *RerouteStore) Hold(item Routed, origin RerouteOrigin) (RerouteItem, error) {
	if err := CheckSourceID(item.ID); err != nil {
		return RerouteItem{}, err
	}
	if it, err := rs.Load(item.ID); err == nil {
		return it, nil
	} else if !os.IsNotExist(err) {
		return RerouteItem{}, err
	}
	it := RerouteItem{ID: item.ID, Source: item.ID, Origin: origin, Payload: item, Created: time.Now().UTC(), State: RerouteHeld}
	return it, rs.Save(it)
}

// Offer asks again with a fresh set of live sessions. The new offer gets its own id, and
// every older offer stays on record, superseded, so a late reply to it is refused rather
// than read against the new list.
func (rs *RerouteStore) Offer(id string, candidates []RerouteCandidate) (RerouteOffer, error) {
	it, err := rs.Load(id)
	if err != nil {
		return RerouteOffer{}, err
	}
	oid, err := NewOfferID()
	if err != nil {
		return RerouteOffer{}, err
	}
	o := RerouteOffer{ID: oid, Created: time.Now().UTC(), Candidates: append([]RerouteCandidate(nil), candidates...)}
	next := it
	next.Offers = make([]RerouteOffer, 0, len(it.Offers)+1)
	for _, old := range it.Offers {
		old.Superseded = true
		next.Offers = append(next.Offers, old)
	}
	next.Offers = append(next.Offers, o)
	if err := rs.Save(next); err != nil {
		return RerouteOffer{}, err
	}
	return o, nil
}

// BindNotice records which WhatsApp message asked about an offer. An offer keeps its first
// notice, so a later message never takes over the meaning of an older one.
func (rs *RerouteStore) BindNotice(id, offerID, notice string) error {
	it, err := rs.Load(id)
	if err != nil {
		return err
	}
	next := it
	next.Offers = append([]RerouteOffer(nil), it.Offers...)
	for i := range next.Offers {
		if next.Offers[i].ID != offerID {
			continue
		}
		if next.Offers[i].Notice != "" && next.Offers[i].Notice != notice {
			return fmt.Errorf("offer %s is already bound to message %s", offerID, next.Offers[i].Notice)
		}
		next.Offers[i].Notice = notice
		return rs.Save(next)
	}
	return fmt.Errorf("item %s has no offer %s", id, offerID)
}

// Resolve finds the item and offer a user's reply means. A reply that quotes a notice picks
// that exact offer, even an old one, so the caller can refuse it as stale. A reply with no
// quote picks only when one held item has one offer; anything else needs a question.
func (rs *RerouteStore) Resolve(quoted string) (RerouteItem, RerouteOffer, error) {
	items, _ := rs.List()
	if quoted != "" {
		for _, it := range items {
			for _, o := range it.Offers {
				if o.Notice == quoted {
					return it, o, nil
				}
			}
		}
		return RerouteItem{}, RerouteOffer{}, fmt.Errorf("no held reply was offered in message %s", quoted)
	}
	var open []RerouteItem
	for _, it := range items {
		if it.State == RerouteHeld && len(it.ActiveOffers()) > 0 {
			open = append(open, it)
		}
	}
	if len(open) == 0 {
		return RerouteItem{}, RerouteOffer{}, errors.New("no held reply is waiting for a choice")
	}
	if len(open) > 1 || len(open[0].Offers) > 1 {
		return RerouteItem{}, RerouteOffer{}, ErrRerouteAmbiguous
	}
	return open[0], open[0].Offers[0], nil
}

// Load reads one item. A record that is missing, a link, torn or from another version fails
// with the reason and stays on disk for a person to look at.
func (rs *RerouteStore) Load(id string) (RerouteItem, error) {
	if err := CheckSourceID(id); err != nil {
		return RerouteItem{}, err
	}
	path := rs.Path(id)
	st, err := os.Lstat(path)
	if err != nil {
		return RerouteItem{}, err
	}
	if !st.Mode().IsRegular() {
		return RerouteItem{}, fmt.Errorf("held reply %s is not a plain file", id)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return RerouteItem{}, err
	}
	defer f.Close()
	var it RerouteItem
	if err := json.NewDecoder(f).Decode(&it); err != nil {
		return RerouteItem{}, fmt.Errorf("held reply %s cannot be read: %w", id, err)
	}
	if it.Version != 1 || it.ID != id {
		return RerouteItem{}, fmt.Errorf("held reply %s is not a record walkie wrote", id)
	}
	return it, nil
}

// List reads every held reply. A bad record is named in the error and the others still
// come back, so one broken file never hides the rest.
func (rs *RerouteStore) List() ([]RerouteItem, error) {
	entries, err := os.ReadDir(rs.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []RerouteItem
	var bad []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		it, err := rs.Load(strings.TrimSuffix(name, ".json"))
		if err != nil {
			bad = append(bad, err.Error())
			continue
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Created.Before(items[j].Created) })
	if len(bad) > 0 {
		return items, errors.New(strings.Join(bad, "; "))
	}
	return items, nil
}

// Save writes one item where a crash cannot leave half of it. A failed write leaves the
// record that was there before.
func (rs *RerouteStore) Save(it RerouteItem) error {
	it.Version = 1
	if err := CheckSourceID(it.ID); err != nil {
		return err
	}
	if err := os.MkdirAll(rs.Dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(it)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(rs.Dir, "."+it.ID+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, rs.Path(it.ID)); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// NewOfferID is a short random id; offers are never counted, so an old one is never reused.
func NewOfferID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "o-" + hex.EncodeToString(b), nil
}
