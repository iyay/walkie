package app

import (
	"context"
	"time"

	"walkie/internal/report"
)

// telemetryCheckGap is how often the daemon looks for finished days to send.
var telemetryCheckGap = time.Hour

// runTelemetry sends finished days once at start and then every hour, until the daemon quits.
func (s *server) runTelemetry() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	ticker := time.NewTicker(telemetryCheckGap)
	defer ticker.Stop()
	for {
		s.telemetrySendDue(ctx, time.Now())
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// telemetrySendDue sends each finished day as one request. It never takes s.mu, so a slow
// collector can not hold up chat delivery, and it never prints or tells the user anything.
func (s *server) telemetrySendDue(ctx context.Context, now time.Time) {
	store := *s.telemetry
	store.Now = func() time.Time { return now }
	reports, err := store.Pending()
	if err != nil {
		return
	}
	for _, r := range reports {
		if ctx.Err() != nil {
			return
		}
		if s.telemetryHTTP.SendTelemetry(ctx, store.Endpoint, r) == report.TelemetryDone {
			store.MarkSent(r.Day)
		}
	}
}

// telemetryPart is the daemon's own telemetry switch, for walkie telemetry status.
func (s *server) telemetryPart() string {
	if on, source := s.telemetry.Mode(); !on {
		return "off (" + source + ")"
	}
	return "on"
}
