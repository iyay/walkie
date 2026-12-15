package queue

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBoundedMediaTransport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n       int
		bounded bool
		wantErr bool
	}{
		{"at plaintext limit", 26214400, true, false},
		{"encrypted padding and MAC", 26214426, true, false},
		{"oversize unknown length", 26214427, true, true},
		{"existing image/audio unchanged", 26214427, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.(http.Flusher).Flush()
				io.CopyN(w, strings.NewReader(strings.Repeat("x", tc.n)), int64(tc.n))
			}))
			defer srv.Close()
			ctx := context.Background()
			if tc.bounded {
				ctx = context.WithValue(ctx, MediaBoundKey{}, true)
			}
			req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
			client := &http.Client{Transport: BoundedMediaTransport{Base: http.DefaultTransport}}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if (err != nil) != tc.wantErr {
				t.Fatalf("read %d err %v", n, err)
			}
			if tc.bounded && n > 26214426 {
				t.Fatalf("read unbounded body: %d", n)
			}
		})
	}
}
