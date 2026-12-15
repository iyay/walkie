package whatsapp

import (
	"context"
	"testing"

	"walkie/internal/wire"
)

func TestWhatsAppWordIsOnlyAWholeMessage(t *testing.T) {
	photo := func(context.Context) ([]byte, error) { return nil, nil }
	for _, tc := range []struct {
		name string
		m    wire.InMsg
		want string
	}{
		{"hold", wire.InMsg{Text: "hold"}, "hold"},
		{"slash hold", wire.InMsg{Text: "/hold"}, "hold"},
		{"mixed case", wire.InMsg{Text: "Hold"}, "hold"},
		{"upper send", wire.InMsg{Text: "SEND"}, "send"},
		{"slash mixed cancel", wire.InMsg{Text: "/Cancel"}, "cancel"},
		{"spaces around", wire.InMsg{Text: "  send \n"}, "send"},
		{"help", wire.InMsg{Text: "help"}, "help"},
		{"slash upper help", wire.InMsg{Text: "/HELP"}, "help"},
		{"exit", wire.InMsg{Text: "exit"}, "exit"},
		{"slash exit", wire.InMsg{Text: "/exit"}, "exit"},
		{"keluar is exit", wire.InMsg{Text: "Keluar"}, "exit"},
		{"slash keluar is not a word", wire.InMsg{Text: "/keluar"}, ""},
		{"longer text", wire.InMsg{Text: "hold on"}, ""},
		{"word inside text", wire.InMsg{Text: "please send"}, ""},
		{"two slashes", wire.InMsg{Text: "//send"}, ""},
		{"slash alone", wire.InMsg{Text: "/"}, ""},
		{"space after slash", wire.InMsg{Text: "/ send"}, ""},
		{"empty", wire.InMsg{Text: ""}, ""},
		{"forwarded", wire.InMsg{Text: "send", Forwarded: true}, ""},
		{"forwarded slash", wire.InMsg{Text: "/send", Forwarded: true}, ""},
		{"with a photo", wire.InMsg{Text: "send", Image: photo}, ""},
		{"with a voice note", wire.InMsg{Text: "hold", Voice: photo}, ""},
		{"with a file", wire.InMsg{Text: "hold", Attachment: &wire.Attachment{}}, ""},
		// A swipe-reply answers the message it quotes, so a bare word goes on to the agent.
		{"bare word in a swipe-reply", wire.InMsg{Text: "send", Quoted: "Q1"}, ""},
		{"bare help in a swipe-reply", wire.InMsg{Text: "help", Quoted: "Q1"}, ""},
		{"slash exit in a swipe-reply", wire.InMsg{Text: "/exit", Quoted: "Q1"}, ""},
		{"slash help in a swipe-reply", wire.InMsg{Text: "/help", Quoted: "Q1"}, ""},
		// The slash forms of the hold words work in a swipe-reply today, and keep doing so.
		{"slash send in a swipe-reply", wire.InMsg{Text: "/send", Quoted: "Q1"}, "send"},
		{"slash hold in a swipe-reply", wire.InMsg{Text: "/Hold", Quoted: "Q1"}, "hold"},
		{"new is not a word here", wire.InMsg{Text: "new"}, ""},
		{"slash new is not a word here", wire.InMsg{Text: "/NEW"}, ""},
		{"resume is not a word here", wire.InMsg{Text: "resume"}, ""},
		{"unicode look-alike", wire.InMsg{Text: "ѕend"}, ""},
	} {
		if got := Word(tc.m); got != tc.want {
			t.Errorf("%s (%q): %q, want %q", tc.name, tc.m.Text, got, tc.want)
		}
	}
}
