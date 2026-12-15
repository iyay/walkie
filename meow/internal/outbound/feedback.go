package outbound

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/report"
	"walkie/internal/statedir"
)

// Each logical session keeps this marker across resume and /new, but not deletion.
func FeedbackBinding(dir string) (string, error) {
	path := filepath.Join(dir, "feedback-binding")
	data, readErr := os.ReadFile(path)
	if readErr == nil {
		id := strings.TrimSpace(string(data))
		if report.FeedbackIDPattern.MatchString(id) {
			return id, nil
		}
		return "", fmt.Errorf("invalid feedback binding")
	}
	if !os.IsNotExist(readErr) {
		return "", fmt.Errorf("feedback binding cannot be read")
	}
	id, err := report.FeedbackRandomID()
	if err != nil {
		return "", err
	}
	if err := statedir.WriteFileSynced(path, []byte(id)); err != nil {
		return "", err
	}
	return id, nil
}
