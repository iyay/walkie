package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

func mediaLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
}

func receiveAttachment(dir string, m *wire.InMsg) {
	a := *m.Attachment
	m.Attachment = &a
	a.Path, a.Error = "", ""
	a.Name = mediaLabel(filepath.Base(a.Name))
	a.MIME = mediaLabel(a.MIME)
	if len(a.Name) > 200 {
		a.Name = "attachment"
	}
	if len(a.MIME) > 100 {
		a.MIME = ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.MediaTimeout)
	defer cancel()
	var data []byte
	switch {
	case m.MediaSize > InboundMediaLimit:
		a.Error = "file exceeds 25 MiB"
	case m.Media == nil:
		a.Error = "download unavailable"
	default:
		var err error
		data, err = m.Media(context.WithValue(ctx, MediaBoundKey{}, true))
		switch {
		case ctx.Err() != nil:
			a.Error = "download timed out"
		case errors.Is(err, ErrInboundTooLarge):
			a.Error = "file exceeds 25 MiB"
		case err != nil:
			a.Error = "download failed"
		case len(data) > InboundMediaLimit:
			a.Error = "file exceeds 25 MiB"
		}
	}
	if a.Error == "" {
		ext := ".video"
		if a.Kind == "document" {
			ext = documentExt(a.Name)
		}
		mediaDir := filepath.Join(dir, "media")
		err := os.MkdirAll(mediaDir, 0700)
		info, statErr := os.Lstat(mediaDir)
		if err != nil || statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			a.Error = "media storage unavailable"
		} else if f, err := os.CreateTemp(mediaDir, "attachment-*"+ext); err != nil {
			a.Error = "media storage failed"
		} else {
			name := f.Name()
			_, writeErr := f.Write(data)
			closeErr := f.Close()
			if writeErr != nil || closeErr != nil {
				os.Remove(name)
				a.Error = "media storage failed"
			} else {
				a.Path = name
			}
		}
	}
	target := a.Path
	if a.Error != "" {
		target = "(" + a.Error + ")"
	}
	m.Text = strings.TrimSpace(fmt.Sprintf("[%s %s] %s", a.Kind, target, m.Text))
}

// documentExt is the extension a saved document keeps. The agent reads every document, so none
// is turned away. The name comes from the sender, so only 1 to 10 plain lower case letters or
// digits survive, and never opus, so a document can never pass as a voice note.
func documentExt(name string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if ext == "" || len(ext) > 10 || ext == "opus" {
		return ""
	}
	for _, r := range ext {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	return "." + ext
}
