package queue

import (
	"errors"
	"io"
	"net/http"
)

const InboundMediaLimit = 25 * 1024 * 1024

type MediaBoundKey struct{}
type BoundedMediaTransport struct{ Base http.RoundTripper }

func (t BoundedMediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.Base.RoundTrip(req)
	if err != nil || req.Context().Value(MediaBoundKey{}) != true {
		return resp, err
	}
	// Encrypted files add at most one AES block of padding and a ten-byte MAC.
	const wireLimit = InboundMediaLimit + 16 + 10
	if resp.ContentLength > wireLimit {
		resp.Body.Close()
		return nil, ErrInboundTooLarge
	}
	resp.Body = &boundedMediaBody{ReadCloser: resp.Body, left: wireLimit}
	return resp, nil
}

var ErrInboundTooLarge = errors.New("file exceeds 25 MiB")

type boundedMediaBody struct {
	io.ReadCloser
	left int64
}

func (b *boundedMediaBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		var probe [1]byte
		n, err := b.ReadCloser.Read(probe[:])
		if n > 0 {
			b.Close()
			return 0, ErrInboundTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}
