package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/voicenote"
)

// mediaFake is a machine with the tools a voice note needs, and nothing else.
type mediaFake struct {
	haveFFmpeg  bool
	helper      string
	helperErr   error
	ran         []string
	out         string
	runErr      error
	helperFails bool
}

func mediaTest(t *testing.T) (*cli, *mediaFake) {
	t.Helper()
	_, _, dir := newTestServer(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	fake := &mediaFake{haveFFmpeg: true, helper: "/app/helpers/walkie-transcribe"}
	old := platform.Media
	platform.Media = platform.MediaTools{
		LookPath: func(name string) (string, error) {
			if name == "ffmpeg" && fake.haveFFmpeg {
				return "/usr/bin/ffmpeg", nil
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			fake.ran = append(fake.ran, name+" "+strings.Join(args, " "))
			if name == "ffmpeg" {
				return nil, fake.runErr
			}
			if name == fake.helper {
				if fake.helperFails {
					return []byte(fake.out), errors.New("exit 1")
				}
				return []byte(fake.out), fake.runErr
			}
			// Any other program is a configured transcriber: it prints the text.
			return []byte(fake.out), fake.runErr
		},
		RunBoth: func(_ context.Context, name string, args ...string) ([]byte, error) {
			fake.ran = append(fake.ran, name+" "+strings.Join(args, " "))
			if fake.helperFails {
				return []byte(fake.out), errors.New("exit 1")
			}
			return []byte(fake.out), fake.runErr
		},
		Helper: func(name string) (string, error) {
			if fake.helperErr != nil {
				return "", fake.helperErr
			}
			return fake.helper, nil
		},
	}
	t.Cleanup(func() { platform.Media = old })
	voice := filepath.Join(dir, "media")
	if err := os.MkdirAll(voice, 0700); err != nil {
		t.Fatal(err)
	}
	return c, fake
}

func TestPlatformMediaHelpersTranscribeAVoiceNote(t *testing.T) {
	if !voicenote.NativeTranscriberAvailable() {
		t.Skip("the built-in transcriber only exists on macOS")
	}
	c, fake := mediaTest(t)
	voice := filepath.Join(c.Dir, "media", "note.opus")
	if err := os.WriteFile(voice, []byte("opus"), 0600); err != nil {
		t.Fatal(err)
	}
	fake.out = "kirim besok pagi\n"
	text, err := upkeep.TranscribeVoice(&c.Env, voice)
	if err != nil || text != "kirim besok pagi" {
		t.Fatalf("transcript %q, err %v", text, err)
	}
	// The conversion runs first, and the helper reads the wav: no swiftc, no build, no shell.
	ran := strings.Join(fake.ran, "\n")
	if !strings.Contains(ran, "ffmpeg") || !strings.Contains(ran, "walkie-transcribe") {
		t.Fatalf("ran %q", ran)
	}
	if strings.Contains(ran, "swiftc") {
		t.Fatalf("a helper must never be compiled on the user's machine: %q", ran)
	}
}

func TestPlatformMediaHelpersKeepTheAttachmentOnFailure(t *testing.T) {
	if !voicenote.NativeTranscriberAvailable() {
		t.Skip("the built-in transcriber only exists on macOS")
	}
	cases := []struct {
		name  string
		setup func(*mediaFake)
		want  string
	}{
		{"no ffmpeg", func(f *mediaFake) { f.haveFFmpeg = false }, "ffmpeg is missing"},
		{"missing helper", func(f *mediaFake) { f.helperErr = errors.New("walkie-transcribe is not packaged with this release") }, "not packaged"},
		{"conversion failed", func(f *mediaFake) { f.runErr = errors.New("bad input") }, "could not convert"},
		{"speech denied", func(f *mediaFake) {
			// The helper exits non-zero with the reason Speech gave.
			f.out = "Speech Recognition permission was denied"
			f.runErr = nil
			f.helperFails = true
		}, "permission was denied"},
		{"empty transcript", func(f *mediaFake) { f.out = "   \n"; f.helperFails = false }, "empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, fake := mediaTest(t)
			voice := filepath.Join(c.Dir, "media", "note.opus")
			if err := os.WriteFile(voice, []byte("opus"), 0600); err != nil {
				t.Fatal(err)
			}
			tc.setup(fake)
			text, err := upkeep.TranscribeVoice(&c.Env, voice)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: text %q err %v, want %q", tc.name, text, err, tc.want)
			}
			// The voice note is still there, so the agent can ask for a text version of it.
			if _, statErr := os.Stat(voice); statErr != nil {
				t.Fatalf("%s: the attachment was removed: %v", tc.name, statErr)
			}
			if upkeep.TranscriptFailure == "" {
				t.Fatal("the failure marker must exist")
			}
		})
	}
}

func TestPlatformMediaHelpersUseAConfiguredTranscriber(t *testing.T) {
	c, fake := mediaTest(t)
	voice := filepath.Join(c.Dir, "media", "note.opus")
	if err := os.WriteFile(voice, []byte("opus"), 0600); err != nil {
		t.Fatal(err)
	}
	// Only an explicit setting reaches another program, and it gets arguments, not a shell.
	if err := statedir.WriteFile(filepath.Join(c.Dir, "transcriber"), "my-transcriber --lang id\n"); err != nil {
		t.Fatal(err)
	}
	fake.out = "dari transcriber\n"
	text, err := upkeep.TranscribeVoice(&c.Env, voice)
	if err != nil || text != "dari transcriber" {
		t.Fatalf("transcript %q, err %v", text, err)
	}
	ran := strings.Join(fake.ran, "\n")
	if !strings.Contains(ran, "my-transcriber --lang id "+voice) {
		t.Fatalf("ran %q, want the configured transcriber with the voice path", ran)
	}
	// The built-in Mac path is not touched when the user named a transcriber.
	if strings.Contains(ran, "ffmpeg") {
		t.Fatalf("a configured transcriber must not convert first: %q", ran)
	}
}

func TestPlatformMediaHelpersAreLinuxClean(t *testing.T) {
	if runtime.GOOS == "darwin" {
		// On macOS the helper exists in the release; a machine without it says so.
		if voicenote.NativeTranscriberAvailable() != true {
			t.Fatal("macOS must use its built-in transcriber")
		}
		if platform.NativeHelperName() == "" {
			t.Fatal("macOS must name its packaged helper")
		}
		return
	}
	// Anywhere else: no Apple tooling, and the failure marker instead of a guess.
	if voicenote.NativeTranscriberAvailable() {
		t.Fatal("this system must not claim a native transcriber")
	}
	if platform.NativeHelperName() != "" {
		t.Fatalf("this system must name no helper, got %q", platform.NativeHelperName())
	}
	// With no transcriber configured, a voice note gets the one clear error here, even when
	// the tools would answer. The file stays, so the agent can ask for a text version of it.
	c, fake := mediaTest(t)
	voice := filepath.Join(c.Dir, "media", "note.opus")
	if err := os.WriteFile(voice, []byte("opus"), 0600); err != nil {
		t.Fatal(err)
	}
	fake.out = "kirim besok pagi\n"
	text, err := upkeep.TranscribeVoice(&c.Env, voice)
	if text != "" || !errors.Is(err, voicenote.ErrNoTranscriber) {
		t.Fatalf("text %q err %v, want %v", text, err, voicenote.ErrNoTranscriber)
	}
	if _, statErr := os.Stat(voice); statErr != nil {
		t.Fatalf("the voice note was removed: %v", statErr)
	}
}

// slowScript starts a child that keeps stdout open and then sleeps, like a stuck helper. It
// sleeps 9 s, far past the bound, so a missing WaitDelay fails by a clear margin.
func slowScript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stuck.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 9 &\nsleep 9\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTranscribeLimitAndPath(t *testing.T) {
	t.Run("a stuck program ends within the limit plus the grace", func(t *testing.T) {
		old := voicenote.TranscribeTimeout
		const grace = 200 * time.Millisecond
		voicenote.TranscribeTimeout = grace
		t.Cleanup(func() { voicenote.TranscribeTimeout = old })
		script := slowScript(t)
		tools := platform.MediaToolsWithin(grace)
		runners := map[string]func(context.Context, string, ...string) ([]byte, error){
			"run": tools.Run, "runBoth": tools.RunBoth,
		}
		for name, fn := range runners {
			ctx, cancel := context.WithTimeout(context.Background(), voicenote.TranscribeTimeout)
			start := time.Now()
			_, err := fn(ctx, script)
			cancel()
			if err == nil {
				t.Fatalf("%s: a killed program must report an error", name)
			}
			if took := time.Since(start); took > voicenote.TranscribeTimeout+grace+time.Second {
				t.Fatalf("%s took %v, past the limit and the grace", name, took)
			}
		}
	})

	t.Run("walkie transcribe refuses what VoiceText refuses", func(t *testing.T) {
		c, fake := mediaTest(t)
		media := filepath.Join(c.Dir, "media")
		write := func(p string) string {
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("opus"), 0600); err != nil {
				t.Fatal(err)
			}
			return p
		}
		good := write(filepath.Join(media, "good.opus"))
		outside := write(filepath.Join(c.Dir, "outside", "note.opus"))
		nested := write(filepath.Join(media, "sub", "note.opus"))
		text := write(filepath.Join(media, "note.txt"))
		link := filepath.Join(media, "link.opus")
		if err := os.Symlink(good, link); err != nil {
			t.Fatal(err)
		}
		dirPath := filepath.Join(media, "folder.opus")
		if err := os.Mkdir(dirPath, 0700); err != nil {
			t.Fatal(err)
		}
		// With a transcriber set, a reverted path check lets the fake run on any platform.
		if err := statedir.WriteFile(filepath.Join(c.Dir, "transcriber"), "my-transcriber\n"); err != nil {
			t.Fatal(err)
		}
		bad := map[string]string{
			"relative":      filepath.Join("media", "good.opus"),
			"dotdot":        media + "/sub/../good.opus",
			"outside media": outside,
			"subfolder":     nested,
			"link":          link,
			"folder":        dirPath,
			"missing":       filepath.Join(media, "none.opus"),
			"not opus":      text,
		}
		wantReason := map[string]string{
			"link":    "not a plain file",
			"folder":  "not a plain file",
			"missing": "gone",
		}
		for name, p := range bad {
			fake.ran = nil
			var out, errOut strings.Builder
			c.Out, c.Err = &out, &errOut
			code := upkeep.Transcribe(&c.Env, []string{p})
			if code != 1 || strings.TrimSpace(out.String()) != upkeep.TranscriptFailure {
				t.Errorf("%s: code %d, out %q, want 1 and the failure marker", name, code, out.String())
			}
			if errOut.String() == "" {
				t.Errorf("%s: no reason on stderr", name)
			}
			if want := wantReason[name]; want != "" && !strings.Contains(errOut.String(), want) {
				t.Errorf("%s: stderr %q, want it to say %q", name, errOut.String(), want)
			}
			if len(fake.ran) != 0 {
				t.Errorf("%s: ran %v, want no program", name, fake.ran)
			}
		}

		fake.out = "hello there\n"
		var out strings.Builder
		c.Out, c.Err = &out, &strings.Builder{}
		if code := upkeep.Transcribe(&c.Env, []string{good}); code != 0 || out.String() != "hello there\n" {
			t.Fatalf("valid note: code %d, out %q", code, out.String())
		}
	})
}
