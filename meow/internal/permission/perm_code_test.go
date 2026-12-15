package permission

import (
	"strconv"
	"strings"
	"testing"
)

// The code generator makes the session number and three random characters from a short list that
// has no look-alike characters.
func TestPermCodeHasTheSessionAndThreeSafeCharacters(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 400; i++ {
		n := 1 + i%99
		code, err := NewPermCode(n)
		if err != nil {
			t.Fatal(err)
		}
		prefix := strconv.Itoa(n)
		if len(code) != len(prefix)+3 || !strings.HasPrefix(code, prefix) {
			t.Fatalf("code %q for session %d, want the number then 3 characters", code, n)
		}
		for _, ch := range code[len(prefix):] {
			if !strings.ContainsRune(permCodeAlphabet, ch) {
				t.Fatalf("code %q holds %q, which is not in the alphabet", code, ch)
			}
		}
		seen[code] = true
	}
	if len(seen) < 100 {
		t.Fatalf("400 codes gave only %d different ones", len(seen))
	}
	for _, bad := range "0o1li" {
		if strings.ContainsRune(permCodeAlphabet, bad) {
			t.Fatalf("the alphabet holds the look-alike %q", bad)
		}
	}
	if len(permCodeAlphabet) < 25 {
		t.Fatalf("the alphabet has only %d characters", len(permCodeAlphabet))
	}
}
