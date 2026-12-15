package wsops

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// Only this private onboarding path may send to an unbound Simple Announcement.
// It neither allowlists the target nor changes inbound command routing.
func OnboardingTarget(ctx context.Context, wa whatsapp.Service, dir string, n int) (string, string, error) {
	d := statedir.SessionDir(dir, n)
	source := strings.TrimSpace(statedir.SessionFile(d, "group"))
	ws := strings.TrimSpace(statedir.SessionFile(d, "workspace"))
	if ws != "" {
		w, err := workspaces.LoadIn(dir, ws)
		if err != nil || w.Removing || (!slices.Contains(w.Groups, source) && !(w.DispatcherSession == n && w.Announcement == source)) {
			return "", "", fmt.Errorf("invalid onboarding workspace binding")
		}
		target, err := FindAnnouncement(ctx, wa, w.Community)
		if err != nil || target != w.Announcement {
			return "", "", fmt.Errorf("unverified onboarding Announcement")
		}
		return target, w.Community, nil
	}
	set, community, err := clienv.GroupsIn(dir)
	if err != nil || !set[source] || community == "" {
		return "", "", fmt.Errorf("no onboarding community")
	}
	target, err := FindAnnouncement(ctx, wa, community)
	if err != nil {
		return "", "", err
	}
	return target, community, nil
}
