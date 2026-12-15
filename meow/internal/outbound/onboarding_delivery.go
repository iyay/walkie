package outbound

import (
	"slices"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/voicenote"
	"walkie/internal/workspaces"
)

// OnboardingStillVerified is the cheap re-check taken under the lock of server after the lookup: the same
// workspace record, not marked removing, still naming the Announcement the lookup returned, or
// the same Simple community with the session's own group still in it. It never reads WhatsApp,
// because that would put the stall back.
func OnboardingStillVerified(dir string, n int, target, community string) bool {
	d := statedir.SessionDir(dir, n)
	source := strings.TrimSpace(statedir.SessionFile(d, "group"))
	if ws := strings.TrimSpace(statedir.SessionFile(d, "workspace")); ws != "" {
		w, err := workspaces.LoadIn(dir, ws)
		return err == nil && !w.Removing && w.Announcement == target &&
			(slices.Contains(w.Groups, source) || (w.DispatcherSession == n && w.Announcement == source))
	}
	set, saved, err := clienv.GroupsIn(dir)
	return err == nil && saved == community && set[source]
}

func OnboardingCaps(dir, account string, n int, feature string) delivery.OnboardingContext {
	d := statedir.SessionDir(dir, n)
	c := delivery.OnboardingContext{Used: map[string]bool{}}
	_, feedbackErr := report.NewFeedbackStore(dir).Config()
	c.Feedback = feedbackErr == nil
	// A configured transcriber transcribes on any system; the native helper is the fallback.
	if feature == "voice" {
		if strings.TrimSpace(statedir.SessionFile(dir, "transcriber")) != "" {
			c.Voice = true
		} else if voicenote.NativeTranscriberAvailable() {
			c.Voice = voicenote.NativeVoiceReady()
		}
	}
	if account != "" {
		if st, err := delivery.ReadOnboarding(delivery.OnboardingPath(dir, account)); err == nil {
			for used := range st.Used {
				c.Used[used] = true
			}
		}
	}
	ws := strings.TrimSpace(statedir.SessionFile(d, "workspace"))
	if w, err := workspaces.LoadIn(dir, ws); err == nil && !w.Removing {
		c.ByProject = true
		c.NoDispatcher = w.Dispatcher == statedir.NoDispatcher
		st := delivery.ReadSessions(dir, time.Now())
		for _, other := range st.Live {
			if other != n && st.WorkspaceOf[other] == ws {
				c.Peer = true
			}
		}
	}
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if ready, ok := launcher.NewSessionHarnesses[harness]; ok {
		c.Fresh, _ = ready()
	}
	return c
}
