package harnesskit

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenCodeAdapterDiscoversTheRunningService(t *testing.T) {
	okVersion := func() (string, error) { return "v2.2.0\n", nil }
	okStatus := func() (string, error) { return "http://127.0.0.1:49374\n", nil }
	okConfig := func() ([]byte, error) { return []byte(`{"password":"secret"}`), nil }

	service, err := discoverOpenCodeWith(okVersion, okStatus, okConfig)
	if err != nil || service.Base != "http://127.0.0.1:49374" || service.Password != "secret" {
		t.Fatalf("discovery: %+v %v", service, err)
	}
	// Another major version is refused rather than guessed at.
	if _, err := discoverOpenCodeWith(func() (string, error) { return "v1.9.0", nil }, okStatus, okConfig); err == nil {
		t.Fatal("a V1 service must be refused")
	}
	// A service that is not on this machine never gets the user's words.
	for _, status := range []string{"http://10.1.2.3:49374", "https://opencode.example.com", "not a url"} {
		if _, err := discoverOpenCodeWith(okVersion, func() (string, error) { return status, nil }, okConfig); err == nil {
			t.Fatalf("service %q must be refused", status)
		}
	}
	// localhost and the loopback address are this machine.
	for _, status := range []string{"http://localhost:49374", "http://[::1]:49374"} {
		if _, err := discoverOpenCodeWith(okVersion, func() (string, error) { return status, nil }, okConfig); err != nil {
			t.Fatalf("service %q: %v", status, err)
		}
	}
	// No running service, no password, no tool: each is its own refusal.
	if _, err := discoverOpenCodeWith(okVersion, func() (string, error) { return "", errors.New("exit 1") }, okConfig); err == nil {
		t.Fatal("no running service must be refused")
	}
	if _, err := discoverOpenCodeWith(okVersion, okStatus, func() ([]byte, error) { return []byte(`{}`), nil }); err == nil {
		t.Fatal("a missing password must be refused")
	}
	if _, err := discoverOpenCodeWith(func() (string, error) { return "", errors.New("not found") }, okStatus, okConfig); err == nil {
		t.Fatal("a missing opencode must be refused")
	}
}

// OpenCodeMessageID keeps one stable identity per reply.
func TestOpenCodeMessageIDIsStable(t *testing.T) {
	first, again := OpenCodeMessageID("item-1"), OpenCodeMessageID("item-1")
	if first != again {
		t.Fatal("the same reply must keep one identity")
	}
	if OpenCodeMessageID("a/b") == OpenCodeMessageID("a_b") {
		t.Fatal("different replies need different identities")
	}
	if !strings.HasPrefix(OpenCodeMessageID("a/b"), "msg_") || strings.ContainsAny(OpenCodeMessageID("a/b"), "/ ") {
		t.Fatalf("id %q must match the documented shape", OpenCodeMessageID("a/b"))
	}
}

// The version gate reads the real output of the installed CLI.
func TestOpenCodeAdapterReadsTheRealVersion(t *testing.T) {
	for raw, want := range map[string]int{
		"opencode v2.2.0\n": 2,
		"v2.2.0":            2,
		"2.2.0":             2,
		"opencode 3.0.1":    3,
	} {
		if got, err := openCodeVersionMajor(raw); err != nil || got != want {
			t.Fatalf("%q: %d %v, want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "opencode", "version unknown"} {
		if _, err := openCodeVersionMajor(raw); err == nil {
			t.Fatalf("%q must not pass the version gate", raw)
		}
	}
	// The installed binary on this machine, if there is one.
	if out, err := runOpenCodeVersion(); err == nil {
		if major, err := openCodeVersionMajor(out); err != nil || major != openCodeMajor {
			t.Fatalf("installed opencode says %q: %d %v", out, major, err)
		}
	}
}

// The discovery path end to end, with the real output shape.
func TestOpenCodeAdapterDiscoversFromRealOutput(t *testing.T) {
	service, err := discoverOpenCodeWith(
		func() (string, error) { return "opencode v2.2.0\n", nil },
		func() (string, error) { return "http://127.0.0.1:49374\n", nil },
		func() ([]byte, error) { return []byte(`{"password":"secret"}`), nil },
	)
	if err != nil || service.Base != "http://127.0.0.1:49374" {
		t.Fatalf("discovery from the real output: %+v %v", service, err)
	}
}

func TestOpenCodeModelAt(t *testing.T) {
	var status int
	var answer string
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/session/ses_abc123" {
			http.NotFound(w, r)
			return
		}
		if user, pass, ok := r.BasicAuth(); !ok || user != "opencode" || pass != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(service.Close)
	ask := func() (string, error) {
		return openCodeModelAt(OpenCodeService{Base: service.URL, Password: "secret"}, service.Client(), "ses_abc123")
	}

	status, answer = http.StatusOK, `{"data":{"model":{"id":"beam-free","providerID":"opencode-go","variant":"max"}}}`
	if got, err := ask(); err != nil || got != "beam-free · max" {
		t.Fatalf("model: %q err %v, want beam-free · max", got, err)
	}
	status, answer = http.StatusOK, `{"data":{"model":{"id":"beam-free"}}}`
	if got, err := ask(); err != nil || got != "beam-free" {
		t.Fatalf("model without a variant: %q err %v, want the id alone", got, err)
	}
	for _, tc := range []struct {
		status int
		answer string
	}{
		{http.StatusInternalServerError, ""},
		{http.StatusOK, ""},
		{http.StatusOK, "not json"},
		{http.StatusOK, `{"data":{"model":{}}}`},
	} {
		status, answer = tc.status, tc.answer
		if got, err := ask(); err == nil || got != "" {
			t.Fatalf("answer %d %q: %q err %v, want an error and no value", tc.status, tc.answer, got, err)
		}
	}
}

func TestHarnessRuntimeOpenCodeSessionState(t *testing.T) {
	// OpenCode keeps a session in its service until someone deletes it, and a reply still
	// reaches a session nobody looks at. So a session the service has is alive, one it says it
	// does not have has stopped, and any other answer means nobody can tell.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "opencode" || pass != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/session/ses_live":
			w.Write([]byte(`{"data":{"id":"ses_live"}}`))
		case "/api/session/ses_gone":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"_tag":"SessionNotFoundError","sessionID":"ses_gone"}`))
		case "/api/session/ses_odd":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"_tag":"RouteNotFound"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	service := OpenCodeService{Base: server.URL, Password: "secret"}
	for _, tc := range []struct {
		id, password string
		alive, known bool
	}{
		{"ses_live", "secret", true, true},
		{"ses_gone", "secret", false, true},
		{"ses_odd", "secret", false, false},
		{"ses_boom", "secret", false, false},
		{"ses_live", "wrong", false, false},
	} {
		service.Password = tc.password
		alive, why := openCodeSessionStateAt(service, server.Client(), tc.id)
		if alive != tc.alive || (why == "") != tc.known {
			t.Fatalf("%s with %s: alive %v (%q), want alive %v known %v", tc.id, tc.password, alive, why, tc.alive, tc.known)
		}
	}
	// A service that cannot be reached says nothing either.
	server.Close()
	service.Password = "secret"
	if alive, why := openCodeSessionStateAt(service, server.Client(), "ses_live"); alive || !strings.Contains(why, "cannot tell") {
		t.Fatalf("a closed service reads alive %v (%q), want unknown", alive, why)
	}
}
