// Package releasetest is a fake release source for tests. The tests of the release package and
// the update tests of the program both need it, and a test cannot use a test file of another
// package, so it lives in a package of its own. Only test files import it, so it is in no build
// of walkie.
package releasetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Server answers the release API and the asset download, so a test describes a
// release instead of fetching one.
type Server struct {
	*httptest.Server
	Release   map[string]any
	archive   []byte
	Digest    string
	Assets    int
	Redirect  string
	Truncate  bool
	ExtraByte bool

	mu    sync.Mutex
	paths []string
}

// Paths lists every URL path the server was asked for, in order. A test uses it to prove
// which repository and tag the client really requested.
func (r *Server) Paths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.paths...)
}

// NewServer starts a server with one stable release. The caller gives the tag and the name of
// the asset, since only the release package knows how those are made.
func NewServer(t *testing.T, tag, assetName string, files map[string]string) *Server {
	t.Helper()
	r := &Server{archive: Archive(t, files)}
	sum := sha256.Sum256(r.archive)
	r.Digest = hex.EncodeToString(sum[:])
	r.Release = map[string]any{
		"tag_name":   tag,
		"draft":      false,
		"prerelease": false,
		"assets": []map[string]any{{
			"name":                 assetName,
			"size":                 len(r.archive),
			"digest":               "sha256:" + r.Digest,
			"browser_download_url": "",
		}},
	}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.paths = append(r.paths, req.URL.Path)
		r.mu.Unlock()
		switch {
		case strings.HasPrefix(req.URL.Path, "/repos/"):
			if req.URL.Query().Get("per_page") != "" {
				// The list route answers a list of releases.
				json.NewEncoder(w).Encode([]any{r.Release})
				return
			}
			json.NewEncoder(w).Encode(r.Release)
		case strings.HasPrefix(req.URL.Path, "/asset/"):
			r.Assets++
			if r.Redirect != "" {
				http.Redirect(w, req, r.Redirect, http.StatusFound)
				return
			}
			body := r.archive
			if r.ExtraByte {
				body = append(append([]byte{}, body...), 'x')
			}
			if r.Truncate {
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				w.Write(body[:len(body)/2])
				return
			}
			w.Write(body)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.Close)
	// The asset URL is the test server itself.
	r.Release["assets"].([]map[string]any)[0]["browser_download_url"] = r.URL + "/asset/" + assetName
	return r
}

// Archive builds a tar.gz holding the named files.
func Archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "walkie", Mode: 0o755, Size: int64(len("binary")), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte("binary"))
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// ArchiveWith builds an archive holding exactly the named files.
func ArchiveWith(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// ArchiveWithLink builds an archive whose first entry is a symbolic link.
func ArchiveWithLink(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}
