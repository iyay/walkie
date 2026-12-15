package outbound

import (
	"strings"

	"walkie/internal/delivery"
)

// UsedFeature names the feature a routed item shows the user already used. It reads the item
// before the order record replaces a media tag with a word.
func UsedFeature(r delivery.Routed) string {
	text := strings.TrimSpace(r.Text)
	switch {
	case r.Kind == "STATUS":
		return "status"
	case strings.HasPrefix(text, "[image "):
		return "photo"
	case strings.HasPrefix(text, "[voice "):
		return "voice"
	case strings.HasPrefix(text, "[document "):
		return "document"
	}
	return ""
}
