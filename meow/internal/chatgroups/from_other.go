package chatgroups

import "go.mau.fi/whatsmeow/types"

// FromOther says whether someone other than the linked account sent a message. whatsmeow sets
// IsFromMe from the phone number or the LID, but the store may not have the LID yet, so the
// sender is also checked against both. An empty value never counts as a match.
func FromOther(src types.MessageSource, user, lid string) bool {
	if src.IsFromMe {
		return false
	}
	for _, j := range []types.JID{src.Sender, src.SenderAlt} {
		if j.IsEmpty() {
			continue
		}
		if id := j.ToNonAD().String(); id == user || id == lid {
			return false
		}
	}
	return true
}
