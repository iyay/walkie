package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

var errFeedbackRedirect = errors.New("feedback redirect refused")

type FeedbackClient struct{ http *http.Client }
type FeedbackResult struct {
	OK, Retryable bool
	Code          string
}

func NewFeedbackClient(transport http.RoundTripper) *FeedbackClient {
	return &FeedbackClient{http: &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		// The Worker answers the POST itself. A redirect could only carry the request, and
		// for feedback the token, somewhere else, so none is followed.
		return errFeedbackRedirect
	}}}
}
func (c *FeedbackClient) Send(ctx context.Context, item FeedbackItem, cfg FeedbackConfig) FeedbackResult {
	if !cfg.valid() || cfg.Endpoint != item.Endpoint || !FeedbackIDPattern.MatchString(item.ID) || !feedbackPayloadOK(item.Text, item.Harness, item.Version) {
		return FeedbackResult{Code: "invalid_config"}
	}
	body, err := json.Marshal(struct {
		Token   string `json:"token"`
		ID      string `json:"feedback_id"`
		Version string `json:"walkie_version"`
		Harness string `json:"harness"`
		Text    string `json:"feedback_text"`
	}{cfg.Token, item.ID, item.Version, item.Harness, item.Text})
	if err != nil || len(body) > 65536 {
		return FeedbackResult{Code: "invalid_input"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, item.Endpoint, bytes.NewReader(body))
	if err != nil {
		return FeedbackResult{Code: "invalid_config"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, errFeedbackRedirect) {
			return FeedbackResult{Code: "redirect_refused"}
		}
		return FeedbackResult{Retryable: true, Code: "connection_failed"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return FeedbackResult{Code: "invalid_token"}
	}
	if resp.StatusCode != http.StatusOK {
		return FeedbackResult{Retryable: resp.StatusCode == 429 || resp.StatusCode >= 500, Code: "http_error"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
	if err != nil || len(data) > 16384 {
		return FeedbackResult{Retryable: true, Code: "invalid_receipt"}
	}
	var receipt struct {
		OK        *bool  `json:"ok"`
		ID        string `json:"feedback_id"`
		Duplicate *bool  `json:"duplicate"`
		Error     string `json:"error"`
		Retryable *bool  `json:"retryable"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&receipt) != nil || dec.Decode(new(any)) != io.EOF || receipt.OK == nil {
		return FeedbackResult{Retryable: true, Code: "invalid_receipt"}
	}
	if *receipt.OK {
		if receipt.ID != item.ID || receipt.Duplicate == nil || receipt.Error != "" || receipt.Retryable != nil {
			return FeedbackResult{Retryable: true, Code: "invalid_receipt"}
		}
		return FeedbackResult{OK: true}
	}
	if receipt.Retryable == nil || receipt.ID != "" || receipt.Duplicate != nil {
		return FeedbackResult{Retryable: true, Code: "invalid_receipt"}
	}
	switch receipt.Error {
	case "invalid_input", "invalid_token", "invalid_config", "id_conflict":
		if !*receipt.Retryable {
			return FeedbackResult{Code: receipt.Error}
		}
	case "busy", "backend_unavailable":
		if *receipt.Retryable {
			return FeedbackResult{Retryable: true, Code: receipt.Error}
		}
	}
	return FeedbackResult{Retryable: true, Code: "invalid_receipt"}
}

// SendTelemetry posts one day. Only a receipt for this exact install ID and day, or a final
// refusal, settles it; anything unclear keeps the day for the next hour.
func (c *FeedbackClient) SendTelemetry(ctx context.Context, endpoint string, r TelemetryReport) telemetryOutcome {
	body, err := json.Marshal(r)
	if err != nil {
		return telemetryKeep
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return telemetryKeep
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return telemetryKeep
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
	if resp.StatusCode != http.StatusOK || err != nil || len(data) > 16384 {
		return telemetryKeep
	}
	var receipt struct {
		OK        *bool  `json:"ok"`
		InstallID string `json:"install_id"`
		Day       string `json:"day"`
		Duplicate *bool  `json:"duplicate"`
		Error     string `json:"error"`
		Retryable *bool  `json:"retryable"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&receipt) != nil || dec.Decode(new(any)) != io.EOF || receipt.OK == nil {
		return telemetryKeep
	}
	if *receipt.OK {
		if receipt.InstallID == r.InstallID && receipt.Day == r.Day && receipt.Duplicate != nil && receipt.Error == "" && receipt.Retryable == nil {
			return TelemetryDone
		}
		return telemetryKeep
	}
	if receipt.Retryable != nil && !*receipt.Retryable && receipt.Error != "" {
		return TelemetryDone
	}
	return telemetryKeep
}
