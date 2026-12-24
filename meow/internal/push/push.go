// Package push sends one push to the user's phone through an ntfy server, and reads the
// push settings from the state folder. No error text it makes holds the token.
package push

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"walkie/internal/statedir"
)

// NtfyDefault is the push server walkie uses when the user sets no other one.
const NtfyDefault = "https://ntfy.sh"

// NtfyURL is the push server: the environment wins, then the state folder, then ntfy.sh.
func NtfyURL(dir string) string {
	if v := os.Getenv("WALKIE_NTFY_URL"); v != "" {
		return v
	}
	if v := strings.TrimSpace(statedir.SessionFile(dir, "ntfy-url")); v != "" {
		return v
	}
	return NtfyDefault
}

// NtfyToken is the token to send to server, or none. A token is only for the server it was set
// with, since whoever runs another server could read it and use it. The environment wins, then
// the state folder. A token variable with no server variable is for the server in use.
func NtfyToken(dir, server string) string {
	if v := os.Getenv("WALKIE_NTFY_TOKEN"); v != "" {
		if own := os.Getenv("WALKIE_NTFY_URL"); own == "" || sameServer(own, server) {
			return v
		}
	}
	if sameServer(statedir.SessionFile(dir, "ntfy-url"), server) {
		return strings.TrimSpace(statedir.SessionFile(dir, "ntfy-token"))
	}
	return ""
}

// sameServer says whether two addresses are one server. Only spaces around them and slashes at
// their end may differ: a wrong no costs a refused push, a wrong yes gives a token away.
func sameServer(a, b string) bool {
	a, b = bareServer(a), bareServer(b)
	return a != "" && a == b
}

// bareServer is a server address without the spaces around it and the slashes at its end.
func bareServer(typed string) string { return strings.TrimRight(strings.TrimSpace(typed), "/") }

// TopicURL is the address a push to topic is posted to. Some servers answer two slashes in a row
// with a redirect and do not take the push.
func TopicURL(server, topic string) string {
	return bareServer(server) + "/" + url.PathEscape(topic)
}

// HealthURL is the page that says whether server is up. A GET on it posts nothing.
func HealthURL(server string) string { return bareServer(server) + "/v1/health" }

// maxRedirects is Go's own limit. A client loses it once it has a redirect rule of its own.
const maxRedirects = 10

// Client is the HTTP client for every request to a push server.
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: checkRedirect}
}

// checkRedirect follows a redirect only when the request keeps its method, and lets the token go
// no further than its own server. A 301, 302 or 303 turns a post into a GET with no message, and
// the 200 for that would pass for a sent push. A redirect that is not followed comes back to the
// caller as the answer, with its own status.
func checkRedirect(next *http.Request, via []*http.Request) error {
	if next.Method != via[0].Method || len(via) >= maxRedirects {
		return http.ErrUseLastResponse
	}
	// The token is only for the server of the first request, and Go puts it on again at each
	// step. Go looks at the host name alone, so it would hand the token to another port, to a
	// name under the host, and over plain http.
	own, to := via[0].URL, next.URL
	if to.Host != own.Host || (own.Scheme == "https" && to.Scheme != "https") {
		next.Header.Del("Authorization")
	}
	return nil
}

// NtfyTopic is the topic the user subscribed to. Empty or "off" means no pushes.
func NtfyTopic(dir string) string {
	topic := strings.TrimSpace(statedir.SessionFile(dir, "topic"))
	if topic == "off" {
		return ""
	}
	return topic
}

// Ntfy sends one notification to the user's phone. No topic is no consent to push, so
// nothing is sent then. The topic is public, so the caller puts no secret in the push. The
// server and the token are read here together, in this process.
func Ntfy(dir, title, note, click string, high bool) error {
	server := NtfyURL(dir)
	return NtfyTo(server, NtfyToken(dir, server), dir, title, note, click, high)
}

// Sleep, PostTimeout and TotalLimit are vars so a test can make them short.
var (
	Sleep       = time.Sleep
	PostTimeout = 15 * time.Second
	TotalLimit  = 40 * time.Second
)

// NtfyTo is Ntfy for a named server and the token that goes with it. The topic
// comes from dir. No error text holds the token.
func NtfyTo(server, token, dir, title, note, click string, high bool) error {
	topic := NtfyTopic(dir)
	if topic == "" {
		return nil
	}
	query := url.Values{"title": {title}}
	if click != "" {
		query.Set("click", click)
	}
	target := TopicURL(server, topic) + "?" + query.Encode()
	// A token with a line break would split into two headers on the wire.
	if token != "" && strings.ContainsAny(token, "\r\n") {
		return errors.New("token has a line break, refusing")
	}
	// One bad moment at the server must not lose the push. A transport error, 429 and 5xx are
	// tried again, three posts at most, all inside TotalLimit. Any other answer ends here.
	deadline := time.Now().Add(TotalLimit)
	waits := []time.Duration{time.Second, 3 * time.Second}
	var err error
	for try := 0; ; try++ {
		var again bool
		again, err = postPush(target, token, note, high, deadline)
		if err == nil || !again || try == len(waits) || time.Until(deadline) <= waits[try] {
			return err
		}
		Sleep(waits[try])
	}
}

// postPush makes one post. again says the failure is worth one more try: a transport error,
// 429 or 5xx.
func postPush(target, token, note string, high bool, deadline time.Time) (again bool, err error) {
	req, err := http.NewRequest("POST", target, strings.NewReader(note))
	if err != nil {
		return false, err
	}
	req.Header.Set("Tags", "robot")
	if high {
		req.Header.Set("Priority", "high")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	timeout := min(PostTimeout, time.Until(deadline))
	resp, err := Client(timeout).Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return retry, fmt.Errorf("ntfy answered http %d", resp.StatusCode)
	}
	return false, nil
}
