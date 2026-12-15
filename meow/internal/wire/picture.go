// Package wire holds what crosses the daemon socket and the inbox file: the shapes of
// requests and inbox lines, their limits, and the loader that checks pictures and documents.
package wire

import (
	"bytes"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
)

// ErrNotPicture says a file was read but is not a PNG or JPEG that WhatsApp can show.
var ErrNotPicture = errors.New("not a PNG or JPEG picture")

// ErrNotRegularFile says the path is not a plain file. Opening a pipe would wait forever for a writer.
var ErrNotRegularFile = errors.New("not a regular file")

// ErrTooBig says a picture claims more pixels than maxPicturePixels.
var ErrTooBig = errors.New("over 50 megapixels")

// ErrDocTooBig says a document is over MaxDocBytes.
var ErrDocTooBig = errors.New("over 100 MiB")

// MaxDocBytes caps a document. The whole file is read into memory before the upload.
const MaxDocBytes = 100 << 20

// maxPicturePixels caps a picture's width times height. A full decode keeps every pixel in
// memory, so a small file that claims a huge size could eat gigabytes. Phone photos fit.
const maxPicturePixels = 50_000_000

// Picture is a checked picture: the bytes that were read, and what its header says.
type Picture struct {
	Data          []byte `json:"-"`
	Mime          string `json:"-"`
	Width, Height int    `json:"-"`
}

// RegularFile says whether path is a plain file, before anything opens it.
func RegularFile(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return ErrNotRegularFile
	}
	return nil
}

// ReadHeader reads a picture's type and size from its header, never from its name, and refuses
// a size over the cap before anything decodes the pixels.
func ReadHeader(r io.Reader) (mime string, width, height int, err error) {
	cfg, format, err := image.DecodeConfig(r)
	if err != nil {
		return "", 0, 0, ErrNotPicture
	}
	switch format {
	case "png":
		mime = "image/png"
	case "jpeg":
		mime = "image/jpeg"
	default:
		return "", 0, 0, ErrNotPicture
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPicturePixels {
		return "", 0, 0, ErrTooBig
	}
	return mime, cfg.Width, cfg.Height, nil
}

// PictureHeader checks a picture from its header alone. It is cheap, so the CLI can refuse a
// bad file early; it cannot tell a file cut after its header, which LoadPicture catches.
func PictureHeader(path string) (mime string, width, height int, err error) {
	if err := RegularFile(path); err != nil {
		return "", 0, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, 0, err
	}
	defer f.Close()
	return ReadHeader(f)
}

// LoadPicture reads a picture once and decodes it whole once. The decode catches a file cut
// after its header, which would land as an empty box. The bytes come back, so the upload sends
// exactly what was checked, even when the file changes later.
func LoadPicture(path string) (Picture, error) {
	if err := RegularFile(path); err != nil {
		return Picture{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Picture{}, err
	}
	mime, width, height, err := ReadHeader(bytes.NewReader(data))
	if err != nil {
		return Picture{}, err
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return Picture{}, ErrNotPicture
	}
	return Picture{Data: data, Mime: mime, Width: width, Height: height}, nil
}

// LoadDoc reads a document once. The size is checked before the file is opened, so a file over
// the cap is never read. The read stops one byte past the cap, in case the file grew after the check.
func LoadDoc(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, ErrNotRegularFile
	}
	if st.Size() > MaxDocBytes {
		return nil, ErrDocTooBig
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	buf.Grow(int(st.Size()) + 1)
	if _, err := buf.ReadFrom(io.LimitReader(f, MaxDocBytes+1)); err != nil {
		return nil, err
	}
	if buf.Len() > MaxDocBytes {
		return nil, ErrDocTooBig
	}
	return buf.Bytes(), nil
}
