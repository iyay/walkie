package outbound

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// NewReviewTools gives the browser calls of send --review. A test swaps it for a fake browser.
var NewReviewTools = delivery.DefaultReviewTools

// PrepareReview turns opt's review document into the file to send. While the user turned
// review sends off, it drops the file so only the text goes. A file that cannot become a PDF
// goes out as it is, and the line says why before the send result.
func PrepareReview(c *clienv.Env, opt *SendOptions) (cleanup func()) {
	if !ReviewAllowed(c.Dir, opt.N) {
		fmt.Fprintln(c.Out, "skipped: review sends are off")
		opt.Doc, opt.HasDoc = "", false
		return func() {}
	}
	// A path that cannot be read is left for the file check below, which says NOT SENT.
	if wire.RegularFile(opt.Doc) != nil {
		return func() {}
	}
	opt.Caption = reviewCaption(opt.Doc)
	send, cleanup, reason := delivery.ReviewFile(NewReviewTools(), opt.Doc)
	if reason != "" {
		fmt.Fprintf(c.Out, "review: sending the original file, %s\n", reason)
	}
	opt.Doc = send
	return cleanup
}

// reviewCaption is the caption of a review file: the id: line of the .md front matter, such
// as SPC-0272, so the user knows which spec or plan the file is. A file with no id shows its
// own name instead. Either goes in backticks, like every other id or path an answer names.
func reviewCaption(path string) string {
	name := "`" + filepath.Base(path) + "`"
	data, err := os.ReadFile(path)
	if err != nil {
		return name
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return name
	}
	front, _, closed := strings.Cut(text[4:], "\n---\n")
	if !closed {
		return name
	}
	for _, line := range strings.Split(front, "\n") {
		if id, ok := strings.CutPrefix(line, "id:"); ok {
			if id = strings.Trim(strings.TrimSpace(id), `"'`); id != "" {
				return "`" + id + "`"
			}
		}
	}
	return name
}
