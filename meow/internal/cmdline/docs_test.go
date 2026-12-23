package cmdline

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// allowedNumbers are the only phone-sized numbers a shared file may hold: the fake fixture ids
// (a second "You" chat included), the README example and two protobuf byte strings in the
// fake reaction writer.
var allowedNumbers = map[string]bool{
	"62800000001": true, "100000000000001": true, "100000000000009": true, "62812345678": true,
	"628111111111": true, "040800100118": true, "2000280030004": true,
}

// forbiddenNames are names of real people. Each is built from two pieces, so this file never
// matches its own check.
var forbiddenNames = []string{"iy" + "ay"}

var (
	// A date and time like 2026-10-25 06:15 has twelve digits but is no phone number.
	// So is a compact stamp like 20060102-150405 in a Go time layout or a backup file name.
	dateTimeShape = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}|\b(?:19|20)\d{2}[01]\d[0-3]\d[-T_]?[0-2]\d[0-5]\d(?:[0-5]\d)?\b`)
	// A full commit SHA, like the one that pins an action in a workflow, is forty hex digits
	// and often holds a long run of numbers. It is no phone number either.
	commitSHA = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	// A number written the way people type it: groups split by a space, dash or dot, with an
	// optional plus in front and brackets around a group. Each group is a whole run of digits,
	// so the tail of one long number and the head of the next never join into a fake one.
	writtenNumber = regexp.MustCompile(`\+?\(?\b\d{1,8}\b\)?(?:[ .\-]\(?\b\d{2,8}\b\)?){1,4}`)
	plainDigits   = regexp.MustCompile(`\d+`)
	nonDigits     = regexp.MustCompile(`\D`)
)

// phoneNumbersIn lists the phone-sized numbers (10 to 15 digits) in text that are not on the
// allowlist, in the order they first appear.
func phoneNumbersIn(text string) []string {
	text = dateTimeShape.ReplaceAllString(text, " ")
	text = commitSHA.ReplaceAllString(text, " ")
	var found []string
	seen := map[string]bool{}
	add := func(digits string) {
		if len(digits) < 10 || len(digits) > 15 || allowedNumbers[digits] || seen[digits] {
			return
		}
		seen[digits] = true
		found = append(found, digits)
	}
	for _, m := range writtenNumber.FindAllString(text, -1) {
		add(nonDigits.ReplaceAllString(m, ""))
	}
	for _, m := range plainDigits.FindAllString(text, -1) {
		add(m)
	}
	return found
}

// publicRepo is the two places the owner's name may show. One is the address of the public
// repo, which the README badges and the contributing guide link to. The other is the Pages
// site, which the one-line install and the page tags name. Each must be written exactly so,
// and the next letter must not make it a longer name, like a walkie-x repo.
var publicRepo = regexp.MustCompile(`(?:github\.com/` + forbiddenNames[0] + `|` + forbiddenNames[0] + `\.github\.io)/walkie($|[^A-Za-z0-9_-])`)

// hasPersonalName says whether text holds one of the forbidden names, in any case.
func hasPersonalName(text string) bool {
	lower := strings.ToLower(publicRepo.ReplaceAllString(text, "$1"))
	for _, name := range forbiddenNames {
		if strings.Contains(lower, name) {
			return true
		}
	}
	return false
}

func TestPhoneNumbersIn(t *testing.T) {
	// The fake numbers are built from pieces, so this file passes its own scan.
	intl, local := "628129"+"9990000", "0812"+"99990000"
	for text, want := range map[string][]string{
		"call " + intl + " now":                                      {intl},
		"call +" + intl + " now":                                     {intl},
		"call +62 812" + " 9999 0000 now":                            {intl},
		"call 0812" + "-9999-0000 now":                               {local},
		"call 0812" + ".9999.0000 now":                               {local},
		"call (0812)" + " 9999 0000 now":                             {local},
		"call +62 812345" + " 67890 now":                             {"62812345" + "67890"},
		"call 081234" + "-567890 now":                                {"081234" + "567890"},
		"at 2026-10-25 06:15 it broke":                               nil,
		"layout 20060102-150405 here":                                nil,
		"backup-20261028-153045.tar.gz":                              nil,
		"stamp 20261028T153045Z":                                     nil,
		"the fixture 62812345678":                                    nil,
		"a short 12345 number":                                       nil,
		"uses: x@0c5077e514198" + "68618aeaa5fe8019c62421857d6 # v2": nil,
	} {
		if got := phoneNumbersIn(text); !reflect.DeepEqual(got, want) {
			t.Errorf("phoneNumbersIn(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestPersonalNamesIn(t *testing.T) {
	name := forbiddenNames[0]
	repo := "github.com/" + name + "/walkie"
	pages := name + ".github.io/walkie"
	for text, want := range map[string]bool{
		"written by " + name:                                 true,
		"written by " + strings.ToUpper(name):                true,
		"written by " + strings.ToUpper(name[:1]) + name[1:]: true,
		"written by someone":                                 false,
		"the source is at https://" + repo + ".":             false,
		"badge https://" + repo + "/actions/workflows/x.yml": false,
		"the source is at " + strings.ToUpper(repo):          true,
		"the old repo github.com/" + name + "/skills":        true,
		"see " + repo + "-x":                                 true,
		"see " + repo + ", written by " + name:               true,
		"run https://" + pages + "/install.sh":               false,
		"see " + pages + "-x":                                true,
		"see " + name + ".github.io/other":                   true,
		"see " + strings.ToUpper(pages):                      true,
	} {
		if got := hasPersonalName(text); got != want {
			t.Errorf("hasPersonalName(%q) = %v, want %v", text, got, want)
		}
	}
}

// TestDocsHoldNoPersonalData scans every shared file. The walkie folder is meant to be shared,
// so no file may carry a real person's phone number or name. .acta/ (planning history) and
// state/ (the local setup) never leave this machine.
func TestDocsHoldNoPersonalData(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "--", ".", ":!.acta", ":!state", ":!meow/go.mod", ":!meow/go.sum").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	files := strings.Fields(string(out))
	if len(files) < 5 {
		t.Fatalf("found %d files to scan, want more", len(files))
	}
	// The root must be walkie, not this package's folder, or the docs and scripts go unscanned.
	for _, want := range []string{"README.md", "SKILL.md", "release/build.sh"} {
		if !slices.Contains(files, want) {
			t.Fatalf("the scan misses %s", want)
		}
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			// A file deleted in the working tree but still in the index has nothing to scan.
			continue
		}
		text := string(data)
		if bad := phoneNumbersIn(text); len(bad) > 0 {
			t.Errorf("%s holds a phone-sized number: %v", f, bad)
		}
		if hasPersonalName(text) {
			t.Errorf("%s holds a personal name", f)
		}
	}
}
