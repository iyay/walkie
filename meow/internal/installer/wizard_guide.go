package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/platform"
	"walkie/internal/push"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wiring"
)

// PrintGuide ends the install with what the user must still do, numbered, in the order they
// will do it. What the review showed and what went fine is not repeated here.
func (w *Wizard) PrintGuide(choices Choices, integrated bool, installErr error) {
	if !choices.Custom {
		fmt.Fprintln(w.Out)
		w.title("  Next steps")
		w.numbered(w.shortSteps(choices, integrated, installErr))
		// The short wizard asks nothing about alerts, so it says how to turn them on. It stands
		// apart from the numbered steps, so the cut to three steps never drops it.
		if installErr == nil && push.NtfyTopic(w.StateDir) == "" {
			fmt.Fprintln(w.Out)
			for _, line := range wrapWords(AlertsOffLine, LineWidth-len(Indent)) {
				w.say(line)
			}
		}
		return
	}
	var steps []string
	if installErr != nil {
		steps = append(steps, "Fix the error above, then run walkie install again.")
	}
	// Hook files on disk with settings walkie did not write need the snippet merged, even
	// when a later step failed.
	mergeStep := integrated && len(wiring.MissingWiring(w.Home, choices.Harnesses)) != 0
	if installErr != nil && mergeStep {
		steps = append(steps, "Merge the hook settings shown below into each file.")
	}
	codex, opencode := false, false
	var starts []string
	for _, h := range choices.Harnesses {
		switch h {
		case "Claude Code":
			starts = append(starts, startRow("Claude Code", "/walkie start"))
		case "Codex":
			codex = true
			starts = append(starts, startRow("Codex", "$walkie start"))
		case "omp", "pi":
			starts = append(starts, startRow(h, "/skill:walkie start"))
		case "OpenCode":
			opencode = true
			starts = append(starts, startRow("OpenCode", "/walkie"))
		}
	}
	if installErr == nil {
		steps = append(steps, w.pairingSteps(choices)...)
		if !integrated || !w.integrationsPresent(choices.Harnesses) {
			steps = append(steps, "Run walkie install again to finish the agent integrations.")
		}
		if mergeStep {
			steps = append(steps, "Merge the hook settings shown below into each file.")
		}
	}
	// Codex's default sandbox blocks walkie send and codex queue, so walkie would look broken.
	// It shows even after an error, since a retry starts Codex the same way.
	if codex {
		steps = append(steps, "Codex: start it as codex --yolo, open /hooks and trust the walkie hook.")
	}
	if installErr == nil {
		steps = append(steps, w.alertSteps(choices)...)
		steps = append(steps, w.voiceSteps()...)
		if w.lidFailed {
			steps = append(steps, "Keep agents running with the lid closed: walkie sleep lid on.")
		}
		if len(starts) != 0 {
			steps = append(steps, "Start a session from your agent:\n"+strings.Join(starts, "\n"))
		}
		steps = append(steps,
			"Send one task in the group it makes, like: what can you do here?",
			"Pause, resume or end a session: walkie stop, resume or close <n>.",
			"See every command and setting: walkie help. Run walkie install again to change several at once.")
		if opencode {
			steps = append(steps, "OpenCode: walkie_exit ends WhatsApp, then press Ctrl+C.")
		}
		// Resume and /new from the phone need a multiplexer, so none found means asking for one.
		if _, hasMultiplexer := w.terminalsFound(); !hasMultiplexer {
			steps = append(steps, installMultiplexerStep)
		}
		// Pointing at /feedback is only fair when it can be sent, so a build without a
		// feedback setup leaves the item out.
		if _, err := report.NewFeedbackStore(w.StateDir).Config(); err == nil {
			steps = append(steps, "Tell us how it goes: send /feedback <your thoughts> in a Walkie group.")
		}
	}
	fmt.Fprintln(w.Out)
	w.title("  Next steps")
	w.numbered(steps)
}

// startRow is one agent and the command that starts walkie in it. The commands line up in a
// column, so each agent reads on its own line.
func startRow(agent, command string) string {
	return fmt.Sprintf("  %-13s %s", agent, command)
}

// AlertsOffLine ends a short install that left phone alerts off.
const AlertsOffLine = "Phone alerts are off. walkie sends them through ntfy, a free third-party push service. Turn them on: walkie alert"

// LinkStep is the next step for a number that is not linked yet.
const LinkStep = "Link WhatsApp later: walkie link."

// pairingSteps is what is left to link WhatsApp, from what the pairing step came to. Later and
// reuse keep a saved link, so they ask the daemon; that is only a status request, never a
// start, and no answer means the link cannot be confirmed here.
func (w *Wizard) pairingSteps(choices Choices) []string {
	switch {
	case choices.Pairing == "later" || choices.Pairing == "reuse":
		status, err := w.Status()
		switch {
		case err != nil && !statedir.FileExists(filepath.Join(w.StateDir, "self")):
			return []string{LinkStep}
		case err != nil:
			return []string{"Check the link: walkie status. If it is not linked, run walkie link <phone>."}
		case !status.OK || status.Status != "linked":
			return []string{LinkStep}
		}
		return nil
	case w.Pairing.Linked:
		return nil
	case w.Pairing.LinkedOnly:
		return []string{"Make the community: walkie link " + choices.Phone + "."}
	case w.Pairing.MeowOff:
		return []string{offStep(w.Pairing.Off, choices.Phone)}
	case w.Pairing.Code != "":
		return []string{fmt.Sprintf("Link WhatsApp: on your phone open WhatsApp > Linked devices > Link with phone number and enter %s. Then run walkie link %s to make the community.", w.Pairing.Code, choices.Phone)}
	case w.Pairing.LogPath == "":
		// The wait was skipped or its code expired, so the shown code no longer works.
		return []string{"Link WhatsApp: walkie link " + choices.Phone + "."}
	}
	return []string{fmt.Sprintf("Link WhatsApp: the code also goes to your ntfy topic and to %s. Then run walkie link %s.", w.homePath(w.Pairing.LogPath), choices.Phone)}
}

// offStep is the next step while the off mark keeps the daemon down. The user's own off keeps
// the step it always had. A mark the daemon wrote gives its own line. walkie link comes after
// it only once no ban holds, since until then walkie daemon on refuses and link starts nothing.
func offStep(off platform.OffState, phone string) string {
	now := time.Now()
	switch {
	case off.Reason == "":
		return "Turn the daemon on with walkie daemon on, then run walkie link " + phone + "."
	case off.BanHolds(now):
		return off.Line(now) + "."
	}
	return off.Line(now) + ". Then run walkie link " + phone + "."
}

// voiceSteps is what the user can do so voice notes work here: install ffmpeg, or allow
// Speech Recognition. A platform without the helper has nothing to do, so it adds no step.
func (w *Wizard) voiceSteps() []string {
	value := strings.TrimPrefix(w.voiceLine(true), "voice notes: ")
	if strings.Contains(value, "need ffmpeg") || strings.Contains(value, "Speech Recognition is off") {
		return []string{"Voice notes: " + value}
	}
	return nil
}

// alertSteps is what is left for phone alerts: subscribing, or finishing a custom server.
func (w *Wizard) alertSteps(choices Choices) []string {
	switch {
	case choices.Notifications == "custom" && strings.Contains(w.NotificationResult, "pending"):
		return []string{"Phone alerts: run walkie install again to finish the custom server."}
	case (choices.Notifications == "ntfy" || choices.Notifications == "custom") && w.NotificationTopic != "" && w.NotificationResult != "phone receipt confirmed":
		return []string{"Phone alerts: install the ntfy app and subscribe to " + w.NotificationTopic + "."}
	}
	return nil
}

// integrationsPresent says whether every skill and hook file for the chosen harnesses is on
// disk and recorded, so a guide never calls an install complete that left one out.
func (w *Wizard) integrationsPresent(harnesses []string) bool {
	targets, err := wiring.IntegrationTargets(w.Home, harnesses)
	if err != nil || len(targets) == 0 {
		return false
	}
	manifest, err := wiring.ReadIntegrationManifest(w.Home)
	if err != nil {
		return false
	}
	for path, target := range targets {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		entry, known := manifest.Files[path]
		if !known {
			return false
		}
		for _, owner := range target.Harnesses {
			if !slices.Contains(entry.Harnesses, owner) {
				return false
			}
		}
	}
	return true
}
