package outbound

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func Onboarding(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(c.Err, "usage: walkie onboarding <n>")
		return 2
	}
	if _, err := OnboardingSession(args[0]); err != nil {
		fmt.Fprintln(c.Err, err)
		return 2
	}
	if err := c.Ensure(ctx); err != nil {
		fmt.Fprintln(c.Err, err)
		return 1
	}
	resp, why := c.AskText(wire.Request{Cmd: "onboarding", To: args[0]})
	if !resp.OK {
		fmt.Fprintln(c.Err, why)
		return 1
	}
	fmt.Fprintln(c.Out, resp.Parts["context"])
	return 0
}

func OnboardingSession(text string) (int, error) {
	if !statedir.SessionNumber.MatchString(text) {
		return 0, fmt.Errorf("invalid session number")
	}
	return strconv.Atoi(text)
}

func OnboardingInfo(dir, account, text string) daemonapi.Response {
	n, err := OnboardingSession(text)
	if err != nil {
		return daemonapi.Fail(err.Error())
	}
	d := statedir.SessionDir(dir, n)
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	if group == "" {
		return daemonapi.Fail("session has no group")
	}
	st, err := delivery.ReadOnboarding(delivery.OnboardingPath(dir, account))
	if err != nil {
		return daemonapi.Fail("cannot read onboarding state")
	}
	candidates := map[string]string{}
	spent := len(st.Bindings) >= 3
	for _, b := range st.Bindings {
		if b == group {
			spent = true
		}
	}
	caps := OnboardingCaps(dir, account, n, "voice")
	if !spent {
		if len(st.Bindings) == 0 {
			candidates["quick-start"] = delivery.OnboardingCatalog["quick-start"]
		} else {
			for id, text := range delivery.OnboardingCatalog {
				if !st.Seen[id] && delivery.OnboardingEligible(id, caps) {
					candidates[id] = text
				}
			}
		}
	}
	out, _ := json.Marshal(struct {
		Candidates  map[string]string `json:"candidates"`
		Instruction string            `json:"instruction"`
	}{candidates, "Choose only a relevant feature not already demonstrated. Translate into the conversation language; use English if unknown. Attach --tip ID --tip-language TAG --tip-text TEXT to the first answer. Never send the tip into the session group or retry it."})
	return daemonapi.Response{OK: true, Parts: map[string]string{"context": string(out)}}
}
