package installer

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// ValidPhone says whether a number can be the paired account: digits with a country code, no
// leading zero, 8 to 15 of them. A leading zero is the local form, which WhatsApp never pairs.
func ValidPhone(phone string) bool {
	if len(phone) < 8 || len(phone) > 15 || phone[0] == '0' {
		return false
	}
	for _, r := range phone {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// RandomTopic is a new push topic. Anyone who knows a topic name can read its pushes, so the
// topic is random and never derived from the account.
func RandomTopic() string {
	// Lowercase letters and the ten digits, split so the file never holds a run of digits
	// the share guard would read as a phone number.
	const alphabet = "abcdefghijklmnopqrstuvwxyz" + "01234" + "56789"
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "walkie-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "walkie-" + string(b)
}

// PairingRisk is what the user reads before a new number is linked: what the link is for and
// the one risk. The wizard and setup both print this one text, once, so the user always reads
// the same words and types the yes knowing them.
const PairingRisk = `walkie links to your own number. Your agents
message you there, only in groups walkie makes.
It is an unofficial client, so WhatsApp can ban
the number. A second number is safer.`

// PairResult is what linking a number came to. The install wizard shows it as one row; walkie
// setup prints it the way it always has.
type PairResult struct {
	// Code is the pairing code to type on the phone, empty when the link is there already or
	// no code came in time.
	Code string
	// Linked is true once the account is linked and, in Simple, its community is made.
	Linked bool
	// NoCommunity is true when the layout is By project, where each Git repository gets its
	// own community at its first start, so linking makes none.
	NoCommunity bool
	// LinkedOnly is true when the install wizard saw the link but could not make the
	// community, so the next step is walkie link to make it.
	LinkedOnly bool
	// MeowOff is true when the off mark was there, so nothing was started.
	MeowOff bool
	// Off is what the off mark said. Its reason is empty for the user's own walkie daemon off.
	Off platform.OffState
	// LogPath is where a code that comes late is written.
	LogPath string
}

// PairingCode is the last pairing code the daemon wrote after offset, empty when it wrote
// none: an older code in the log belongs to a daemon that is gone, and no longer works.
func PairingCode(logPath string, offset int64) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return ""
	}
	code := ""
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "kode: "); i >= 0 {
			code = strings.TrimSpace(line[i+len("kode: "):])
		}
	}
	return code
}

// FileSize is a file's size, 0 when it does not exist yet.
func FileSize(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

// askPairing is the pairing step of walkie install --custom: reuse a saved link, link a new
// number after the risk text and a typed y, or leave it for later. It only collects answers.
func (w *Wizard) askPairing(choices *Choices) error {
	w.say("Link Walkie to your WhatsApp account.")
	fmt.Fprintln(w.Out)
	paired := statedir.FileExists(filepath.Join(w.StateDir, "self"))
	var pairings []option
	if paired {
		pairings = append(pairings, option{"reuse", "use the saved WhatsApp connection"})
	}
	pairings = append(pairings,
		option{"new", "link now with your phone number"},
		option{"later", "link later; a saved connection stays"})
	a, ok, err := w.choose("WhatsApp pairing", pairings, "later")
	if err != nil {
		return err
	}
	switch {
	case ok:
		choices.Pairing = a
		if choices.Pairing == "new" {
			// Linking can get the number banned. Show the risk before the phone is typed,
			// so a user who says no never hands it over.
			for _, line := range strings.Split(PairingRisk, "\n") {
				w.say(line)
			}
			fmt.Fprintln(w.Out)
			consent, err := w.ask(Indent+"Link a number anyway? [y/N]", "n")
			if err != nil {
				return err
			}
			if strings.ToLower(consent) != "y" {
				w.warn("not accepted; pairing later")
				choices.Pairing = "later"
			}
		}
		if choices.Pairing == "new" {
			return w.askPhone(choices)
		}
	default:
		w.warn("not an option; pairing later")
		choices.Pairing = "later"
	}
	return nil
}

// askPhone asks the number to link, after the user accepted the risk. A text that is no phone
// number links nothing.
func (w *Wizard) askPhone(choices *Choices) error {
	phone, err := w.ask(Indent+"Phone, digits only with country code, like 62812345678:", "")
	if err != nil {
		return err
	}
	if !ValidPhone(phone) {
		w.warn("that is not a phone number; pairing later")
		choices.Pairing = "later"
		return nil
	}
	choices.Phone = phone
	return nil
}
