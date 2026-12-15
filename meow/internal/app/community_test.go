package app

import "testing"

// The live spike of 2026-10-25 showed WhatsApp makes a community only from a create request
// holding a description and a parent; whatsmeow's own request (with ephemeral,
// member_add_mode and membership_approval_mode) got 400.
func TestCommunityNode(t *testing.T) {
	n := communityNode("Agents")
	if n.Tag != "create" || n.Attrs["subject"] != "Agents" {
		t.Fatalf("node %s %v", n.Tag, n.Attrs)
	}
	kids := n.GetChildren()
	if len(kids) != 2 {
		t.Fatalf("children = %d, want 2", len(kids))
	}
	desc, ok := n.GetOptionalChildByTag("description")
	if !ok || desc.AttrGetter().OptionalString("id") == "" {
		t.Fatal("no description with an id")
	}
	body, ok := desc.GetOptionalChildByTag("body")
	if b, _ := body.Content.([]byte); !ok || len(b) == 0 {
		t.Fatal("description has no body text")
	}
	parent, ok := n.GetOptionalChildByTag("parent")
	if !ok || parent.Attrs["default_membership_approval_mode"] != "request_required" {
		t.Fatalf("parent = %v", parent.Attrs)
	}
	for _, tag := range []string{"ephemeral", "member_add_mode", "membership_approval_mode"} {
		if _, ok := n.GetOptionalChildByTag(tag); ok {
			t.Errorf("has %s, which WhatsApp refuses for a community", tag)
		}
	}
}
