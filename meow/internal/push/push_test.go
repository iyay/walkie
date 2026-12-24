package push

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A push token is a secret between the user and one server. No other server may get it,
// wherever the server and the token come from.
func TestATokenOnlyGoesToItsOwnServer(t *testing.T) {
	const own, other = "https://own.example", "https://other.example"
	cases := []struct {
		name string
		// The two shell variables, then the two files of the state folder. Empty means not set.
		envURL, envToken, savedURL, savedToken string
		server, want                           string
	}{
		{name: "the variable names the saved server", envURL: own, savedURL: own, savedToken: "file-token",
			server: own, want: "file-token"},
		{name: "another server than the saved one", savedURL: own, savedToken: "file-token",
			server: other, want: ""},
		{name: "the saved address with http in place of https", savedURL: own, savedToken: "file-token",
			server: "http://own.example", want: ""},
		{name: "a longer address that starts with the saved one", savedURL: own, savedToken: "file-token",
			server: own + ".other.example", want: ""},
		{name: "a saved token with no saved server", savedToken: "file-token",
			server: NtfyDefault, want: ""},
		{name: "a token variable alone goes to the server in use", envToken: "env-token",
			server: other, want: "env-token"},
		{name: "both places name the server and the variable wins", envURL: own, envToken: "env-token", savedURL: own, savedToken: "file-token",
			server: own, want: "env-token"},
		{name: "the saved server while the variables name another", envURL: other, envToken: "env-token", savedURL: own, savedToken: "file-token",
			server: own, want: "file-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WALKIE_NTFY_URL", tc.envURL)
			t.Setenv("WALKIE_NTFY_TOKEN", tc.envToken)
			dir := stateFolder(t, map[string]string{"ntfy-url": tc.savedURL, "ntfy-token": tc.savedToken})
			if got := NtfyToken(dir, tc.server); got != tc.want {
				t.Errorf("the token for %s is %q, want %q", tc.server, got, tc.want)
			}
		})
	}
}

// A shell that names only another server must not hand it the token of the saved one. Ntfy picks
// the server and the token by itself, so nothing its caller does can put that right.
func TestNtfyKeepsTheSavedTokenFromAnotherServer(t *testing.T) {
	var tokens []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	t.Setenv("WALKIE_NTFY_URL", other.URL)
	t.Setenv("WALKIE_NTFY_TOKEN", "")
	dir := stateFolder(t, map[string]string{"topic": "walkie-abc", "ntfy-url": "https://own.example", "ntfy-token": "file-token"})
	if err := Ntfy(dir, "Session 1", "hello", "", false); err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0] != "" {
		t.Errorf("the other server got tokens %q, want one push with none", tokens)
	}
}

// A server may send a push on to another address. The token goes along only when that is the same
// server, since whoever runs another one could read it and use it.
func TestATokenStaysWithItsServerOnARedirect(t *testing.T) {
	t.Parallel()
	const own = "https://own.example/walkie-abc"
	cases := []struct {
		name, from, to string
		along          bool
	}{
		{"another path", own, "https://own.example/moved", true},
		{"another path of a plain http server", "http://own.example/walkie-abc", "http://own.example/moved", true},
		{"from plain http to https", "http://own.example/walkie-abc", own, true},
		{"from https to plain http", own, "http://own.example/walkie-abc", false},
		{"another port", own, "https://own.example:8443/walkie-abc", false},
		{"a name under the host", own, "https://push.own.example/walkie-abc", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, tc.from, strings.NewReader("hello"))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer file-token")
			network := &redirectTwice{to: tc.to}
			client := Client(time.Second)
			client.Transport = network
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			got := network.tokens
			if len(got) != 3 || (got[1] != "") != tc.along || (got[2] != "") != tc.along {
				t.Errorf("the requests carried the tokens %q, want three requests and the token in the last two: %v", got, tc.along)
			}
		})
	}
}

// redirectTwice stands in for the network. It sends the first request on to an address and the
// next one on to a path under it, takes the third, and keeps the token of each.
type redirectTwice struct {
	to     string
	tokens []string
}

func (r *redirectTwice) RoundTrip(req *http.Request) (*http.Response, error) {
	r.tokens = append(r.tokens, req.Header.Get("Authorization"))
	answer := httptest.NewRecorder()
	if step := len(r.tokens); step <= 2 {
		answer.Header().Set("Location", r.to+strings.Repeat("/again", step-1))
		answer.WriteHeader(http.StatusTemporaryRedirect)
	}
	return answer.Result(), nil
}

// stateFolder makes a state folder that holds these files.
func stateFolder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, value := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
