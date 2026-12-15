package report

import (
	"context"
	"fmt"
	"os"
)

func FeedbackNotified(dir, id, key string) {
	_, err := NewFeedbackStore(dir).Update(context.Background(), id, func(rec *FeedbackItem) error { rec.Notified = key; return nil })
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: feedback notice state could not be saved")
	}
}
