package report

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"walkie/internal/buildinfo"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
)

var FeedbackIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var feedbackHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var feedbackWorkersHost = regexp.MustCompile(`^([a-z0-9-]+\.)+workers\.dev$`)
var feedbackAppsScriptPath = regexp.MustCompile(`^/macros/s/[A-Za-z0-9_-]+/exec$`)
var ErrFeedbackInactive = errors.New("feedback is not active; configure its endpoint and token")

type FeedbackConfig struct {
	Endpoint string `json:"endpoint"`
	Token    string `json:"token"`
}
type FeedbackOrigin struct {
	Account string `json:"account"`
	Chat    string `json:"chat"`
	Session int    `json:"session"`
	Binding string `json:"binding"`
}
type FeedbackItem struct {
	ID         string         `json:"id"`
	Source     string         `json:"source"`
	Endpoint   string         `json:"endpoint"`
	Credential string         `json:"credential"`
	Text       string         `json:"text"`
	Harness    string         `json:"harness"`
	Version    string         `json:"version"`
	Origin     FeedbackOrigin `json:"origin"`
	State      string         `json:"state"`
	Error      string         `json:"error,omitempty"`
	Next       time.Time      `json:"next"`
	Notified   string         `json:"notified,omitempty"`
	// MessageID is the user's /feedback message in WhatsApp. It stays on this machine and never
	// goes to the collector. A record saved before this field has none.
	MessageID string `json:"message_id,omitempty"`
}
type feedbackStore struct {
	Root    string
	builtIn FeedbackConfig
}

// Where the feedback endpoint and token in use came from; status prints these words.
const (
	feedbackSourceBuiltIn    = "built in"
	feedbackSourceConfigured = "configured"
)

func NewFeedbackStore(state string) *feedbackStore {
	return &feedbackStore{Root: filepath.Join(state, "feedback"), builtIn: FeedbackConfig{buildinfo.FeedbackEndpoint, buildinfo.FeedbackToken}}
}
func FeedbackHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
func FeedbackRandomID() (string, error) {
	var value [16]byte
	_, err := rand.Read(value[:])
	return hex.EncodeToString(value[:]), err
}

// feedbackEndpointOK takes only the owner's Worker collector, so a token never goes anywhere
// else. The host check also refuses a port, since a port is part of the host here.
func feedbackEndpointOK(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "https" && feedbackWorkersHost.MatchString(u.Host) && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && (u.Path == "" || u.Path == "/") && u.RawPath == ""
}

// feedbackOldEndpointOK matches the Apps Script collector that walkie used before the Worker.
// Items saved for it must still load, so status lists them and new feedback is not blocked.
// Their credentials do not pass feedbackEndpointOK, so they are never sent again.
func feedbackOldEndpointOK(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "https" && u.Host == "script.google.com" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && feedbackAppsScriptPath.MatchString(u.Path) && u.RawPath == ""
}
func (c FeedbackConfig) valid() bool {
	return feedbackEndpointOK(c.Endpoint) && len(c.Token) >= 32 && len(c.Token) <= 256 && !strings.ContainsAny(c.Token, " \t\r\n\x00") && utf8.ValidString(c.Token)
}
func (c FeedbackConfig) reference() string { return FeedbackHash(c.Endpoint + "\x00" + c.Token) }
func feedbackPayloadOK(text, harness, version string) bool {
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 4096 || !utf8.ValidString(version) || strings.TrimSpace(version) == "" || utf8.RuneCountInString(version) > 64 {
		return false
	}
	switch harness {
	case "Claude Code", "Codex", "OMP", "pi", "OpenCode", "Agent":
		return true
	}
	return false
}
func (s *feedbackStore) Lock(ctx context.Context) (func(), error) {
	for _, rel := range []string{"", "items", "credentials"} {
		p := filepath.Join(s.Root, rel)
		if err := os.MkdirAll(p, 0700); err != nil {
			return nil, errors.New("cannot create feedback state")
		}
		if err := os.Chmod(p, 0700); err != nil {
			return nil, errors.New("cannot protect feedback state")
		}
	}
	return statedir.LockPathCtx(ctx, filepath.Join(s.Root, "state.lock"), "feedback")
}
func FeedbackRead(path string, target any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 {
		return errors.New("feedback state cannot be read")
	}
	if err := json.Unmarshal(data, target); err != nil {
		return errors.New("feedback state is invalid")
	}
	return nil
}
func feedbackWrite(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return errors.New("cannot encode feedback state")
	}
	if len(data) > 65536 {
		return errors.New("feedback state is too large")
	}
	if err := statedir.WriteFileSynced(path, data); err != nil {
		return errors.New("cannot save feedback state")
	}
	return nil
}
func (s *feedbackStore) Configure(ctx context.Context, endpoint, token string) error {
	cfg := FeedbackConfig{endpoint, token}
	if !cfg.valid() {
		return errors.New("invalid feedback endpoint or token")
	}
	unlock, err := s.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := feedbackWrite(filepath.Join(s.Root, "credentials", cfg.reference()+".json"), cfg); err != nil {
		return err
	}
	return feedbackWrite(filepath.Join(s.Root, "config.json"), cfg)
}

// Resolve picks the endpoint and token to use. What the user configured always wins; the
// built-in pair is only the fallback, so a tester with no setup can still send feedback. A
// config the user made but cannot be read or is invalid is still their choice, so it leaves
// feedback inactive rather than letting the built-in pair take over.
func (s *feedbackStore) Resolve() (FeedbackConfig, string, error) {
	path := filepath.Join(s.Root, "config.json")
	var c FeedbackConfig
	err := FeedbackRead(path, &c)
	if err == nil && c.valid() {
		return c, feedbackSourceConfigured, nil
	}
	if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
		return FeedbackConfig{}, "", ErrFeedbackInactive
	}
	if s.builtIn.valid() {
		return s.builtIn, feedbackSourceBuiltIn, nil
	}
	return FeedbackConfig{}, "", ErrFeedbackInactive
}
func (s *feedbackStore) Config() (FeedbackConfig, error) {
	c, _, err := s.Resolve()
	return c, err
}
func (s *feedbackStore) Credential(item FeedbackItem) (FeedbackConfig, error) {
	var c FeedbackConfig
	if !feedbackHashPattern.MatchString(item.Credential) {
		return c, errors.New("invalid feedback credential reference")
	}
	// The built-in token is never saved to disk, so it is matched here by its reference.
	if s.builtIn.valid() && s.builtIn.Endpoint == item.Endpoint && s.builtIn.reference() == item.Credential {
		return s.builtIn, nil
	}
	if err := FeedbackRead(filepath.Join(s.Root, "credentials", item.Credential+".json"), &c); err != nil || !c.valid() || c.Endpoint != item.Endpoint || c.reference() != item.Credential {
		return FeedbackConfig{}, errors.New("feedback credential is unavailable")
	}
	return c, nil
}
func (s *feedbackStore) Load(id string) (FeedbackItem, error) {
	var rec FeedbackItem
	if !FeedbackIDPattern.MatchString(id) {
		return rec, errors.New("invalid feedback ID")
	}
	if err := FeedbackRead(filepath.Join(s.Root, "items", id+".json"), &rec); err != nil {
		return rec, errors.New("cannot read feedback record")
	}
	valid := rec.ID == id && feedbackHashPattern.MatchString(rec.Source) && feedbackHashPattern.MatchString(rec.Credential) && (feedbackEndpointOK(rec.Endpoint) || feedbackOldEndpointOK(rec.Endpoint)) && feedbackPayloadOK(rec.Text, rec.Harness, rec.Version) && rec.Origin.Account != "" && delivery.OutboxGroupID.MatchString(rec.Origin.Chat) && rec.Origin.Session >= 1 && rec.Origin.Session <= statedir.MaxSession && FeedbackIDPattern.MatchString(rec.Origin.Binding)
	if !valid || (rec.State != "pending" && rec.State != "sent" && rec.State != "failed") {
		return FeedbackItem{}, errors.New("feedback record is invalid")
	}
	return rec, nil
}
func (s *feedbackStore) Items() ([]FeedbackItem, error) {
	paths, err := os.ReadDir(filepath.Join(s.Root, "items"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot list feedback state")
	}
	var items []FeedbackItem
	for _, p := range paths {
		if strings.HasPrefix(p.Name(), ".") {
			continue
		}
		if p.IsDir() || !strings.HasSuffix(p.Name(), ".json") {
			return nil, errors.New("unexpected feedback state entry")
		}
		rec, err := s.Load(strings.TrimSuffix(p.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		items = append(items, rec)
	}
	return items, nil
}
func (s *feedbackStore) Accept(ctx context.Context, origin FeedbackOrigin, source, text, harness, version string) (FeedbackItem, error) {
	var empty FeedbackItem
	if !feedbackPayloadOK(text, harness, version) || source == "" || len(source) > 512 || origin.Account == "" || !delivery.OutboxGroupID.MatchString(origin.Chat) || origin.Session < 1 || origin.Session > statedir.MaxSession || !FeedbackIDPattern.MatchString(origin.Binding) {
		return empty, errors.New("invalid feedback submission")
	}
	unlock, err := s.Lock(ctx)
	if err != nil {
		return empty, err
	}
	defer unlock()
	cfg, err := s.Config()
	if err != nil {
		return empty, err
	}
	key := FeedbackHash(origin.Account + "\x00" + origin.Chat + "\x00" + source)
	items, err := s.Items()
	if err != nil {
		return empty, err
	}
	for _, rec := range items {
		if rec.Source == key {
			if rec.Text != text {
				return empty, errors.New("feedback source conflicts with saved content")
			}
			return rec, nil
		}
	}
	id, err := FeedbackRandomID()
	if err != nil {
		return empty, errors.New("cannot create feedback ID")
	}
	rec := FeedbackItem{ID: id, Source: key, Endpoint: cfg.Endpoint, Credential: cfg.reference(), Text: text, Harness: harness, Version: version, Origin: origin, State: "pending", Next: time.Now(), MessageID: source}
	if err := feedbackWrite(filepath.Join(s.Root, "items", id+".json"), rec); err != nil {
		return empty, err
	}
	return rec, nil
}

func (s *feedbackStore) Update(ctx context.Context, id string, change func(*FeedbackItem) error) (FeedbackItem, error) {
	var rec FeedbackItem
	unlock, err := s.Lock(ctx)
	if err != nil {
		return rec, err
	}
	defer unlock()
	rec, err = s.Load(id)
	if err != nil {
		return rec, err
	}
	if err = change(&rec); err != nil {
		return rec, err
	}
	if err = feedbackWrite(filepath.Join(s.Root, "items", id+".json"), rec); err != nil {
		return rec, err
	}
	return rec, nil
}
func (s *feedbackStore) Retry(ctx context.Context, id string) (FeedbackItem, error) {
	return s.Update(ctx, id, func(rec *FeedbackItem) error {
		cfg, err := s.Config()
		if err != nil {
			return err
		}
		if cfg.Endpoint != rec.Endpoint {
			return errors.New("feedback destination differs; old submissions cannot migrate")
		}
		if rec.State == "sent" {
			return errors.New("feedback is already saved")
		}
		rec.Credential = cfg.reference()
		rec.State = "pending"
		rec.Error = ""
		rec.Next = time.Now()
		rec.Notified = ""
		return nil
	})
}
