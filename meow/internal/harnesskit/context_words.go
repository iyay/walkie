package harnesskit

import (
	"fmt"
	"strings"

	"walkie/internal/brief"
)

// ContextReply is the one line /context answers with.
func ContextReply(dir string, n int) string {
	u, err := ReadContextUsage(dir, n)
	if err != nil {
		return "/context: " + brief.Line(err.Error())
	}
	var head string
	switch {
	case u.JustCompacted:
		head = "Context: just compacted from " + TokenCount(u.PreTokens) + "; the new size shows after the next turn"
	case u.Window == 0:
		head = "Context: " + TokenCount(u.Used) + " used; walkie cannot tell the window size"
	default:
		head = fmt.Sprintf("Context: %s / %s (%d%%)", TokenCount(u.Used), TokenCount(u.Window), u.Used*100/u.Window)
	}
	parts := []string{head}
	if u.Model != "" {
		parts = append(parts, u.Model)
	}
	if !u.CompactAt.IsZero() && !u.JustCompacted {
		parts = append(parts, "last compact "+u.CompactAt.Local().Format("2 Jan 15:04"))
	}
	return strings.Join(parts, " · ")
}

// TokenCount writes a token count the short way a phone screen needs: 980, 102k, 1M, 1.2M.
func TokenCount(n int) string {
	switch {
	case n >= 1000000 && n%1000000 == 0:
		return fmt.Sprintf("%dM", n/1000000)
	case n >= 1000000:
		return fmt.Sprintf("%.1fM", float64(n)/1000000)
	case n >= 1000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	}
	return fmt.Sprint(n)
}
