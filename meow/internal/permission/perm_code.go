package permission

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// permCodeAlphabet is what the random part of a prompt code is made of: lower case letters and
// digits, minus 0, o, 1, l and i, which look alike on a phone screen.
const permCodeAlphabet = "23456789abcdefghjkmnpqrstuvwxyz"

// PermCodeRandom is how many random characters follow the session number in a prompt code.
const PermCodeRandom = 3

// NewPermCode makes the answer code for one Announcement prompt of session n: the number, then
// random characters from crypto/rand, so no one can guess the code of a prompt they did not see.
func NewPermCode(n int) (string, error) {
	var b strings.Builder
	b.WriteString(strconv.Itoa(n))
	limit := big.NewInt(int64(len(permCodeAlphabet)))
	for i := 0; i < PermCodeRandom; i++ {
		pick, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", fmt.Errorf("answer code: %w", err)
		}
		b.WriteByte(permCodeAlphabet[pick.Int64()])
	}
	return b.String(), nil
}
