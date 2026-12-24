package installer

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"walkie/internal/outbound"
	"walkie/internal/push"
	"walkie/internal/statedir"
)

// askNotifications asks how to send phone alerts. step is its number in the custom wizard;
// walkie alert asks it alone and passes 0, so no number shows.
func (w *Wizard) askNotifications(choices *Choices, step int) error {
	if step == 0 {
		fmt.Fprintln(w.Out)
		w.title("  Phone alerts")
	} else {
		w.stepTitle(step, "Phone alerts")
	}
	w.say("Walkie sends from your own WhatsApp account, so your phone")
	w.say("does not ring. ntfy is a free push app that does.")
	w.say("Reading and replying in WhatsApp works without it.")
	fmt.Fprintln(w.Out)
	w.NotificationResult, w.NotificationTopic = "", ""
	// A topic of "off" is what an earlier "later" left, so it counts as nothing saved.
	var alerts []option
	var unlisted []string
	if push.NtfyTopic(w.StateDir) != "" {
		alerts = append(alerts, option{"keep", "keep your saved alert settings"})
	} else {
		unlisted = append(unlisted, "keep")
	}
	alerts = append(alerts,
		option{"ntfy", "the free ntfy.sh service (recommended)"},
		option{"custom", "your own ntfy server"},
		option{"later", "set up later; saved settings stay"})
	a, ok, err := w.choose("Phone alerts", alerts, alerts[0].name, unlisted...)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("choose keep, ntfy, custom, or later for notifications")
	}
	choices.Notifications = a
	switch choices.Notifications {
	case "keep", "ntfy", "later":
		return nil
	case "custom":
		w.say("Your ntfy server's web address; the phone app must use the same one.")
		w.say("A saved token goes only to the server it was saved with. For another")
		w.say("server, set WALKIE_NTFY_TOKEN before this step.")
		server, err := w.ask(Indent+"Server URL:", "")
		if err != nil {
			return err
		}
		u, err := url.Parse(server)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("custom ntfy server must be an http(s) URL without credentials or query")
		}
		choices.NotifyServer = strings.TrimRight(server, "/")
	}
	return nil
}

func (w *Wizard) prepareNotifications(choices Choices) error {
	if err := os.MkdirAll(w.StateDir, 0700); err != nil {
		return err
	}
	path := filepath.Join(w.StateDir, "topic")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	topic := strings.TrimSpace(string(data))
	w.NotificationTopic = push.NtfyTopic(w.StateDir)
	w.NotificationResult = "deferred; existing settings kept"
	if choices.Notifications == "ntfy" || choices.Notifications == "custom" {
		if w.NotificationTopic == "" {
			w.NotificationTopic = RandomTopic()
		}
		w.NotificationResult = "subscription and test pending"
	}
	if choices.Notifications == "ntfy" {
		return outbound.SaveNtfyConfig(w.StateDir, "", "", w.NotificationTopic)
	}
	// Pairing setup creates an active topic only when this file is empty.
	if topic == "" {
		return statedir.WriteFile(path, "off\n")
	}
	return nil
}

// alertWarn shows a failed alerts test in red and keeps it as an Installing row, so it is
// still on screen after the steps fold away.
func (w *Wizard) alertWarn() {
	text := "Phone alerts: " + w.NotificationResult
	if !slices.Contains(w.notes, text) {
		w.notes = append(w.notes, text)
	}
	w.installLine(w.style(SgrRed, Indent+"▲ "+text))
}

func (w *Wizard) TestNotifications(choices Choices) {
	if choices.Notifications == "later" || w.NotificationTopic == "" || strings.HasPrefix(w.NotificationResult, "configuration failed") {
		return
	}
	server := push.NtfyURL(w.StateDir)
	if choices.Notifications == "custom" {
		server = choices.NotifyServer
	}
	sent := w.sendTopic(server)
	// Whatever the answers, the steps below are done with once this returns.
	defer w.foldInstalling()
	fmt.Fprintln(w.Out)
	w.say("Phone alerts:")
	w.step(1, "Install the ntfy app: App Store (iPhone) or Play Store (Android).")
	w.step(2, w.addTopicStep(server, sent))
	fmt.Fprintln(w.Out)
	// The topic is what the user types into the ntfy app, so it gets the accent color on its
	// own line, where no other word can be colored by mistake.
	fmt.Fprintln(w.Out, Indent+"       "+w.style(SgrAccent, w.NotificationTopic))
	fmt.Fprintln(w.Out)
	a, err := w.ask(Indent+"Subscribed? Send one test push? [y/N]", "n")
	if err != nil || strings.ToLower(a) != "y" {
		if choices.Notifications == "custom" {
			w.NotificationResult = "custom configuration pending; previous settings kept"
		}
		w.installLine(w.style(sgrDim, Indent+"Phone alerts: "+w.NotificationResult))
		return
	}
	token := push.NtfyToken(w.StateDir, server)
	code, err := outbound.ProbeNtfy(server, w.NotificationTopic, token)
	if err != nil || code != http.StatusOK {
		w.NotificationResult = "test submission failed; phone receipt not confirmed"
		w.alertWarn()
		return
	}
	if choices.Notifications == "custom" {
		if err := outbound.SaveNtfyConfig(w.StateDir, server, token, w.NotificationTopic); err != nil {
			w.NotificationResult = "test submitted but configuration could not be saved"
			w.alertWarn()
			return
		}
	}
	w.NotificationResult = "test submitted; receipt unconfirmed"
	if a, err := w.ask(Indent+"Did the test arrive on your phone? [y/N]", "n"); err == nil && strings.ToLower(a) == "y" {
		w.NotificationResult = "phone receipt confirmed"
	}
	w.installLine(w.style(sgrDim, Indent+"Phone alerts: "+w.NotificationResult))
}

// sendTopic sends the topic to the account's own chat, so it can be copied on the phone, and
// says whether both messages went. It goes there in both layouts, since By project has no
// community at this point. Only a WhatsApp link made in this run counts. A failed send is
// quiet, because the typed topic in the steps is enough.
func (w *Wizard) sendTopic(server string) bool {
	// A link whose community could not be made still has a working own chat.
	if !w.Pairing.Linked && !w.Pairing.LinkedOnly {
		return false
	}
	lead := "Phone alerts: install the ntfy app, "
	if ownServer(server) {
		lead += "add the server " + server + ", "
	}
	return w.SendNote(lead+"tap +, and paste the topic below.") && w.SendNote(w.NotificationTopic)
}

// ownServer says whether the phone app has to be told the server, because it is not the
// ntfy.sh service the app starts with.
func ownServer(server string) bool { return strings.TrimRight(server, "/") != push.NtfyDefault }

// addTopicStep is step 2: what to do in the ntfy app. The WhatsApp words are there only when
// the topic really went to the own chat.
func (w *Wizard) addTopicStep(server string, sent bool) string {
	text := "In the app, "
	if ownServer(server) {
		text += "add the server " + server + ", "
	}
	if sent {
		return text + "tap + and paste the topic we just sent to your own chat in WhatsApp, or type it:"
	}
	return text + "tap + and enter this topic:"
}

// step prints a numbered step. A line that wraps lines up under the text, not the number.
func (w *Wizard) step(n int, text string) {
	number := fmt.Sprintf("%d. ", n)
	pad := strings.Repeat(" ", len(number))
	for i, line := range wrapWords(text, LineWidth-len(Indent)-2-len(number)) {
		if i == 0 {
			line = number + line
		} else {
			line = pad + line
		}
		w.say("  " + line)
	}
}
