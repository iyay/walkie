package harnesskit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"walkie/internal/delivery"
)

// openCodeSupport is the V2 API major this release speaks. OpenCode V2 routes are
// experimental, so a different major is refused rather than guessed at.
const openCodeMajor = 2

// openCodePromptTimeout bounds one prompt admission call: the service answers as soon as the
// prompt is queued for the agent loop, not when the agent finishes.
const openCodePromptTimeout = 30 * time.Second

// OpenCodeSessionID is the shape of a V2 session id, the identity a plugin callback hands us.
var OpenCodeSessionID = regexp.MustCompile(`^ses_[A-Za-z0-9_-]+$`)

// openCodeVersion is the version number inside whatever `opencode --version` prints.
var openCodeVersion = regexp.MustCompile(`(\d+)\.(\d+)`)

// OpenCodeService is the running OpenCode V2 service that owns the session of a reply.
type OpenCodeService struct {
	Base     string // like http://127.0.0.1:49374
	Password string // the service password, sent as HTTP basic auth
}

// OpenCodeAdapter hands a reply to an OpenCode session through its V2 prompt route. The
// session id comes from the plugin's command callback, never from an environment variable.
type OpenCodeAdapter struct {
	// Service is the discovered service; discover is the error that stopped discovery, so a
	// reply is refused with that reason instead of vanishing.
	Service  OpenCodeService
	discover error
	Client   *http.Client
	// Session is the OpenCode session the walkie session is bound to now. It wins over the
	// one a reply was recorded for, so a reply recorded before a takeover reaches the new owner.
	Session string
}

// Admit queues the reply as one user message in that exact session.
func (a OpenCodeAdapter) Admit(ctx context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
	return a.AdmitCarrying(ctx, item, rec, nil)
}

// CarriesQuiet is true: each reply is one prompt, and so one message.
func (OpenCodeAdapter) CarriesQuiet() bool { return true }

// AdmitCarrying queues the reply with lines added after its own, all in one prompt.
func (a OpenCodeAdapter) AdmitCarrying(ctx context.Context, item delivery.Routed, rec delivery.Record, lines []string) (delivery.Admission, error) {
	if a.discover != nil {
		return delivery.AdmissionQueued, a.discover
	}
	session := rec.HarnessID
	if a.Session != "" {
		session = a.Session
	}
	if !OpenCodeSessionID.MatchString(session) {
		return delivery.AdmissionQueued, fmt.Errorf("OpenCode needs the session id its plugin supplies, got %q", session)
	}
	// The prompt carries the same line every other harness gets, so a peer item keeps its kind
	// and its sender and is never read as the user's order.
	body := map[string]string{"text": strings.Join(append([]string{ReplyLine(item, rec)}, lines...), "\n")}
	// The documented idempotency identity: a repeated id names the same user message.
	body["id"] = OpenCodeMessageID(rec.Source)
	payload, err := json.Marshal(body)
	if err != nil {
		return delivery.AdmissionQueued, err
	}
	ctx, cancel := context.WithTimeout(ctx, openCodePromptTimeout)
	defer cancel()
	target := a.Service.Base + "/api/session/" + url.PathEscape(session) + "/prompt"
	req, err := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(payload))
	if err != nil {
		return delivery.AdmissionQueued, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("opencode", a.Service.Password)
	resp, err := a.httpClient().Do(req)
	if err != nil {
		// A lost answer is not a lost reply: it may sit in the session's inbox already.
		return delivery.AdmissionUncertain, fmt.Errorf("OpenCode prompt: %v", err)
	}
	defer resp.Body.Close()
	var answer struct {
		Data json.RawMessage `json:"data"`
		Tag  string          `json:"_tag"`
		Text string          `json:"message"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&answer)
	switch {
	case resp.StatusCode == http.StatusOK && len(answer.Data) > 0:
		return delivery.AdmissionConfirmed, nil
	case resp.StatusCode == http.StatusOK:
		// An answer without the admitted message proves nothing.
		return delivery.AdmissionUncertain, errors.New("OpenCode answered without admitting the prompt")
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusConflict:
		// A refusal: the session did not take this reply, and the reason says why.
		reason := answer.Text
		if reason == "" {
			reason = fmt.Sprintf("OpenCode answered http %d", resp.StatusCode)
		}
		return delivery.AdmissionQueued, errors.New(reason)
	}
	// A conflict, a server error: the prompt may have landed, so only a person can say.
	return delivery.AdmissionUncertain, fmt.Errorf("OpenCode answered http %d", resp.StatusCode)
}

func (a OpenCodeAdapter) httpClient() *http.Client {
	if a.Client != nil {
		return a.Client
	}
	return &http.Client{Timeout: openCodePromptTimeout}
}

// OpenCodeMessageID turns a queue item id into the message id the V2 prompt route accepts.
// It is stable for one reply, and it ends with a hash of the raw id, so two different replies
// can never share it even after an unsafe character is replaced.
func OpenCodeMessageID(source string) string {
	var b strings.Builder
	b.WriteString("msg_")
	for _, r := range source {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 100 {
			break
		}
	}
	sum := sha256.Sum256([]byte(source))
	return b.String() + "_" + hex.EncodeToString(sum[:4])
}

// discoverOpenCode finds the service the user already runs and checks that this release can
// talk to it. It never starts one: a second service would not know the user's session.
func discoverOpenCode() (OpenCodeService, error) {
	return discoverOpenCodeWith(runOpenCodeVersion, runOpenCodeStatus, readOpenCodeConfig)
}

// discoverOpenCodeWith is discoverOpenCode with its three outside calls named, so a test can
// describe a machine instead of having one.
func discoverOpenCodeWith(version func() (string, error), status func() (string, error), readConfig func() ([]byte, error)) (OpenCodeService, error) {
	raw, err := version()
	if err != nil {
		return OpenCodeService{}, fmt.Errorf("OpenCode is not installed here: %v", err)
	}
	major, err := openCodeVersionMajor(raw)
	if err != nil {
		return OpenCodeService{}, err
	}
	if major != openCodeMajor {
		return OpenCodeService{}, fmt.Errorf("OpenCode %s is not the supported V2 API (need %d.x)", strings.TrimSpace(raw), openCodeMajor)
	}
	out, err := status()
	if err != nil {
		return OpenCodeService{}, fmt.Errorf("no running OpenCode service: %v", err)
	}
	base := strings.TrimSpace(strings.Split(out, "\n")[0])
	if base == "" {
		return OpenCodeService{}, errors.New("no running OpenCode service")
	}
	if err := checkLocalURL(base); err != nil {
		return OpenCodeService{}, err
	}
	cfg, err := readConfig()
	if err != nil {
		return OpenCodeService{}, fmt.Errorf("cannot read the OpenCode service password: %v", err)
	}
	var stored struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(cfg, &stored); err != nil || stored.Password == "" {
		return OpenCodeService{}, errors.New("the OpenCode service password is missing")
	}
	return OpenCodeService{Base: strings.TrimRight(base, "/"), Password: stored.Password}, nil
}

// checkLocalURL refuses a service that is not on this machine: a reply carries the user's
// words, and they belong to the local service only.
func checkLocalURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("OpenCode service address %q is not a URL", raw)
	}
	host := u.Hostname()
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("OpenCode service %q is not on this machine", raw)
}

// openCodeVersionMajor reads the major version from the output of `opencode --version`. The
// installed CLI prints "opencode v2.2.0", and another release may print only "2.2.0", so the
// first version number in the text is taken, not the whole line.
func openCodeVersionMajor(raw string) (int, error) {
	m := openCodeVersion.FindStringSubmatch(raw)
	if m == nil {
		return 0, fmt.Errorf("cannot read the OpenCode version from %q", strings.TrimSpace(raw))
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("cannot read the OpenCode version from %q", strings.TrimSpace(raw))
	}
	return n, nil
}

// runOpenCodeVersion is the real version call.
func runOpenCodeVersion() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), openCodePromptTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "opencode", "--version").Output()
	return string(out), err
}

// runOpenCodeStatus is the real service discovery: it prints the address of the service the
// user already runs, if any.
func runOpenCodeStatus() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), openCodePromptTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "opencode", "service", "status").Output()
	return string(out), err
}

// readOpenCodeConfig reads the service password the user's OpenCode wrote.
func readOpenCodeConfig() ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(home, ".config", "opencode", "service.json"))
}

// openCodeCheckTimeout is how long walkie waits for the service to say whether a session exists.
const openCodeCheckTimeout = 5 * time.Second

// OpenCodeSessionState says whether an OpenCode session is still there to take replies. The
// service keeps a session until someone deletes it, and a reply still runs in a session nobody
// looks at, so only a session the service no longer has has stopped. A test replaces it.
var OpenCodeSessionState = func(id string) (bool, string) {
	service, err := discoverOpenCode()
	if err != nil {
		return false, fmt.Sprintf("cannot tell whether it stopped: %v", err)
	}
	return openCodeSessionStateAt(service, &http.Client{Timeout: openCodeCheckTimeout}, id)
}

// openCodeSessionStateAt asks one service about one session: found is alive, the service's own
// "not found" is stopped, and any other answer means nobody can tell.
func openCodeSessionStateAt(service OpenCodeService, client *http.Client, id string) (bool, string) {
	req, err := http.NewRequest("GET", service.Base+"/api/session/"+url.PathEscape(id), nil)
	if err != nil {
		return false, fmt.Sprintf("cannot tell whether it stopped: %v", err)
	}
	req.SetBasicAuth("opencode", service.Password)
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Sprintf("cannot tell whether it stopped: the OpenCode service did not answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true, ""
	}
	var answer struct {
		Tag string `json:"_tag"`
	}
	if resp.StatusCode == http.StatusNotFound && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&answer) == nil && answer.Tag == "SessionNotFoundError" {
		return false, ""
	}
	return false, fmt.Sprintf("cannot tell whether it stopped: the OpenCode service answered %s", resp.Status)
}

// OpenCodeAdapterFor builds the adapter of the OpenCode session a walkie session is bound to,
// discovering the service once per call so a service that started after the daemon did still
// works.
func OpenCodeAdapterFor(session string) Adapter {
	service, err := discoverOpenCode()
	return OpenCodeAdapter{Service: service, discover: err, Session: session}
}

// openCodeModelAt reads the model an OpenCode session runs on, so a start can pin it without
// asking the agent. The value is the model id and its variant, like "beam-free · max"; a
// session with no variant keeps the id alone. Any other answer is an error and the start
// pins unknown instead.
func openCodeModelAt(service OpenCodeService, client *http.Client, id string) (string, error) {
	req, err := http.NewRequest("GET", service.Base+"/api/session/"+url.PathEscape(id), nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth("opencode", service.Password)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the OpenCode service answered %s", resp.Status)
	}
	var answer struct {
		Data struct {
			Model struct {
				ID      string `json:"id"`
				Variant string `json:"variant"`
			} `json:"model"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer); err != nil {
		return "", err
	}
	model := answer.Data.Model
	if model.ID == "" {
		return "", errors.New("the OpenCode session names no model")
	}
	if model.Variant == "" {
		return model.ID, nil
	}
	return model.ID + EffortSep + model.Variant, nil
}

// OpenCodeModelFor reads the model of the OpenCode session a start is bound to. It is a
// variable so a test can name a machine instead of having one.
var OpenCodeModelFor = func(id string) (string, error) {
	service, err := discoverOpenCode()
	if err != nil {
		return "", err
	}
	return openCodeModelAt(service, &http.Client{Timeout: openCodeCheckTimeout}, id)
}
