package releases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/releases/releasetest"
)

// releaseServer is the fake release source, plus the client the tests read it with.
type releaseServer struct{ *releasetest.Server }

func newReleaseServer(t *testing.T, version, target string, files map[string]string) *releaseServer {
	t.Helper()
	return &releaseServer{releasetest.NewServer(t, TagPrefix+version, AssetName(version, target), files)}
}

// client points the release reader at this test server, which is the only "source" it sees.
func (r *releaseServer) client() *Client {
	c := &Client{base: r.URL, client: r.Server.Client()}
	return c
}

func TestReleaseVerificationAcceptsAStableRelease(t *testing.T) {
	srv := newReleaseServer(t, "1.2.3", "darwin/arm64", map[string]string{"README.md": "hello"})
	info, err := srv.client().VerifyRelease(context.Background(), "1.2.3", "darwin/arm64")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if info.Version != "1.2.3" || info.Asset.Name != AssetName("1.2.3", "darwin/arm64") || info.Digest != srv.Digest {
		t.Fatalf("release %+v", info)
	}
	// The archive is staged and unpacked, and the digest decides whether it is kept.
	dir := t.TempDir()
	path, err := srv.client().Download(context.Background(), info, dir)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	out := filepath.Join(t.TempDir(), "app")
	if err := Extract(path, out); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "walkie")); err != nil {
		t.Fatalf("the unpacked release has no walkie: %v", err)
	}
	// The staged archive is private to the user.
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("staged archive mode: %v", err)
	}
	// Both Linux machines keep their own package when the Intel Mac leaves the list.
	for _, target := range []string{"linux/arm64", "linux/amd64"} {
		srv := newReleaseServer(t, "1.2.3", target, nil)
		info, err := srv.client().VerifyRelease(context.Background(), "1.2.3", target)
		if err != nil || info.Asset.Name != AssetName("1.2.3", target) {
			t.Fatalf("%s: release %+v, err %v", target, info, err)
		}
	}
}

// The repo and the tag are written out here, not built from the constants, so a change to
// either constant fails this test.
func TestReleaseClientAsksOnlyThePublicRepoWithVTags(t *testing.T) {
	const repo = "i" + "yay/walkie"
	srv := releasetest.NewServer(t, "v1.2.3", AssetName("1.2.3", "darwin/arm64"), map[string]string{"README.md": "hello"})
	c := &Client{base: srv.URL, client: srv.Server.Client()}
	info, err := c.VerifyRelease(context.Background(), "1.2.3", "darwin/arm64")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, err := c.Download(context.Background(), info, t.TempDir()); err != nil {
		t.Fatalf("download: %v", err)
	}
	if _, err := c.LatestRelease(context.Background()); err != nil {
		t.Fatalf("latest: %v", err)
	}
	want := []string{
		"/repos/" + repo + "/releases/tags/v1.2.3",
		"/asset/walkie_1.2.3_darwin_arm64.tar.gz",
		"/repos/" + repo + "/releases",
	}
	got := srv.Paths()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
}

func TestReleaseVerificationRefusesWhatItCannotTrust(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*releaseServer)
		want  string
	}{
		{"prerelease", func(r *releaseServer) { r.Release["prerelease"] = true }, "prerelease"},
		{"draft", func(r *releaseServer) { r.Release["draft"] = true }, "draft"},
		{"wrong tag", func(r *releaseServer) { r.Release["tag_name"] = TagPrefix + "9.9.9" }, "is not"},
		{"no digest", func(r *releaseServer) { r.Release["assets"].([]map[string]any)[0]["digest"] = "" }, "digest"},
		{"bad digest", func(r *releaseServer) { r.Release["assets"].([]map[string]any)[0]["digest"] = "sha256:zz" }, "digest"},
		{"plain http asset", func(r *releaseServer) {
			r.Release["assets"].([]map[string]any)[0]["browser_download_url"] = "http://example.com/x.tar.gz"
		}, "https"},
		{"oversized asset", func(r *releaseServer) { r.Release["assets"].([]map[string]any)[0]["size"] = maxAssetBytes + 1 }, "size"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newReleaseServer(t, "1.2.3", "darwin/arm64", nil)
			tc.setup(srv)
			if _, err := srv.client().VerifyRelease(context.Background(), "1.2.3", "darwin/arm64"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: err %v, want %q", tc.name, err, tc.want)
			}
			if srv.Assets != 0 {
				t.Fatalf("%s: an asset was downloaded before verification", tc.name)
			}
		})
	}
	// Another platform and another repository are refused before any request. An Intel Mac is
	// refused too: its helpers are not built for it yet, so there is no package to give it.
	srv := newReleaseServer(t, "1.2.3", "darwin/arm64", nil)
	for _, target := range []string{"windows/amd64", "darwin/amd64"} {
		if _, err := srv.client().VerifyRelease(context.Background(), "1.2.3", target); err == nil || !strings.Contains(err.Error(), "supported") {
			t.Fatalf("unsupported target %s: %v", target, err)
		}
	}
	if _, err := srv.client().VerifyRelease(context.Background(), "", "darwin/arm64"); err == nil {
		t.Fatal("a release needs a version")
	}
}

func TestReleaseVerificationRefusesABadDownload(t *testing.T) {
	// A digest that does not match the bytes leaves nothing staged.
	srv := newReleaseServer(t, "1.2.3", "darwin/arm64", nil)
	srv.Release["assets"].([]map[string]any)[0]["digest"] = "sha256:" + strings.Repeat("0", 64)
	info, err := srv.client().VerifyRelease(context.Background(), "1.2.3", "darwin/arm64")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	dir := t.TempDir()
	if _, err := srv.client().Download(context.Background(), info, dir); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("mismatched digest: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused download left files: %v", entries)
	}
	// More bytes than the release promised is a refusal too.
	srv2 := newReleaseServer(t, "1.2.3", "darwin/arm64", nil)
	srv2.ExtraByte = true
	info2, _ := srv2.client().VerifyRelease(context.Background(), "1.2.3", "darwin/arm64")
	if _, err := srv2.client().Download(context.Background(), info2, t.TempDir()); err == nil {
		t.Fatal("an oversized body must be refused")
	}
	// An interrupted download is a refusal, and leaves no half file.
	srv3 := newReleaseServer(t, "1.2.3", "darwin/arm64", nil)
	srv3.Truncate = true
	info3, _ := srv3.client().VerifyRelease(context.Background(), "1.2.3", "darwin/arm64")
	dir3 := t.TempDir()
	if _, err := srv3.client().Download(context.Background(), info3, dir3); err == nil {
		t.Fatal("an interrupted download must be refused")
	}
	if entries, _ := os.ReadDir(dir3); len(entries) != 0 {
		t.Fatalf("an interrupted download left files: %v", entries)
	}
}

func TestReleaseVerificationRefusesAHostileRedirect(t *testing.T) {
	// A redirect is followed only to https.
	srv := newReleaseServer(t, "1.2.3", "darwin/arm64", nil)
	srv.Redirect = "http://example.com/evil.tar.gz"
	info, err := srv.client().VerifyRelease(context.Background(), "1.2.3", "darwin/arm64")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, err := srv.client().Download(context.Background(), info, t.TempDir()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("hostile redirect: %v", err)
	}
}

func TestReleaseVerificationRefusesAnUnsafeArchive(t *testing.T) {
	// A path that leaves the folder, an absolute path, and a link are all refused.
	for name, files := range map[string]map[string]string{
		"traversal": {"../escape": "x"},
		"absolute":  {"/etc/passwd": "x"},
	} {
		archive := releasetest.ArchiveWith(t, files)
		path := filepath.Join(t.TempDir(), "a.tar.gz")
		if err := os.WriteFile(path, archive, 0600); err != nil {
			t.Fatal(err)
		}
		if err := Extract(path, t.TempDir()); err == nil || !strings.Contains(err.Error(), "unsafe path") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A symlink entry is refused, whatever it points at.
	var name string
	for _, f := range []string{"walkie"} {
		name = f
	}
	link := releasetest.ArchiveWithLink(t, name)
	path := filepath.Join(t.TempDir(), "l.tar.gz")
	if err := os.WriteFile(path, link, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Extract(path, t.TempDir()); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("symlink: %v", err)
	}
}

func TestReleaseDownloadUsesTheTokenOnlyOnThePinnedHost(t *testing.T) {
	archive := releasetest.Archive(t, map[string]string{"walkie": "binary"})
	sum := sha256.Sum256(archive)
	digest := hex.EncodeToString(sum[:])
	// Storage is another host, as GitHub's is: the token must never reach it.
	var storageAuth string
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		storageAuth = req.Header.Get("Authorization")
		w.Write(archive)
	}))
	t.Cleanup(storage.Close)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/repos/") && strings.Contains(req.URL.Path, "/assets/"):
			// A private asset answers only with the token and the binary accept header.
			if req.Header.Get("Authorization") != "Bearer tok" || req.Header.Get("Accept") != "application/octet-stream" {
				http.NotFound(w, req)
				return
			}
			http.Redirect(w, req, storage.URL+"/blob", http.StatusFound)
		default:
			// The browser link of a private release needs a login the client does not have.
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(api.Close)
	// One client trusts both test servers' certificates.
	pool := api.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	pool.AddCert(storage.Certificate())
	info := Info{Version: "1.0.0", Digest: digest, Asset: Asset{
		Name: "walkie_1.0.0_x.tar.gz", Size: int64(len(archive)),
		URL: api.URL + "/browser/walkie_1.0.0_x.tar.gz", APIURL: api.URL + "/repos/o/r/releases/assets/1",
	}}
	private := &Client{base: api.URL, client: api.Client(), token: "tok"}
	if _, err := private.Download(context.Background(), info, t.TempDir()); err != nil {
		t.Fatalf("private download: %v", err)
	}
	if storageAuth != "" {
		t.Fatalf("the token reached the storage host: %q", storageAuth)
	}
	// An API link on any other host never gets the token.
	elsewhere := info
	elsewhere.Asset.APIURL = storage.URL + "/repos/o/r/releases/assets/1"
	if _, err := private.Download(context.Background(), elsewhere, t.TempDir()); err == nil {
		t.Fatal("a private download went to a host that is not the pinned source")
	}
	if storageAuth != "" {
		t.Fatalf("the token was sent off the pinned host: %q", storageAuth)
	}
}

func TestReleaseMetadataUsesTheTokenOnlyOnThePinnedHost(t *testing.T) {
	version, target := "1.0.0", "darwin/arm64"
	release := map[string]any{
		"tag_name": TagPrefix + version,
		"assets": []map[string]any{{
			"name": AssetName(version, target), "size": 1,
			"digest": "sha256:" + strings.Repeat("0", 64), "browser_download_url": "https://example.com/a",
		}},
	}
	type request struct{ path, auth string }
	var requests []request
	hop := ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests = append(requests, request{req.URL.Path, req.Header.Get("Authorization")})
		if strings.HasPrefix(req.URL.Path, "/repos/") {
			http.Redirect(w, req, hop, http.StatusFound)
			return
		}
		json.NewEncoder(w).Encode(release)
	}))
	t.Cleanup(srv.Close)
	// Every host name and port dials the one test server, so a redirect can name another
	// host or port without a second server. Its certificate covers example.com and its
	// subdomains.
	transport := srv.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	for name, tc := range map[string]struct {
		hop, token, wantAuth, wantErr string
	}{
		"another host":     {hop: "https://127.0.0.1/moved", token: "tok"},
		"a subdomain":      {hop: "https://api.example.com/moved", token: "tok"},
		"another port":     {hop: "https://example.com:8443/moved", token: "tok"},
		"the same host":    {hop: "https://example.com/moved", token: "tok", wantAuth: "Bearer tok"},
		"a plain http hop": {hop: "http://example.com/moved", token: "tok", wantErr: "redirect must stay https"},
		"no token":         {hop: "https://example.com/moved"},
	} {
		t.Run(name, func(t *testing.T) {
			requests, hop = nil, tc.hop
			r := &Client{base: "https://example.com", client: &http.Client{Transport: transport}, token: tc.token}
			_, err := r.VerifyRelease(context.Background(), version, target)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				if len(requests) != 1 {
					t.Fatalf("requests %v, want the plain http hop never made", requests)
				}
				return
			}
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if len(requests) != 2 || requests[1].path != "/moved" {
				t.Fatalf("requests %v, want the API answer and its redirect", requests)
			}
			if requests[1].auth != tc.wantAuth {
				t.Fatalf("redirect carried Authorization %q, want %q", requests[1].auth, tc.wantAuth)
			}
		})
	}
}

func TestReleaseSourceNotFoundSaysHowToInstall(t *testing.T) {
	const secret = "tok-should-never-show"
	cases := []struct {
		name     string
		status   int
		token    string
		wantHint bool
	}{
		{"404 with no token", http.StatusNotFound, "", true},
		{"404 with a token", http.StatusNotFound, secret, true},
		{"500 with no token", http.StatusInternalServerError, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			r := &Client{base: srv.URL, client: srv.Client(), token: tc.token}
			_, err := r.get(context.Background(), srv.URL+"/x")
			if err == nil {
				t.Fatal("want an error")
			}
			msg := err.Error()
			hint := strings.Contains(msg, "walkie install <bundle>")
			if strings.Contains(strings.ToLower(msg), "private") {
				t.Fatalf("error %q says the source may be private", msg)
			}
			if hint != tc.wantHint {
				t.Fatalf("error %q: hint shown %v, want %v", msg, hint, tc.wantHint)
			}
			if !strings.Contains(msg, "http "+strconv.Itoa(tc.status)) {
				t.Fatalf("error %q lost the status it had before", msg)
			}
			if strings.Contains(msg, secret) {
				t.Fatalf("error %q shows the token", msg)
			}
		})
	}
}
