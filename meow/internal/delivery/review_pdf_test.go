package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeBrowser stands in for Chromium. It records the arguments and the page it was given,
// then does what the case asks: write a PDF, write an empty one, fail, or hang.
type fakeBrowser struct {
	mode string // "ok", "empty", "none", "fail" or "hang"
	name string
	args []string
	page string
}

func (b *fakeBrowser) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	b.name, b.args = name, args
	var out string
	for _, a := range args {
		if strings.HasPrefix(a, "--print-to-pdf=") {
			out = strings.TrimPrefix(a, "--print-to-pdf=")
		}
		if strings.HasPrefix(a, "file://") {
			page, _ := os.ReadFile(strings.TrimPrefix(a, "file://"))
			b.page = string(page)
		}
	}
	switch b.mode {
	case "ok":
		return nil, os.WriteFile(out, []byte("%PDF-1.4 fake"), 0o600)
	case "empty":
		return nil, os.WriteFile(out, nil, 0o600)
	case "fail":
		return nil, errors.New("exit status 1")
	case "hang":
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

// linuxTools says which browser names are on PATH, the way platform.LookProgram would.
func linuxTools(b *fakeBrowser, onPath ...string) ReviewTools {
	return ReviewTools{
		Goos:   "linux",
		IsFile: func(string) bool { return false },
		LookPath: func(name string) (string, error) {
			for _, p := range onPath {
				if p == name {
					return "/usr/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		Run: b.run,
	}
}

func writeMD(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const reviewMD = "# Ringkasan ünïcødé\n\n- one\n- two\n\n`code` and\n\n```\nblock\n```\n\n" +
	"<script>alert(1)</script>\n\n<img src=\"file:///etc/passwd\">\n\n![shot](https://example.com/x.png)\n"

func TestReviewPDF(t *testing.T) {
	md := writeMD(t, "design-spec.md", reviewMD)

	t.Run("a good print sends the PDF named after the markdown", func(t *testing.T) {
		b := &fakeBrowser{mode: "ok"}
		send, cleanup, reason := ReviewFile(linuxTools(b, "chromium"), md)
		if reason != "" || filepath.Base(send) != "design-spec.pdf" {
			t.Fatalf("send %q reason %q", send, reason)
		}
		if st, err := os.Stat(send); err != nil || st.Size() == 0 {
			t.Fatalf("the PDF is not there: %v", err)
		}
		if !strings.Contains(b.page, "max-width") {
			t.Errorf("page has no phone-sized style:\n%s", b.page)
		}
		// The source holds raw HTML and an image link. On the page they are only text, so
		// nothing runs and nothing is fetched.
		for _, bad := range []string{"<script", "<img", "<link"} {
			if strings.Contains(b.page, bad) {
				t.Errorf("page still holds %q:\n%s", bad, b.page)
			}
		}
		joined := strings.Join(b.args, " ")
		for _, want := range []string{"--headless", "--proxy-server=127.0.0.1:9", "--user-data-dir=" + filepath.Dir(send)} {
			if !strings.Contains(joined, want) {
				t.Errorf("args %q miss %q", joined, want)
			}
		}
		cleanup()
		if _, err := os.Stat(filepath.Dir(send)); !os.IsNotExist(err) {
			t.Fatalf("the temp dir stayed after cleanup: %v", err)
		}
	})

	ReviewTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ReviewTimeout = 30 * time.Second })
	for _, c := range []struct{ mode, onPath, reason string }{
		{"ok", "", "no Chromium browser found"},
		{"fail", "chromium", "the browser failed"},
		{"hang", "chromium", "the browser took longer than"},
		{"empty", "chromium", "the browser wrote no PDF"},
		{"none", "chromium", "the browser wrote no PDF"},
	} {
		t.Run("fallback "+c.mode+" "+c.onPath, func(t *testing.T) {
			b := &fakeBrowser{mode: c.mode}
			var path []string
			if c.onPath != "" {
				path = []string{c.onPath}
			}
			send, cleanup, reason := ReviewFile(linuxTools(b, path...), md)
			defer cleanup()
			if send != md || !strings.Contains(reason, c.reason) {
				t.Fatalf("send %q reason %q, want the .md and %q", send, reason, c.reason)
			}
		})
	}

	// The user reads the page on a phone, so it must look like a page and still hold every
	// word of the .md. Nothing in the file may load or run.
	t.Run("the page is formatted and keeps every word of the markdown", func(t *testing.T) {
		src := "---\r\ntitle: X\r\nstatus: draft\r\n---\r\n\r\n## Real title\r\n\r\n- one\r\n- two\r\n\r\n" +
			"| a | b |\r\n|---|---|\r\n| <x> & *y* | ![pic](https://example.com/p.png \"the title\") |\r\n\r\n" +
			"Some <b>bold</b> and 1 < 2.\r\n\r\n<script>alert(1)</script>\r\n"
		b := &fakeBrowser{mode: "ok"}
		_, cleanup, reason := ReviewFile(linuxTools(b, "chromium"), writeMD(t, "spec.md", src))
		defer cleanup()
		if reason != "" {
			t.Fatalf("reason %q", reason)
		}
		for _, want := range []string{
			"<body>\n<pre class=\"front\">title: X\nstatus: draft</pre>",
			"<h2", "Real title</h2>", "<li>one</li>", "<li>two</li>", "<table>",
			"pic (https://example.com/p.png, the title)",
			"&lt;x&gt;", "&amp;", "<em>y</em>", "&lt;b&gt;bold&lt;/b&gt;", "1 &lt; 2",
			"&lt;script&gt;alert(1)&lt;/script&gt;",
		} {
			if !strings.Contains(b.page, want) {
				t.Errorf("the page lacks %q:\n%s", want, b.page)
			}
		}
		for _, bad := range []string{"<img", "<x>", "<b>", "<script"} {
			if strings.Contains(b.page, bad) {
				t.Errorf("the page loads or runs %q from the markdown:\n%s", bad, b.page)
			}
		}
	})

	// The box sits under the first # heading. The heading already shows the title, so the
	// title line is left out, and the --- rules are never shown.
	t.Run("the front box sits under the title without rules or title line", func(t *testing.T) {
		src := "---\ntitle: X\nstatus: draft\nid: SPC-1\n---\n\nIntro.\n\n# Big title\n\nText.\n\n# Second\n"
		b := &fakeBrowser{mode: "ok"}
		_, cleanup, _ := ReviewFile(linuxTools(b, "chromium"), writeMD(t, "spec.md", src))
		defer cleanup()
		want := "Big title</h1>\n<pre class=\"front\">status: draft\nid: SPC-1</pre>\n"
		if !strings.Contains(b.page, want) || strings.Count(b.page, "class=\"front\"") != 1 ||
			strings.Contains(b.page, "title: X") || strings.Contains(b.page, "---") {
			t.Fatalf("want the box once, right under the first heading:\n%s", b.page)
		}
	})

	t.Run("a markdown with no front matter has no front box", func(t *testing.T) {
		b := &fakeBrowser{mode: "ok"}
		_, cleanup, _ := ReviewFile(linuxTools(b, "chromium"), writeMD(t, "spec.md", "# Design\n\nText.\n"))
		defer cleanup()
		if strings.Contains(b.page, "class=\"front\"") || !strings.Contains(b.page, "Design</h1>") {
			t.Fatalf("want a heading and no front box:\n%s", b.page)
		}
	})

	t.Run("an unreadable markdown falls back with a reason", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "gone.md")
		send, cleanup, reason := ReviewFile(linuxTools(&fakeBrowser{mode: "ok"}, "chromium"), missing)
		defer cleanup()
		if send != missing || reason == "" {
			t.Fatalf("send %q reason %q", send, reason)
		}
	})

	t.Run("a file that is not markdown is sent as it is", func(t *testing.T) {
		txt := writeMD(t, "notes.txt", "x")
		b := &fakeBrowser{mode: "ok"}
		send, cleanup, reason := ReviewFile(linuxTools(b, "chromium"), txt)
		defer cleanup()
		if send != txt || reason != "" || b.name != "" {
			t.Fatalf("send %q reason %q browser %q", send, reason, b.name)
		}
	})
}

func TestReviewBrowserOrder(t *testing.T) {
	b := &fakeBrowser{mode: "ok"}
	tools := linuxTools(b, "chromium-browser", "microsoft-edge", "google-chrome-stable")
	if got := FindBrowser(tools); got != "/usr/bin/google-chrome-stable" {
		t.Fatalf("linux picked %q", got)
	}
	mac := ReviewTools{
		Goos: "darwin",
		IsFile: func(p string) bool {
			return strings.Contains(p, "Microsoft Edge") || strings.Contains(p, "Chromium")
		},
		// macOS browsers live in app bundles, never on PATH, so PATH is not asked.
		LookPath: func(string) (string, error) { return "/usr/bin/chromium", nil },
	}
	if got := FindBrowser(mac); got != "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge" {
		t.Fatalf("macOS picked %q", got)
	}
}
