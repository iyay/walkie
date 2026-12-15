package wsops

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// RecordAndPinAnnouncement records the attempt before any send, so an uncertain send never
// repeats, then sends and pins the line.
func RecordAndPinAnnouncement(ctx context.Context, wa whatsapp.Service, dir string, wsID, announcement string, n int) (status, warning string) {
	old := ""
	w, err := workspaces.Update(dir, wsID, func(cur *workspaces.Workspace) {
		old = cur.AnnouncementPinID
		cur.AnnouncementPin, cur.AnnouncementPinID = n, ""
	})
	if err != nil {
		return "failed", "Announcement pin record: " + brief.Line(err.Error())
	}
	// The earlier dispatcher's pin comes down first, so the Announcement shows one dispatcher.
	// A pin that will not come down only leaves an old pin up; the new one still goes.
	unpinWarning := ""
	if old != "" {
		if err := wa.UnpinMessage(ctx, announcement, old, wa.NewID()); err != nil {
			unpinWarning = "Announcement old pin: " + brief.Line(err.Error())
		}
	}
	id, status, warning := sendAnnouncementPin(ctx, wa, dir, announcement, w.Name, n)
	if status == "pinned" {
		// The id is kept so the next dispatcher can take this pin down.
		if _, err := workspaces.Update(dir, wsID, func(cur *workspaces.Workspace) {
			if cur.AnnouncementPin == n {
				cur.AnnouncementPinID = id
			}
		}); err != nil {
			warning = "Announcement pin id record: " + brief.Line(err.Error())
		}
	}
	if warning == "" {
		warning = unpinWarning
	}
	return status, warning
}

// AnnouncementPinBody is the dispatcher's intro for the Announcement, built from what its start
// saved. A file that is missing says unknown, so the pin still goes out.
func AnnouncementPinBody(d, workspaceName string, n int) string {
	project := strings.TrimSpace(statedir.SessionFile(d, "project"))
	if project == "" {
		project = workspaceName
	}
	model := strings.TrimSpace(statedir.SessionFile(d, "model"))
	if model == "" {
		model = "unknown"
	}
	home, _ := os.UserHomeDir()
	return launcher.DispatcherPinText(n, strings.TrimSpace(statedir.SessionFile(d, "name")), project, launcher.RunsIn(d), launcher.PinDir(strings.TrimSpace(statedir.SessionFile(d, "start-dir")), home), model)
}

// sendAnnouncementPin sends the dispatcher's intro to the Announcement and pins it. A queued
// pin and one that never waited both run it. id is the message that went up.
func sendAnnouncementPin(ctx context.Context, wa whatsapp.Service, dir string, announcement, workspaceName string, n int) (id, status, warning string) {
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	id, pinID := wa.NewID(), wa.NewID()
	// The echo and reactions are inert before WhatsApp can deliver either one.
	if err := delivery.RegisterSent(d, id, pinID); err != nil {
		return id, "failed", "Announcement pin sent ids: " + brief.Line(err.Error())
	}
	if err := statedir.AppendLine(filepath.Join(d, "quiet-ids"), id); err != nil {
		return id, "failed", "Announcement pin quiet ids: " + brief.Line(err.Error())
	}
	// No message secret, so the phone offers no reactions on it.
	if _, err := wa.SendTextID(ctx, announcement, AnnouncementPinBody(d, workspaceName, n), id); err != nil {
		return id, "failed", "Announcement pin text send: " + brief.Line(err.Error())
	}
	if err := wa.PinMessage(ctx, announcement, id, pinID); err != nil {
		return id, "text-sent", "Announcement line pin: " + brief.Line(err.Error())
	}
	return id, "pinned", ""
}
