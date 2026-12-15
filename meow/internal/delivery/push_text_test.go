package delivery

import (
	"strings"
	"testing"
)

func TestPushTextReplacesWhatLooksSecret(t *testing.T) {
	matches := map[string]string{
		"https://example.com/x":                 "a link",
		"deploy to build.internal.example.org":  "a host name",
		"server at 10.0.0.12 is up":             "an IP address",
		"mail me at someone@example.com":        "an e-mail address",
		"token " + strings.Repeat("aB3", 12):    "a key",
		"key sk-abcdef":                         "a key",
		"ghp_abcdef here":                       "a key",
		"xoxb-123 for slack":                    "a key",
		"AKIAABCDEFGH user":                     "a key",
		"eyJhbGciOi header":                     "a key",
		"Deploy ke api.tokoku.co.id udah jalan": "a host name",
		"Preview at feat-login.vercel.app":      "a host name",
	}
	for text, kind := range matches {
		got, gotKind := SafePushText(text)
		if got != PushTextPlain || gotKind != kind {
			t.Errorf("%q: %q %q, want %q %q", text, got, gotKind, PushTextPlain, kind)
		}
	}
	passes := []string{
		"Oke, gue mulai build sekarang.",
		"Tests are green, merging next.",
		"skills",
		"edited board.go and send.go",
		"walkie 1.4.2 is out",
		"meeting at 14:30",
		"Session 8 • skills",
		"a task-list and ab-12 stay",
		"fixed PO-4512 today",
		"Build PLN-0320 mulai sekarang",
		"UTF-8 and SHA-256 stay",
	}
	for _, text := range passes {
		if got, kind := SafePushText(text); got != text || kind != "" {
			t.Errorf("%q was replaced (%q)", text, kind)
		}
	}
}

func TestPushTextLetsWordSlugsThroughAndStillHidesKeys(t *testing.T) {
	slug32 := "2026-11-19-running-report-commit"
	if len(slug32) != 32 {
		t.Fatalf("fixture is %d characters, want 32", len(slug32))
	}
	passes := []string{
		"2026-11-19-running-copy-reports-its-commit",
		"Spec bagian 2 juga udah (SPC-0002): blog-platform/.acta/specs/2026-11-19-running-copy-reports-its-commit.md",
		"see " + slug32,
		// The part cap is 12, so a 12-letter part still passes.
		"2026-11-19-running-copy-abcdefghijkl",
	}
	for _, text := range passes {
		if got, kind := SafePushText(text); got != text || kind != "" {
			t.Errorf("%q: replaced as %q, want it kept", text, kind)
		}
	}
	hidden := []string{
		// A UUID and hex runs hold no g-z letter, so they are never a word slug.
		"id 550e8400-e29b-41d4-a716-4a6b5c4d3e2f",
		"sha " + strings.Repeat("a1b2c3d4", 5),
		// Capitals, an underscore, or a long part mean it is not a lower-case word slug.
		"token " + strings.Repeat("Ab3x", 10),
		"token running_copy_reports_its_commit_now",
		"2026-11-19-runningcopyreportsitscommit",
		// Only one part holds g-z, the rest is hex.
		"abcdef-012345-abcdef-012345-zzzz",
		// A double hyphen leaves an empty part.
		"2026-11-19--running-copy-reports-its-commit",
		// Dash-grouped secrets come in short random groups, so they hold fewer than two real words.
		"seed jbsw-y3dp-ehpk-3pxp-jbsw-y3dp-ehpk-3pxp",
		"license x7k2-p9q4-m3zr-t8wv-h5yn-b6cj-d2fg-s4lu",
		"code q9zk-x7mw-p2rt-v8ny-h4ls-k3jw-m6tp-z1qx",
		// Only one part is a real word of 5 or more letters.
		"2026-11-19-run-copy-reports-its-cmt-ab",
		// Each of these breaks one rule only: a 13-letter part, a capital, an underscore.
		"2026-11-19-copy-reports-commitsandmore-now",
		"2026-11-19-running-Copy-reports-its-commit",
		"2026-11-19-running-copy-reports_its-commit",
		// The part cap is 12: one more letter hides it.
		"2026-11-19-running-abcdefghijklm",
		// Parts with a digit are not real words, even when long.
		"2026-11-19-run7ning-repo7rts-ok-xy",
		// A slug without a leading date is never let through.
		"running-copy-reports-its-commit-now",
		"see 11-19-2026-running-copy-reports-its-commit",
		// The date must lead the run, not sit in its middle.
		"kzcxkrdp-nfqwgzlt-2026-11-19-hjqlvmwa",
		// Three long words, but only one part holds a letter from g to z.
		"2026-11-19-decade-facade-running",
		// Random all-letter groups often look like words, so only the date keeps them hidden.
		"seed mzxwqylb-nfqwgzlt-kzcxkrdp-hjqlvmwa",
		"key xkqzp-wmrtv-bnlhj-ycdfg-tsrqp-mnbvc",
		// A real key next to a slug is still caught.
		"2026-11-19-running-copy-reports-its-commit " + strings.Repeat("Zq9x", 10),
	}
	for _, text := range hidden {
		if got, kind := SafePushText(text); got != PushTextPlain || kind != "a key" {
			t.Errorf("%q: %q %q, want it replaced as a key", text, got, kind)
		}
	}
}
