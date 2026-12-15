package workspaces

import (
	"os"
	"regexp"
	"strings"
)

// LaunchTokenShape is how a launch token looks, so a claim text cannot carry anything else.
var LaunchTokenShape = regexp.MustCompile(`^[0-9a-f]{12}$`)

// placeholderLaunch says a token is one walkie wrote on a record by itself: "old" for a worker
// an older build recorded, "session-<n>" for a worker that registered with no token. No launch
// ever got one of these, and anyone can guess them, so they prove nothing.
func placeholderLaunch(token string) bool {
	return token == "old" || strings.HasPrefix(token, "session-")
}

// EnvLaunch is the launch token this process was handed, or "" when it has none. A placeholder
// reads as none, so a variable set by hand never passes for a worker walkie launched.
func EnvLaunch() string {
	token := strings.TrimSpace(os.Getenv("WALKIE_LAUNCH"))
	if placeholderLaunch(token) {
		return ""
	}
	return token
}
