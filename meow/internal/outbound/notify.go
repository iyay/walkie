package outbound

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Keep the previous configuration if any part of a replacement cannot be saved.
func SaveNtfyConfig(dir, server, token, topic string) error {
	names := []string{"topic", "ntfy-url", "ntfy-token"}
	values := []string{topic, server, token}
	old := make([][]byte, len(names))
	for i, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("cannot read %s", name)
		}
		old[i] = data
	}
	for i, name := range names {
		if err := statedir.WriteFile(filepath.Join(dir, name), values[i]+"\n"); err != nil {
			unrestored := ""
			for j := i; j >= 0; j-- {
				path := filepath.Join(dir, names[j])
				current, readErr := os.ReadFile(path)
				if (readErr == nil && old[j] != nil && bytes.Equal(current, old[j])) || (os.IsNotExist(readErr) && old[j] == nil) {
					continue
				}
				var restoreErr error
				if old[j] == nil {
					restoreErr = os.Remove(path)
				} else {
					restoreErr = os.WriteFile(path, old[j], 0600)
				}
				if restoreErr != nil {
					unrestored = names[j]
				}
			}
			if unrestored != "" {
				return fmt.Errorf("cannot save %s; previous %s could not be restored", name, unrestored)
			}
			return fmt.Errorf("cannot save %s; previous settings kept", name)
		}
	}
	return nil
}

// PushTarget is the server and the token a request's push goes to, as one pair. The sender
// resolved both in its own process, and the daemon may run with another environment, so a
// request that names a server brings its token and the daemon's token is never mixed in. An
// old sender names none: the daemon then resolves both from its own settings.
func PushTarget(dir string, p *wire.PushRequest) (server, token string) {
	if p.URL != "" {
		return p.URL, p.Token
	}
	server = push.NtfyURL(dir)
	return server, push.NtfyToken(dir, server)
}

// NotifyText is the daemon's alert: one line in state/meow-notify.log, and the same line to
// the phone when the user chose pushes. A pairing code only travels here after that choice.
func NotifyText(dir, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	statedir.AppendLine(filepath.Join(dir, "meow-notify.log"), time.Now().Format("2006-01-02T15:04:05")+" "+text)
	// A push that fails is no reason to lose the alert: the log still has it.
	push.Ntfy(dir, "walkie", text, "", true)
}

// ProbeNtfy sends one push the user can ignore, so a saved server is one that works.
func ProbeNtfy(server, topic, token string) (int, error) {
	req, err := http.NewRequest("POST", server+"/"+url.PathEscape(topic), strings.NewReader("walkie server check, ignore this"))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Title", "walkie server check")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// LastPushFile is the session file that holds when this session last pushed. Every push the
// sender builds moves it once the send went out or was queued.
const LastPushFile = "last-push"

// NotifyOffFile marks a session whose phone pushes the user turned off. With no file the
// session may push, so a new session, and one from before this setting, starts on.
const NotifyOffFile = "notify-off"
