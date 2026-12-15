package cmdline

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"walkie/internal/report"
)

func TestFeedbackCLIConfigAndStatus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WALKIE_STATE", dir)
	var out, errOut bytes.Buffer
	code := RunCLI(context.Background(), []string{"feedback", "configure", "--endpoint", feedbackTestEndpoint}, strings.NewReader(feedbackTestToken+"\n"), &out, &errOut)
	if code != 0 {
		t.Fatalf("configure %d: %s", code, errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), feedbackTestToken) {
		t.Fatal("token was echoed")
	}
	s := report.NewFeedbackStore(dir)
	item, err := s.Accept(context.Background(), feedbackTestOrigin(), "source", "private thought", "Codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	code = RunCLI(context.Background(), []string{"feedback", "status"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), item.ID+" pending") || strings.Contains(out.String(), "private thought") || strings.Contains(out.String(), feedbackTestToken) {
		t.Fatalf("status %d: %q", code, out.String())
	}
}
