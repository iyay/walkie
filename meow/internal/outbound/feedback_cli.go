package outbound

import (
	"context"
	"fmt"
	"io"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/report"
)

func FeedbackCommand(c *clienv.Env, ctx context.Context, args []string) int {
	store := report.NewFeedbackStore(c.Dir)
	fail := func(err error) int { fmt.Fprintln(c.Err, err); return 1 }
	if len(args) == 3 && args[0] == "configure" && args[1] == "--endpoint" {
		data, err := io.ReadAll(io.LimitReader(c.In, 258))
		if err != nil || len(data) > 257 {
			return fail(fmt.Errorf("read one feedback token from stdin, at most 256 characters"))
		}
		if err = store.Configure(ctx, args[2], strings.TrimSpace(string(data))); err != nil {
			return fail(err)
		}
		fmt.Fprintln(c.Out, "Feedback configured; walkie has not contacted the collector yet.")
		return 0
	}
	if len(args) == 1 && args[0] == "status" {
		items, err := store.Items()
		if err != nil {
			return fail(err)
		}
		source := "none"
		if _, name, err := store.Resolve(); err == nil {
			source = name
		}
		fmt.Fprintf(c.Out, "Feedback source: %s\n", source)
		for _, rec := range items {
			fmt.Fprintf(c.Out, "%s %s\n", rec.ID, rec.State)
		}
		if len(items) == 0 {
			fmt.Fprintln(c.Out, "No feedback submissions.")
		}
		return 0
	}
	if len(args) == 2 && args[0] == "retry" {
		rec, err := store.Retry(ctx, args[1])
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(c.Out, "%s pending; the daemon will retry with the same ID.\n", rec.ID)
		return 0
	}
	fmt.Fprintln(c.Err, "usage: walkie feedback configure --endpoint <https-url> < token-file | status | retry <id>")
	return 2
}
