package push

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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
