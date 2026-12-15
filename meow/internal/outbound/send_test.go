package outbound

import "testing"

// walkie's own notices go through the same send command without --move; they run no Git.
func TestBoardPartsOnlyForAgentSends(t *testing.T) {
	parts := map[string]string{}
	SendOptions{}.AddBoardParts(parts)
	if _, ok := parts["where"]; ok {
		t.Fatalf("a notice asked Git: %v", parts)
	}
	SendOptions{Moves: true}.AddBoardParts(parts)
	if _, ok := parts["where"]; !ok {
		t.Fatalf("an agent send has no where: %v", parts)
	}
}
