package installer

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// PairingCodeLife is how long a pairing code works. The daemon stops after 150 seconds
// without a link, so a new one can make a fresh code.
const PairingCodeLife = 150 * time.Second

// linkSteps are the taps that lead to the code field on the phone, one action each, so they
// can be followed while holding the phone.
var linkSteps = []string{
	"1. Open WhatsApp on your phone.",
	"2. iPhone: Settings > Linked devices.",
	"   Android: ⋮ menu > Linked devices.",
	"3. Tap Link a device.",
	"4. Tap Link with phone number instead.",
	"5. Enter this code:",
}

// linkEnd is how the wait for the link ended.
type linkEnd int

const (
	linkSkipped linkEnd = iota
	linkLinked
	linkExpired
)

// inputLine is one line the user typed, or the end of input.
type inputLine struct {
	text string
	ok   bool
}

// linkRow is the Installing row for what the wait came to. Nothing here fails the install:
// the app is in place either way.
func (w *Wizard) linkRow(res PairResult, err error) {
	switch {
	case res.LinkedOnly:
		w.result("WhatsApp", "linked", err)
	case err != nil:
		w.result("WhatsApp", "no new pairing code", err)
	case res.Linked:
		w.result("WhatsApp", linkedRow(res), nil)
	case res.LogPath != "":
		w.result("WhatsApp", "no pairing code yet", nil)
	default:
		w.result("WhatsApp", "not linked yet", nil)
	}
}

// linkedRow is the WhatsApp row for a linked account: the community it made, or linked alone
// in By project, where it made none.
func linkedRow(res PairResult) string {
	if res.NoCommunity {
		return "linked"
	}
	return "linked · community " + CommunityName
}

// readLine starts the one background read the wait keeps open. Each way out of the wait
// takes its line, so no read is left to swallow the answer to the next question.
func (w *Wizard) readLine(lines chan inputLine) {
	go func() {
		ok := w.In.Scan()
		lines <- inputLine{text: w.In.Text(), ok: ok}
	}()
}

// waitForLink shows the code and waits while the user types it on the phone. Every way out
// reads exactly one line, so no answer meant for the next question is used up here. It
// returns what the pairing came to: linked (with or without the community) or not yet.
func (w *Wizard) waitForLink(ctx context.Context, phone string, res PairResult) (PairResult, error) {
	lines := make(chan inputLine, 1)
	w.readLine(lines)
	fmt.Fprintln(w.Out)
	w.say("Link WhatsApp now:")
	for _, step := range linkSteps {
		w.say("  " + step)
	}
	for {
		w.showCode(res.Code)
		end, line, linked := w.watchLink(lines)
		switch {
		case linked:
			w.say("Linked. Press Enter to go on.")
			if line == nil {
				<-lines
			}
			// By project makes a community per repository at its first start, so none here.
			if w.Layout() == LayoutByProject {
				return PairResult{Linked: true, NoCommunity: true}, nil
			}
			if err := w.MakeCommunity(ctx); err != nil {
				return PairResult{LinkedOnly: true}, err
			}
			return PairResult{Linked: true}, nil
		case end == linkSkipped:
			// The code no longer counts, so the next steps name walkie link instead.
			return PairResult{}, nil
		}
		// The code expired. The open read takes the answer to this question.
		w.say("The code expired.")
		fmt.Fprintln(w.Out)
		w.prompt(Indent + "Get a new code? [Y/n]")
		answer := <-lines
		if !answer.ok || strings.HasPrefix(strings.ToLower(strings.TrimSpace(answer.text)), "n") {
			return PairResult{}, nil
		}
		next, err := w.NewCode(ctx, phone, res.Code)
		if err != nil || next.Code == "" {
			return next, err
		}
		res = next
		w.readLine(lines)
	}
}

// watchLink checks the link about once a second until it is there, a line arrives, or the
// code expires. line is the line it took, nil when none came yet.
func (w *Wizard) watchLink(lines chan inputLine) (end linkEnd, line *inputLine, linked bool) {
	expire := time.NewTimer(w.CodeLife())
	defer expire.Stop()
	tick := time.NewTicker(w.LinkTick)
	defer tick.Stop()
	for {
		select {
		case l := <-lines:
			// Whatever the wizard saw by now decides: before the link, a line or the end of
			// input is a skip.
			if w.LinkedCheck() {
				return linkLinked, &l, true
			}
			return linkSkipped, &l, false
		case <-tick.C:
			if w.LinkedCheck() {
				return linkLinked, nil, true
			}
		case <-expire.C:
			// A link that landed after the last check must not be asked for a new code.
			if w.LinkedCheck() {
				return linkLinked, nil, true
			}
			return linkExpired, nil, false
		}
	}
}

// showCode prints the code on its own line in the accent color, so it is easy to read from
// the screen while typing it on the phone.
func (w *Wizard) showCode(code string) {
	fmt.Fprintln(w.Out)
	fmt.Fprintln(w.Out, Indent+"       "+w.style(SgrAccent, code))
	fmt.Fprintln(w.Out)
	w.say("Waiting for the link… (code valid about 2 minutes; Enter to skip)")
}

// NextCode is the code to show after one expired. A login service may have restarted the
// daemon, which then wrote a newer code; that one is shown without starting anything.
// Otherwise fetch asks for a fresh one.
func NextCode(logPath, shown string, fetch func() (PairResult, error)) (PairResult, error) {
	offset := int64(0)
	if size := FileSize(logPath); size > 64<<10 {
		offset = size - 64<<10
	}
	if code := PairingCode(logPath, offset); code != "" && code != shown {
		return PairResult{Code: code, LogPath: logPath}, nil
	}
	return fetch()
}
