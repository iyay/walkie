package lifecycle

import (
	"fmt"
	"os"

	"walkie/internal/statedir"
)

// RestoreName puts back the name a failed rename replaced. A session that had no name file gets
// none again, so it keeps its Session <n> name.
func RestoreName(n int, path, old string) {
	var err error
	if old == "" {
		err = os.Remove(path)
	} else {
		err = statedir.WriteFile(path, old+"\n")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: session #%d's old name could not be put back: %v\n", n, err)
	}
}
