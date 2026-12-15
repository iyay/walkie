package chatgroups

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"

	"walkie/internal/delivery"
	"walkie/internal/statedir"
)

// Group creation is the one operation WhatsApp throttles hard: after a rate-limit answer,
// every further attempt keeps the account restricted for longer. So the daemon remembers one
// attempt per account and refuses a new one until the cooldown ends, the caller confirms the
// group it made, or a person resolves what happened.

const (
	// CreationCooldown, secondCooldown and laterCooldown are walkie's own policy for how long
	// a recognised rate limit blocks creation, not WhatsApp's limits: WhatsApp never promised a
	// number. The first 429 in a row blocks half an hour, the second two hours, and the third
	// and every later one a day, since each retry keeps the account restricted for longer.
	CreationCooldown = 30 * time.Minute
	secondCooldown   = 2 * time.Hour
	laterCooldown    = 24 * time.Hour

	// repeatsForget is walkie's own policy for when a run of 429s is over, not a WhatsApp
	// limit: this long after the last one, the next 429 is step 1 again.
	repeatsForget = 7 * 24 * time.Hour

	// thirtyMinutePolicy is the marker of the build before the steps. Its blocks keep their
	// deadline and count as step 1.
	thirtyMinutePolicy = "30m"

	// legacyCreationCooldown is the policy earlier builds wrote into saved blocks. A saved
	// deadline from then implies its refusal time, which the new policy counts from.
	legacyCreationCooldown = 24 * time.Hour

	// CreationPolicy marks the policy a saved block was written under, so a block from an
	// older policy converts once and is never shortened again on a later read.
	CreationPolicy = "steps"

	// CreatesPerHour and CreatesPerDay are walkie's own policy for how many groups the account
	// may make, not WhatsApp's limits: WhatsApp publishes none. They change when telemetry
	// shows the real ones.
	CreatesPerHour   = 6
	CreatesPerDay    = 20
	CreateHourWindow = time.Hour
	CreateDayWindow  = 24 * time.Hour

	// CreationPhase* are the states one attempt can be in. An intent is written before the
	// external call, so a crash leaves a record, never a silent attempt.
	CreationPhaseIntent  = "intent"
	CreationPhaseCreated = "created"
	CreationPhaseBlocked = "blocked"
)

// GroupCreationGuard is the persisted state of one account's group creation.
type GroupCreationGuard struct {
	Version int    `json:"v"`
	Account string `json:"account"` // sha256 of the canonical account identity, never the id
	// Attempt is the identity of the one unresolved attempt, empty when there is none.
	Attempt   string    `json:"attempt,omitempty"`
	Operation string    `json:"operation,omitempty"`
	Name      string    `json:"name,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	// GroupID is what an attempt returned, kept until the caller confirms it is saved.
	GroupID string `json:"group_id,omitempty"`
	Phase   string `json:"phase,omitempty"`
	// Workspace names the workspace a create belongs to, empty for the legacy shared
	// community. It lets recovery record a found community on the right workspace.
	Workspace string `json:"workspace,omitempty"`
	// BlockedUntil is when a recognised rate limit stops blocking new creation.
	BlockedUntil time.Time `json:"blocked_until,omitempty"`
	// Policy names the cooldown policy this block was written under, so a block saved by an
	// older policy converts once and never again. Empty means the legacy 24-hour policy.
	Policy string `json:"policy,omitempty"`
	// RefusedAt is when WhatsApp answered the rate limit, kept so a later policy change can be
	// applied without guessing the refusal time again.
	RefusedAt time.Time `json:"refused_at,omitempty"`
	// Repeats is how many 429s came in a row, so the next one blocks longer. Every rewrite of
	// the guard carries it.
	Repeats int `json:"repeats,omitempty"`
	// Detail is a short reason a person may read. It never holds an account id.
	Detail string `json:"detail,omitempty"`
}

// CreationStore is one account's guard file. It is private sidecar data: the old application
// never reads it, and no legacy file changes.
type CreationStore struct {
	dir  string // the state folder
	Now  func() time.Time
	File string
	// Creates is the count of groups this account made, kept beside the guard file.
	Creates string
}

// CreationClock is the time the guard and the create count read. A test pins it to stand on
// the exact edge of an hour or a day.
var CreationClock = time.Now

// CreateHourLimit and CreateDayLimit are the limits the budget check reads. They start as the
// policy above; only a test changes them, so old tests that make many groups are not refused.
var CreateHourLimit, CreateDayLimit = CreatesPerHour, CreatesPerDay

// CanonicalAccount is the account identity the guard is keyed by, hashed so a state path
// never carries a phone number.
func CanonicalAccount(phone string) string {
	sum := sha256.Sum256([]byte(delivery.DigitsOnly(phone)))
	return hex.EncodeToString(sum[:])
}

// NewCreationStore is the guard for one account in one state folder.
func NewCreationStore(dir, account string) *CreationStore {
	return &CreationStore{
		dir:     dir,
		Now:     CreationClock,
		File:    filepath.Join(dir, "group-create", CanonicalAccount(account)+".json"),
		Creates: filepath.Join(dir, "group-create", CanonicalAccount(account)+".creates.json"),
	}
}

// CreateRecord is one group this account made, and when.
type CreateRecord struct {
	Group string    `json:"group"`
	At    time.Time `json:"at"`
}

// createCount is the saved count file: the groups made in the last day, and the end of the
// window the last low-budget notice spoke for, so that window hears it only once.
type createCount struct {
	Version     int            `json:"v"`
	Creates     []CreateRecord `json:"creates"`
	NoticeUntil time.Time      `json:"notice_until,omitempty"`
}

// loadCount reads the count file. A missing file means no creates yet; anything else it cannot
// trust fails closed, because a broken count must never permit a create.
func (s *CreationStore) loadCount() (createCount, error) {
	var c createCount
	st, err := os.Lstat(s.Creates)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return c, errors.New("the group create count is a link")
	}
	data, err := os.ReadFile(s.Creates)
	if err != nil {
		return c, err
	}
	if len(data) == 0 || len(data) > 64<<10 {
		return c, errors.New("the group create count is empty or too large")
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("the group create count is unreadable: %v", err)
	}
	return c, nil
}

// saveCount writes the count file where a crash cannot leave half of it.
func (s *CreationStore) saveCount(c createCount) error {
	c.Version = 1
	if err := os.MkdirAll(filepath.Dir(s.Creates), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(s.Creates, append(data, '\n'))
}

// LoadCreates is the groups made in the last day.
func (s *CreationStore) LoadCreates() ([]CreateRecord, error) {
	c, err := s.loadCount()
	return c.Creates, err
}

// CountCreate adds one made group to the count. A group id already counted stays one, so a
// create and the join event it fires never count twice. Creates older than a day can never
// refuse anything again, so they are dropped to keep the file small.
func (s *CreationStore) CountCreate(group string) error {
	if group == "" {
		return errors.New("a create with no group id cannot be counted")
	}
	c, err := s.loadCount()
	if err != nil {
		return err
	}
	now := s.Now().UTC()
	kept := make([]CreateRecord, 0, len(c.Creates)+1)
	for _, made := range c.Creates {
		if made.Group == group {
			return nil
		}
		if now.Before(made.At.Add(CreateDayWindow)) {
			kept = append(kept, made)
		}
	}
	c.Creates = append(kept, CreateRecord{Group: group, At: now})
	return s.saveCount(c)
}

// budgetLimits are the two windows the budget counts in, with the most creates each allows.
func budgetLimits() []struct {
	window time.Duration
	max    int
} {
	return []struct {
		window time.Duration
		max    int
	}{{CreateHourWindow, CreateHourLimit}, {CreateDayWindow, CreateDayLimit}}
}

// InsideWindow is when each create still inside the window was made, oldest first. A create
// exactly a window old has left it.
func InsideWindow(creates []CreateRecord, now time.Time, window time.Duration) []time.Time {
	var inside []time.Time
	for _, c := range creates {
		if now.Before(c.At.Add(window)) {
			inside = append(inside, c.At)
		}
	}
	slices.SortFunc(inside, func(a, b time.Time) int { return a.Compare(b) })
	return inside
}

// budgetNext is when the budget allows the next create, or zero when it allows one now.
func (s *CreationStore) budgetNext() (time.Time, error) {
	creates, err := s.LoadCreates()
	if err != nil {
		return time.Time{}, err
	}
	now := s.Now()
	next := time.Time{}
	for _, limit := range budgetLimits() {
		inside := InsideWindow(creates, now, limit.window)
		if len(inside) < limit.max {
			continue
		}
		// A phone create can push the count past the limit, so the window frees a slot only
		// once enough of the oldest creates have left it.
		if free := inside[len(inside)-limit.max].Add(limit.window); free.After(next) {
			next = free
		}
	}
	return next, nil
}

// NextCreateAt is when the next create may go: the later of a running 429 block and the
// budget's next free slot. byBudget says the budget names that time. A zero time means a create
// may go now. Status, the create refusal and the Announcement notice all read it, so they never
// name two times for one state.
func (s *CreationStore) NextCreateAt(g GroupCreationGuard) (next time.Time, byBudget bool, err error) {
	budget, err := s.budgetNext()
	if err != nil {
		return time.Time{}, false, err
	}
	if blocked, until := s.Blocked(g); blocked && !budget.After(until) {
		return until, false, nil
	}
	return budget, !budget.IsZero(), nil
}

// OneLeftUntil is the end of the window in which only one create is left, or zero when more
// than one is left or none at all. The window ends when its oldest create ages out, since
// that frees a second create.
func (s *CreationStore) OneLeftUntil() (time.Time, error) {
	if next, err := s.budgetNext(); err != nil || !next.IsZero() {
		// With no create left, the refusal speaks, not this notice.
		return time.Time{}, err
	}
	creates, err := s.LoadCreates()
	if err != nil {
		return time.Time{}, err
	}
	now := s.Now()
	until := time.Time{}
	for _, limit := range budgetLimits() {
		inside := InsideWindow(creates, now, limit.window)
		if len(inside) == 0 || len(inside) != limit.max-1 {
			continue
		}
		if end := inside[0].Add(limit.window); end.After(until) {
			until = end
		}
	}
	return until, nil
}

// NoticeWindow is the end of the window the last low-budget notice spoke for.
func (s *CreationStore) NoticeWindow() (time.Time, error) {
	c, err := s.loadCount()
	return c.NoticeUntil, err
}

// SaveNoticeWindow records that the low-budget notice went out for the window ending at until.
func (s *CreationStore) SaveNoticeWindow(until time.Time) error {
	c, err := s.loadCount()
	if err != nil {
		return err
	}
	c.NoticeUntil = until.UTC()
	return s.saveCount(c)
}

// Load reads the guard, refusing anything it cannot trust. A missing file is a clean slate;
// every other failure fails closed, because a broken guard must never permit a create.
func (s *CreationStore) Load() (GroupCreationGuard, error) {
	var g GroupCreationGuard
	path := s.File
	if st, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return g, nil
		}
		return g, err
	} else if st.Mode()&os.ModeSymlink != 0 {
		return g, errors.New("the group creation guard is a link")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return g, err
	}
	if len(data) == 0 || len(data) > 64<<10 {
		return g, errors.New("the group creation guard is empty or too large")
	}
	if err := json.Unmarshal(data, &g); err != nil {
		return g, fmt.Errorf("the group creation guard is unreadable: %v", err)
	}
	if !g.BlockedUntil.IsZero() && g.Policy == thirtyMinutePolicy {
		// A 30-minute block is already right for step 1. Converting it as a legacy block would
		// move a running deadline into the past, so only its step and its marker change.
		g.Policy = CreationPolicy
		g.Repeats = max(g.Repeats, 1)
	} else if !g.BlockedUntil.IsZero() && g.Policy != CreationPolicy {
		// A block written under the 24-hour policy converts once. Its deadline implies the
		// refusal time, and the new policy counts from there, so the block can only get shorter.
		refused := g.BlockedUntil.Add(-legacyCreationCooldown)
		g.RefusedAt = refused
		g.BlockedUntil = refused.Add(CreationCooldown)
		g.Policy = CreationPolicy
		g.Repeats = 1
		if err := s.Save(g); err != nil {
			// Fail closed: a conversion nobody could save would be converted again on the next
			// read, moving the deadline further every time.
			return g, fmt.Errorf("the group creation guard could not be moved to the %s policy: %v", CreationPolicy, err)
		}
	}
	return g, nil
}

// Save writes the guard where a crash cannot leave half of it. The file goes to a temp name
// and is renamed into place, so a failed write leaves the last guard untouched.
func (s *CreationStore) Save(g GroupCreationGuard) error {
	g.Version = 1
	if err := os.MkdirAll(filepath.Dir(s.File), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(s.File, append(data, '\n'))
}

// Blocked reports whether the guard stops creation right now, and until when.
func (s *CreationStore) Blocked(g GroupCreationGuard) (bool, time.Time) {
	if g.BlockedUntil.IsZero() {
		return false, time.Time{}
	}
	// A deadline in the future blocks; the moment it passes it only permits a later explicit
	// request, and nothing starts one.
	now := s.Now()
	if now.Before(g.BlockedUntil) {
		return true, g.BlockedUntil
	}
	return false, g.BlockedUntil
}

// Begin records one new intent and returns its identity. It refuses while a cooldown runs or
// while an earlier attempt is unresolved: a second create during either is what keeps an
// account restricted.
func (s *CreationStore) Begin(operation, name string) (string, error) {
	return s.BeginFor(operation, name, "")
}

// BeginFor is Begin for one workspace's create: the workspace id travels with the intent, so
// a recovery records the group it finds on that workspace and not on the shared one.
func (s *CreationStore) BeginFor(operation, name, workspace string) (string, error) {
	g, err := s.Load()
	if err != nil {
		// Fail closed: a guard nobody can read must never permit a create.
		return "", fmt.Errorf("group creation is blocked: %v", err)
	}
	// The open attempt is named first. A cooldown can run beside it, as an older build left
	// it when a link-back was rate limited, and the attempt still refuses after that cooldown
	// ends: naming the cooldown's time would send the caller back at a time that is still
	// refused.
	if g.Attempt != "" {
		return "", fmt.Errorf("group creation attempt %s is unresolved; resolve it with walkie group-create", g.Attempt)
	}
	if blocked, until := s.Blocked(g); blocked {
		return "", fmt.Errorf("group creation is blocked until %s", until.UTC().Format(time.RFC3339))
	}
	attempt, err := newAttemptID()
	if err != nil {
		return "", err
	}
	g = GroupCreationGuard{
		Account:   g.Account,
		Attempt:   attempt,
		Operation: operation,
		Name:      name,
		Workspace: workspace,
		StartedAt: s.Now().UTC(),
		Phase:     CreationPhaseIntent,
		// The run of 429s outlives the attempt, so the next 429 still knows its step.
		Repeats:   g.Repeats,
		RefusedAt: g.RefusedAt,
	}
	if err := s.Save(g); err != nil {
		return "", err
	}
	return attempt, nil
}

// Created records the group an attempt returned, before the caller saves ownership. The
// attempt stays unresolved until that save is confirmed.
func (s *CreationStore) Created(attempt, group string) error {
	g, err := s.Load()
	if err != nil {
		return err
	}
	if g.Attempt != attempt {
		return fmt.Errorf("group creation attempt %s is not the open one", attempt)
	}
	g.GroupID = group
	g.Phase = CreationPhaseCreated
	// WhatsApp made a group for walkie again, so the run of 429s is over.
	g.Repeats = 0
	return s.Save(g)
}

// Finish clears the attempt once the caller confirmed the group is saved. A failed save keeps
// the attempt, so the group is never lost.
func (s *CreationStore) Finish(attempt string) error {
	g, err := s.Load()
	if err != nil {
		return err
	}
	if g.Attempt != attempt {
		return fmt.Errorf("group creation attempt %s is not the open one", attempt)
	}
	// Clearing an attempt never touches a cooldown that is running: only the attempt ends.
	next := GroupCreationGuard{Account: g.Account, BlockedUntil: g.BlockedUntil, Policy: g.Policy, RefusedAt: g.RefusedAt, Repeats: g.Repeats}
	if !g.BlockedUntil.IsZero() {
		next.Phase = CreationPhaseBlocked
		next.Detail = g.Detail
	}
	return s.Save(next)
}

// Block starts the cooldown after a recognised rate limit. It never shortens a deadline that
// is already further out.
func (s *CreationStore) Block(attempt, detail string) (time.Time, error) {
	g, err := s.Load()
	if err != nil {
		return time.Time{}, err
	}
	repeats := s.repeats(g) + 1
	until := s.Now().UTC().Add(cooldownFor(repeats))
	if g.BlockedUntil.After(until) {
		until = g.BlockedUntil
	}
	next := GroupCreationGuard{
		Account:      g.Account,
		Phase:        CreationPhaseBlocked,
		BlockedUntil: until,
		RefusedAt:    s.Now().UTC(),
		Policy:       CreationPolicy,
		Repeats:      repeats,
		Detail:       detail,
	}
	if g.Attempt != "" && g.Attempt != attempt {
		// The open attempt keeps its identity: a block never erases what is unresolved.
		next.Attempt, next.Operation, next.Name, next.StartedAt, next.GroupID, next.Workspace = g.Attempt, g.Operation, g.Name, g.StartedAt, g.GroupID, g.Workspace
	}
	if err := s.Save(next); err != nil {
		return time.Time{}, err
	}
	return until, nil
}

// newAttemptID is a short random identity for one attempt.
func newAttemptID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "gc_" + hex.EncodeToString(b), nil
}

// ExplicitRejection says whether an upstream error is a definite "no", not an unknown
// outcome: a 400-class answer that says why. Such an answer made nothing, so the attempt can
// be cleared.
func ExplicitRejection(err error) bool {
	if err == nil {
		return false
	}
	var iq *whatsmeow.IQError
	if errors.As(err, &iq) {
		return iq.Code >= 400 && iq.Code < 500 && iq.Code != 429
	}
	return false
}

// MissingGroup says the upstream answer means the group is gone or out of reach, not that the
// call failed: WhatsApp answers 404 item-not-found for a chat that no longer exists and 403
// forbidden for one this account cannot use any more.
func MissingGroup(err error) bool {
	var iq *whatsmeow.IQError
	return errors.As(err, &iq) && (iq.Code == 404 || iq.Code == 403)
}

// RequestEndedBeforeCall is the one NOT CREATED reply that leaves the guard clear: nothing was
// sent. A start reads it with GuardRefused, so both sides share this text.
const RequestEndedBeforeCall = "NOT CREATED: the request ended before the call"

// GuardRefused says whether a daemon reply is a refusal of the group creation guard: a
// rate-limit block, an unresolved attempt or a used-up create budget. Every NOT CREATED reply
// is one, except a request that ended before the call.
func GuardRefused(why string) bool {
	return strings.HasPrefix(why, "NOT CREATED:") && why != RequestEndedBeforeCall
}

// groupCreationAnswer is what the status and resolution requests return: the guard's state,
// with no account identity in it.
type groupCreationAnswer struct {
	// Blocked is when creation is blocked until, zero when it is not.
	BlockedUntil string `json:"blocked_until,omitempty"`
	// Attempt is the unresolved attempt, empty when there is none.
	Attempt   string `json:"attempt,omitempty"`
	Operation string `json:"operation,omitempty"`
	Name      string `json:"name,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Detail    string `json:"detail,omitempty"`
	// Step is which step of the cooldown the running block is, as text, empty with no block.
	Step string `json:"step,omitempty"`
	// Limit is "budget" when walkie's own create budget, not a 429 block, names BlockedUntil.
	Limit string `json:"limit,omitempty"`
	// The creates each budget window holds now, and the most it allows, as text. They are
	// empty when the count file cannot be read.
	HourCreates string `json:"hour_creates,omitempty"`
	HourLimit   string `json:"hour_limit,omitempty"`
	DayCreates  string `json:"day_creates,omitempty"`
	DayLimit    string `json:"day_limit,omitempty"`
	// CountUnreadable is the count file's path when it cannot be read.
	CountUnreadable string `json:"count_unreadable,omitempty"`
}

// Answer reads the guard into the shape a command prints.
func (s *CreationStore) Answer() (groupCreationAnswer, error) {
	g, err := s.Load()
	if err != nil {
		return groupCreationAnswer{}, err
	}
	out := groupCreationAnswer{
		Attempt:   g.Attempt,
		Operation: g.Operation,
		Name:      g.Name,
		GroupID:   g.GroupID,
		Phase:     g.Phase,
		Detail:    g.Detail,
	}
	creates, err := s.LoadCreates()
	if err != nil {
		// A broken count refuses every create, and nothing says when that ends. So the
		// answer names the file and no time; only an unresolved attempt still shows.
		out.CountUnreadable = s.Creates
		return out, nil
	}
	now := s.Now()
	out.HourCreates = strconv.Itoa(len(InsideWindow(creates, now, CreateHourWindow)))
	out.DayCreates = strconv.Itoa(len(InsideWindow(creates, now, CreateDayWindow)))
	out.HourLimit, out.DayLimit = strconv.Itoa(CreateHourLimit), strconv.Itoa(CreateDayLimit)
	// A deadline that has passed is no block. A guard written by an older policy is converted
	// and saved once while it is read here, so this read needs a writable state folder.
	next, byBudget, err := s.NextCreateAt(g)
	if err != nil {
		return groupCreationAnswer{}, err
	}
	switch {
	case byBudget:
		out.BlockedUntil, out.Limit = next.UTC().Format(time.RFC3339), "budget"
	case !next.IsZero():
		out.BlockedUntil = next.UTC().Format(time.RFC3339)
		out.Step = strconv.Itoa(max(s.repeats(g), 1))
	}
	return out, nil
}

// repeats is how many 429s in a row the guard holds now. Seven days after the last one the
// run is over.
func (s *CreationStore) repeats(g GroupCreationGuard) int {
	if !g.RefusedAt.IsZero() && !s.Now().Before(g.RefusedAt.Add(repeatsForget)) {
		return 0
	}
	return g.Repeats
}

// cooldownFor is how long the 429 with this step blocks creation.
func cooldownFor(step int) time.Duration {
	switch {
	case step <= 1:
		return CreationCooldown
	case step == 2:
		return secondCooldown
	}
	return laterCooldown
}
