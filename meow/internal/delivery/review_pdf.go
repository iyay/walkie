package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"

	"walkie/internal/brief"
	"walkie/internal/platform"
)

// A review document is a spec or a plan the user reads on the phone before saying yes. walkie
// turns its markdown into a PDF that fits a phone screen, so the agent spends no tokens on it.

// ReviewTimeout bounds one browser print. It is a variable so a test can make it short.
var ReviewTimeout = 30 * time.Second

// macBrowsers live inside app bundles, which are never on PATH, so each path is checked as a file.
var macBrowsers = []string{
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
}

// linuxBrowsers are the program names Linux packages give these browsers.
var linuxBrowsers = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"}

// ReviewTools are the outside calls a review print needs. A test replaces them, so no test
// starts a real browser.
type ReviewTools struct {
	Goos     string
	IsFile   func(path string) bool
	LookPath func(name string) (string, error)
	Run      func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func DefaultReviewTools() ReviewTools {
	return ReviewTools{
		Goos:     runtime.GOOS,
		IsFile:   func(p string) bool { st, err := os.Stat(p); return err == nil && st.Mode().IsRegular() },
		LookPath: func(name string) (string, error) { return platform.LookProgram(name) },
		Run:      platform.Media.Run,
	}
}

// FindBrowser returns the first browser in the fixed order, or "" when there is none.
func FindBrowser(t ReviewTools) string {
	if t.Goos == "darwin" {
		for _, p := range macBrowsers {
			if t.IsFile(p) {
				return p
			}
		}
		return ""
	}
	for _, name := range linuxBrowsers {
		if p, err := t.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// ReviewFile returns the file to send for path. A markdown file becomes <stem>.pdf in a new
// temp dir; cleanup removes that dir once the send has answered. When no PDF can be made, the
// original file goes out and reason says why, so the user still gets the document.
func ReviewFile(t ReviewTools, path string) (send string, cleanup func(), reason string) {
	noop := func() {}
	if !strings.EqualFold(filepath.Ext(path), ".md") {
		return path, noop, ""
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return path, noop, "cannot read the .md: " + brief.Line(err.Error())
	}
	browser := FindBrowser(t)
	if browser == "" {
		return path, noop, "no Chromium browser found"
	}
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	page, err := reviewPage(stem, src)
	if err != nil {
		return path, noop, "cannot turn the .md into a page: " + brief.Line(err.Error())
	}
	dir, err := os.MkdirTemp("", "walkie-review-")
	if err != nil {
		return path, noop, "cannot make a temp dir: " + brief.Line(err.Error())
	}
	cleanup = func() { os.RemoveAll(dir) }
	pagePath := filepath.Join(dir, "page.html")
	if err := os.WriteFile(pagePath, page, 0o600); err != nil {
		cleanup()
		return path, noop, "cannot write the page: " + brief.Line(err.Error())
	}
	pdf := filepath.Join(dir, stem+".pdf")
	ctx, cancel := context.WithTimeout(context.Background(), ReviewTimeout)
	defer cancel()
	_, err = t.Run(ctx, browser,
		"--headless", "--disable-gpu", "--no-first-run", "--no-pdf-header-footer",
		// Its own profile keeps the user's browser data out, and the closed proxy makes any
		// request the page still tries fail, so nothing outside the temp dir reaches the PDF.
		"--user-data-dir="+filepath.Join(dir, "profile"),
		"--proxy-server=127.0.0.1:9", "--proxy-bypass-list=<-loopback>",
		"--print-to-pdf="+pdf, "file://"+pagePath)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		cleanup()
		return path, noop, fmt.Sprintf("the browser took longer than %s", ReviewTimeout)
	case err != nil:
		cleanup()
		return path, noop, "the browser failed: " + brief.Line(err.Error())
	}
	if st, err := os.Stat(pdf); err != nil || st.Size() == 0 {
		cleanup()
		return path, noop, "the browser wrote no PDF"
	}
	return pdf, cleanup, ""
}

// reviewCSS sizes the page like a phone screen, so the PDF reads without zooming. Long lines
// wrap so they fit.
const reviewCSS = `@page { size: 90mm 160mm; margin: 6mm; }
body { font-family: -apple-system, "Segoe UI", Roboto, sans-serif; font-size: 11pt; line-height: 1.45; max-width: 78mm; margin: 0 auto; color: #111; overflow-wrap: anywhere; }
h1 { font-size: 15pt; } h2 { font-size: 13pt; } h3 { font-size: 12pt; }
pre, code { font-family: Menlo, Consolas, monospace; font-size: 9pt; }
pre { white-space: pre-wrap; word-break: break-word; background: #f3f3f3; padding: 4px; }
pre.front { color: #555; }
table { border-collapse: collapse; font-size: 9pt; } td, th { border: 1px solid #ccc; padding: 2px 4px; }
`

// reviewPage turns the markdown into one formatted HTML page. The user checks the PDF against
// the .md, so every word stays: the front matter shows as it is in a grey box, an image shows
// its alt text and link, and raw HTML shows as text. Nothing on the page loads or runs.
func reviewPage(title string, src []byte) ([]byte, error) {
	front, body := splitFrontMatter(strings.ReplaceAll(string(src), "\r\n", "\n"))
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(reviewNodes{}, 100))),
	)
	var out bytes.Buffer
	if err := md.Convert([]byte(body), &out); err != nil {
		return nil, err
	}
	var page bytes.Buffer
	fmt.Fprintf(&page, "<!doctype html>\n<html><head><meta charset=\"utf-8\"><title>%s</title><style>%s</style></head><body>\n",
		html.EscapeString(title), reviewCSS)
	// The box goes right under the first # heading, so the page opens with the title. That
	// heading already shows the title, so the title line is left out. With no such heading
	// the box stays on top and keeps the title line, so the title is never lost.
	rendered := out.String()
	head, tail, found := strings.Cut(rendered, "</h1>\n")
	if !found {
		head, tail = "", rendered
	} else {
		head += "</h1>\n"
		front = dropTitleLine(front)
	}
	page.WriteString(head)
	if front != "" {
		fmt.Fprintf(&page, "<pre class=\"front\">%s</pre>\n", html.EscapeString(front))
	}
	page.WriteString(tail)
	page.WriteString("</body></html>\n")
	return page.Bytes(), nil
}

// splitFrontMatter cuts the --- block at the top of a spec or plan from the rest and keeps
// only the lines inside it. Markdown would read its keys as one big heading, so it gets its
// own box. A file with no closed block has no front matter.
func splitFrontMatter(text string) (front, body string) {
	if !strings.HasPrefix(text, "---\n") {
		return "", text
	}
	inner, rest, closed := strings.Cut(text[4:], "\n---\n")
	if !closed {
		return "", text
	}
	return inner, rest
}

// dropTitleLine leaves out the title: line of the front matter. It is used when the heading
// on the page already shows the title.
func dropTitleLine(front string) string {
	var keep []string
	for _, line := range strings.Split(front, "\n") {
		if !strings.HasPrefix(line, "title:") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// reviewNodes draws the parts of a markdown file that could load or run something as plain
// text, so no word is lost and the page stays safe.
type reviewNodes struct{}

func (reviewNodes) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	// An image never loads. Its alt text is drawn as usual, then its link and title in brackets.
	r.Register(ast.KindImage, func(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			img := n.(*ast.Image)
			link := string(img.Destination)
			if len(img.Title) > 0 {
				link += ", " + string(img.Title)
			}
			fmt.Fprintf(w, " (%s)", html.EscapeString(link))
		}
		return ast.WalkContinue, nil
	})
	r.Register(ast.KindRawHTML, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			segs := n.(*ast.RawHTML).Segments
			for i := 0; i < segs.Len(); i++ {
				seg := segs.At(i)
				w.WriteString(html.EscapeString(string(seg.Value(src))))
			}
		}
		return ast.WalkSkipChildren, nil
	})
	r.Register(ast.KindHTMLBlock, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			block := n.(*ast.HTMLBlock)
			w.WriteString("<pre>")
			lines := block.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				w.WriteString(html.EscapeString(string(seg.Value(src))))
			}
			if block.HasClosure() {
				w.WriteString(html.EscapeString(string(block.ClosureLine.Value(src))))
			}
			w.WriteString("</pre>\n")
		}
		return ast.WalkSkipChildren, nil
	})
}
