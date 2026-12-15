package harnessrt

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

type CodexStatusTarget struct {
	Dir     string
	N       int
	Binding CodexBinding
	Owner   ownership.Record
	Pane    terminals.PaneRecord
	Folder  clienv.FolderID
	Group   string
}

func CodexStatusTargetFor(c *clienv.Env, ctx context.Context, n int, run terminals.TermRun) (CodexStatusTarget, error) {
	d := c.SessionDir(n)
	binding, ok := CodexBindingFor(c, n)
	if !ok || strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Codex" {
		return CodexStatusTarget{}, errors.New("cannot prove the Codex binding")
	}
	if _, native, err := SavedNativeApp(d); err != nil || native {
		return CodexStatusTarget{}, errors.New("same-tab reset requires an owned Codex CLI pane")
	}
	owner, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return CodexStatusTarget{}, errors.New("Codex has no process identity")
	}
	pane, ok := terminals.PaneOwned(ctx, run, d)
	if !ok || !terminals.PaneReadable(pane) {
		return CodexStatusTarget{}, errors.New("cannot prove a readable owned Codex pane")
	}
	folder, ok := clienv.FolderIdentity(d)
	if !ok {
		return CodexStatusTarget{}, errors.New("cannot prove the session folder")
	}
	t := CodexStatusTarget{Dir: c.Dir, N: n, Binding: binding, Owner: owner, Pane: pane, Folder: folder, Group: strings.TrimSpace(statedir.SessionFile(d, "group"))}
	return t, t.owned(ctx, run)
}

func (t CodexStatusTarget) owned(ctx context.Context, run terminals.TermRun) error {
	c := &clienv.Env{Dir: t.Dir}
	d := c.SessionDir(t.N)
	folder, ok := clienv.FolderIdentity(d)
	owner, hasOwner := ownership.SessionHarnessPID(d)
	pane, hasPane := terminals.SessionPane(d)
	binding, hasBinding := CodexBindingFor(c, t.N)
	if !ok || folder != t.Folder || !hasOwner || owner != t.Owner || !hasPane || pane != t.Pane || !hasBinding || binding != t.Binding || strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Codex" || strings.TrimSpace(statedir.SessionFile(d, "group")) != t.Group {
		return errors.New("Codex session ownership or binding changed")
	}
	return (CodexExitTarget{Owner: t.Owner, Pane: t.Pane}).Owned(ctx, run)
}

var codexStatusID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
var codexStatusIDPart = regexp.MustCompile(`^[0-9a-fA-F-]+$`)

func parseCodexStatus(vt string) (string, error) {
	lines := terminals.ScreenTailLines(vt)
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l.Full) == "/status" {
			start = i
		}
	}
	if start < 0 {
		return "", errors.New("no native status response")
	}
	header, model, dir, permissions, tokens, limits := false, false, false, false, false, false
	id := ""
	count := 0
	for i := start + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i].Full)
		switch {
		case strings.HasPrefix(line, ">_ OpenAI Codex (v"):
			header = true
		case strings.HasPrefix(line, "Model:"):
			model = true
		case strings.HasPrefix(line, "Directory:"):
			dir = true
		case strings.HasPrefix(line, "Permissions:"):
			permissions = true
		case strings.HasPrefix(line, "Token usage:"):
			tokens = true
		case strings.HasPrefix(line, "Limits:"):
			limits = true
		case strings.HasPrefix(line, "Session:"):
			count++
			id = strings.TrimSpace(strings.TrimPrefix(line, "Session:"))
			for len(id) < 36 && i+1 < len(lines) {
				part := strings.TrimSpace(lines[i+1].Full)
				if !codexStatusIDPart.MatchString(part) {
					break
				}
				id += part
				i++
			}
		}
	}
	if !header || !model || !dir || !permissions || !tokens || !limits || count != 1 || !codexStatusID.MatchString(id) {
		return "", errors.New("incomplete or ambiguous native status response")
	}
	return id, nil
}

// Footer redraws do not make an old response fresh. Keep the command markers too,
// so a second identical native response can still be proved when both are visible.
func codexStatusFrame(vt string) string {
	lines := terminals.ScreenTailLines(vt)
	start, count := -1, 0
	for i, l := range lines {
		if strings.TrimSpace(l.Full) == "/status" {
			start = i
			count++
		}
	}
	if start < 0 {
		return ""
	}
	var body strings.Builder
	fmt.Fprintf(&body, "%d\n", count)
	for _, l := range lines[start:] {
		if strings.HasPrefix(l.Full, "›") {
			break
		}
		body.WriteString(strings.TrimSpace(l.Full))
		body.WriteByte('\n')
	}
	return body.String()
}

func (t CodexStatusTarget) Query(ctx context.Context, run terminals.TermRun) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, clienv.NewSessionWait)
	defer cancel()
	if err := t.owned(ctx, run); err != nil {
		return "", err
	}
	before, err := terminals.PaneCapture(ctx, run, t.Pane)
	if err != nil {
		return "", err
	}
	if !CodexStatusIdle(before) {
		return "", errors.New("Codex is not at an empty idle prompt")
	}
	guarded := func(ctx context.Context, argv []string, dir string) (string, error) {
		if err := t.owned(ctx, run); err != nil {
			return "", err
		}
		return run(ctx, argv, dir)
	}
	if err := terminals.TypeInto(ctx, guarded, t.Pane, "/status"); err != nil {
		return "", err
	}
	for {
		if err := t.owned(ctx, run); err != nil {
			return "", err
		}
		vt, err := terminals.PaneCapture(ctx, run, t.Pane)
		if err != nil {
			return "", err
		}
		if vt != before && codexStatusFrame(vt) != codexStatusFrame(before) && CodexStatusIdle(vt) {
			id, err := parseCodexStatus(vt)
			if err != nil {
				return "", err
			}
			if err := t.owned(ctx, run); err != nil {
				return "", err
			}
			return id, nil
		}
		timer := time.NewTimer(clienv.NewSessionPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", fmt.Errorf("fresh Codex status was not confirmed: %w", ctx.Err())
		case <-timer.C:
		}
	}
}
