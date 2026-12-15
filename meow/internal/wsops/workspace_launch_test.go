package wsops

import (
	"testing"
)

func TestDefaultBackendIsRexInsideRex(t *testing.T) {
	for _, tc := range []struct{ rex, server, herdr, app, want string }{
		{"session:1", "unix:///x", "", "", "rex"},
		{"session:1", "", "", "", "terminal"},
		{"session:1", " ", "", "", "terminal"},
		{"", "", "", "", "terminal"},
		{"", "", "1", "", "herdr"},
		{"session:1", "unix:///x", "1", "", "rex"},
		// The Herdr app's terminals are a separate product from the Herdr TUI.
		{"", "", "", "t7", "herdr-app"},
		{"", "", "1", "t7", "herdr"},
	} {
		t.Setenv("REX_SESSION", tc.rex)
		t.Setenv("REX_SERVER", tc.server)
		t.Setenv("HERDR_ENV", tc.herdr)
		t.Setenv("HC_TERMINAL_ID", tc.app)
		if got := DefaultWorkspaceBackend(); got != tc.want {
			t.Fatalf("%+v: %q", tc, got)
		}
	}
}
