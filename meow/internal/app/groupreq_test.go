package app

import "testing"

// Every session group asks for admin approval from the moment it exists, inside a community
// or not, because its invite link goes out on a public topic.
func TestGroupReqNeedsApproval(t *testing.T) {
	r, err := groupReq("Claude Code - x", "")
	if err != nil || !r.IsJoinApprovalRequired || !r.LinkedParentJID.IsEmpty() {
		t.Fatalf("plain group: %+v %v", r, err)
	}
	r, err = groupReq("Claude Code - y", "120363000000000009@g.us")
	if err != nil || !r.IsJoinApprovalRequired || r.LinkedParentJID.String() != "120363000000000009@g.us" {
		t.Fatalf("community group: %+v %v", r, err)
	}
}
