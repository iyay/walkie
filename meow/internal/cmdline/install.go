package cmdline

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/installer"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/voicenote"
	"walkie/internal/wire"
	"walkie/internal/wiring"
)

// NewWizard is the real one.
func NewWizard(c *CLI) *installer.Wizard {
	// The closures below need the wizard itself, so it is declared before it is filled.
	var w *installer.Wizard
	w = &installer.Wizard{
		Home:              installer.HomeDir(),
		StateDir:          c.Dir,
		In:                bufio.NewScanner(c.In),
		Out:               c.Out,
		Color:             installer.WantColor(c.Out, os.Getenv("NO_COLOR")),
		Screen:            IsScreen(c.Out, os.Getenv("TERM")),
		InstallPackage:    InstallBundle,
		ApplyIntegrations: wiring.InstallIntegrations,
		ApplySleep: func(enable bool) error {
			if !enable {
				return nil
			}
			return upkeep.SetSleepPreference(&clienv.Env{Dir: w.StateDir}, true)
		},
		LidSupported: func() bool { return platform.LidSupported },
		VoiceNative:  voicenote.NativeTranscriberAvailable,
		VoiceFFmpeg: func() bool {
			_, err := platform.Media.LookPath("ffmpeg")
			return err == nil
		},
		SpeechAuth: func(arg string) (string, error) {
			helper, err := platform.Media.Helper(platform.NativeHelperName())
			if err != nil {
				return "", err
			}
			ctx, cancel := context.WithTimeout(context.Background(), speechTimeout)
			defer cancel()
			out, err := platform.Media.Run(ctx, helper, arg)
			return strings.TrimSpace(string(out)), err
		},
		LoginActive: func() bool {
			path, err := upkeep.LoginFile(upkeep.LoginPlanFor())
			return err == nil && statedir.FileExists(path)
		},
		StartPairing: func(ctx context.Context, choice, phone string) (installer.PairResult, error) {
			if choice == "later" || choice == "reuse" {
				// Reuse is the pairing that is already there: nothing runs.
				return installer.PairResult{}, nil
			}
			// The one pairing path, the same one walkie setup takes: save the account, start
			// the daemon and wait for the code. The user said yes to the risk in step 2.
			return installer.Pair(&c.Env, ctx, phone, nil)
		},
		HasTmux: func() bool {
			_, err := exec.LookPath("tmux")
			return err == nil
		},
		TmuxInstall: func() []string { return installer.TmuxInstallCommand(runtime.GOOS, exec.LookPath) },
		HasProgram: func(name string) bool {
			_, err := platform.LookProgram(name)
			return err == nil
		},
		RunPackage: func(argv []string) error {
			// The package manager may ask for a password, so it gets the user's terminal.
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, w.Out, os.Stderr
			return cmd.Run()
		},
		FetchRelease: func(ctx context.Context) (string, string, error) {
			client := releases.NewClient()
			version, err := client.LatestRelease(ctx)
			if err != nil {
				return "", "", err
			}
			info, err := client.VerifyRelease(ctx, version, releases.CurrentTarget())
			if err != nil {
				return "", "", err
			}
			staging := filepath.Join(w.Home, ".local", "share", "walkie", "staging")
			archive, err := client.Download(ctx, info, staging)
			return archive, info.Version, err
		},
		// Each seam builds its cli when called, so it reads the state folder the wizard
		// holds then, not the one it held here.
		Status: func() (daemonapi.Response, error) {
			return (&CLI{Env: clienv.Env{Dir: w.StateDir}}).Ask(wire.Request{Cmd: "status"})
		},
		LidPreference:   func() bool { return upkeep.LidPreference(&clienv.Env{Dir: w.StateDir}) },
		SleepPreference: func() bool { return upkeep.SleepPreference(&clienv.Env{Dir: w.StateDir}) },
		LidOn:           func() error { return upkeep.LidOn(&clienv.Env{Dir: w.StateDir}) },
		// The link wait only needs the layout, so any error text of reading it is dropped.
		Layout: func() string { return installer.Layout(&clienv.Env{Dir: w.StateDir, Err: io.Discard}) },
	}
	linkSeams(w, c)
	return w
}

// linkSeams wires the wait to the daemon: the link check and the community go through the
// daemon socket, and a new code reuses walkie setup's own pairing step.
func linkSeams(w *installer.Wizard, c *CLI) {
	w.LinkedCheck = func() bool { return installer.Linked(&c.Env) }
	w.MakeCommunity = func(context.Context) error {
		if made, why := c.AskText(wire.Request{Cmd: "mkcommunity", Name: installer.CommunityName}); !made.OK {
			return errors.New(why)
		}
		return nil
	}
	w.NewCode = func(ctx context.Context, phone, shown string) (installer.PairResult, error) {
		return installer.NextCode(filepath.Join(c.Dir, "meow-notify.log"), shown, func() (installer.PairResult, error) {
			return installer.Pair(&c.Env, ctx, phone, nil)
		})
	}
	// The daemon picks the account's own chat itself: the request names no chat, so it can
	// reach no other one.
	w.SendNote = func(text string) bool {
		resp, why := c.AskText(wire.Request{Cmd: "note-self", Text: text})
		return resp.OK && why == ""
	}
	w.CodeLife = func() time.Duration { return installer.PairingCodeLife }
	w.LinkTick = time.Second
}

// InstallBundle checks a local bundle, places it as a version, and points the entry at it.
// A non-empty version must match what the bundle's manifest says.
func InstallBundle(bundle, home, version string) error {
	// A bad record is checked first, so nothing is placed that the record cannot account for.
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		return err
	}
	placed, err := upkeep.PlaceVersion(bundle, home, version)
	if err != nil {
		return err
	}
	if err := upkeep.ActivateVersion(home, placed, state.Current); err != nil {
		return err
	}
	// Installing the version already current keeps the real previous one for a rollback.
	next := state
	if state.Current != placed {
		next.Previous = state.Current
		next.Current = placed
	}
	if err := releases.WriteUpdateState(home, next); err != nil {
		// The new binary is in place but the record is not, so put the old one back.
		return upkeep.UndoSwitch(home, state.Current, placed, err)
	}
	return nil
}

// speechTimeout is how long install waits for the user to answer the macOS prompt.
const speechTimeout = 2 * time.Minute

// installUsage is what a wrong install flag prints.
const installUsage = "usage: walkie install [--custom] [--bundle <archive>]\n"

// install runs the installer command.
func (c *CLI) install(ctx context.Context, args []string) int {
	choices := installer.Choices{}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--custom":
			choices.Custom = true
		case "--bundle":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, installUsage)
				return 2
			}
			i++
			choices.Bundle = args[i]
		default:
			fmt.Fprint(c.Err, installUsage)
			return 2
		}
	}
	w := NewWizard(c)
	_, err := w.Run(ctx, choices)
	color := installer.WantColor(c.Err, os.Getenv("NO_COLOR"))
	if errors.Is(err, io.EOF) {
		fmt.Fprintln(c.Err, ErrorLine(color, "install cancelled: the input ended before the review, nothing was changed"))
		return 1
	}
	if err != nil {
		fmt.Fprintln(c.Err, ErrorLine(color, fmt.Sprintf("walkie install: %v", err)))
		return 1
	}
	return 0
}
