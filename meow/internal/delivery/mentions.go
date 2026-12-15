package delivery

import (
	"regexp"
	"strconv"
)

// groupMention is how WhatsApp writes a group mention inside the text: "@" and the group JID.
var groupMention = regexp.MustCompile(`@([0-9]+@g\.us)`)

// NamedMentions turns a mention of a session's group into that session's number, like "#6",
// and adds its word when it has one, like "#6 lucida". The agent knows sessions by number,
// never by group JID, so a raw JID would mean nothing to it. The word matches the group name
// the user sees. A group no session owns is left as it is.
func NamedMentions(st SessionState, text string) string {
	return groupMention.ReplaceAllStringFunc(text, func(m string) string {
		if n, ok := st.Group[m[1:]]; ok {
			if name := st.Name[n]; name != "" {
				return "#" + strconv.Itoa(n) + " " + name
			}
			return "#" + strconv.Itoa(n)
		}
		return m
	})
}
