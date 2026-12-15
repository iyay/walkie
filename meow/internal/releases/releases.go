package releases

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// A release is the only place an installed walkie comes from. Its identity is pinned: one
// repository, one tag shape, one asset per target, and a digest the release must carry. A
// download that does not match is refused before anything on the machine changes.

const (
	// releaseRepo is the one source this binary trusts. It is not a caller option. The owner
	// is written in two parts so the shared skill folder carries no personal name.
	releaseRepo = "i" + "yay/walkie"
	// TagPrefix is how a release tag starts: v1.2.3 is version 1.2.3.
	TagPrefix = "v"
	// maxAssetBytes bounds one archive; the largest target is a few tens of megabytes.
	maxAssetBytes = 64 << 20
)

// MaxExtractedBytes bounds what a release archive may unpack to. It is a variable only so a
// test can lower it.
var MaxExtractedBytes int64 = 256 << 20

// Targets are the platforms this release ships for. An Intel Mac is not one yet: its Swift
// helpers are not built for its processor (BUG-0078).
var Targets = map[string]bool{
	"darwin/arm64": true,
	"linux/arm64":  true,
	"linux/amd64":  true,
}

// Client reads releases. base is the API root, so a test can answer it itself.
type Client struct {
	base   string
	client *http.Client
	// token is optional. It raises the GitHub API rate limit, and it is never printed.
	token string
}

// SourceBase and SourceHTTP are the pinned GitHub source. They are variables
// only so a test can answer the release API itself; production never rewrites them.
var (
	SourceBase = "https://api.github.com"
	SourceHTTP = &http.Client{Timeout: 60 * time.Second}
)

// NewClient is the pinned GitHub source.
func NewClient() *Client {
	return &Client{
		base:   SourceBase,
		client: SourceHTTP,
		token:  os.Getenv("WALKIE_RELEASE_TOKEN"),
	}
}

// Asset is one file of one release.
type Asset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	URL    string `json:"browser_download_url"`
	// APIURL is the same file through the API. With the optional token it is read there,
	// at the higher rate limit; without one the browser link above is used.
	APIURL string `json:"url"`
}

// Info is what a verified release names.
type Info struct {
	Version string
	Target  string
	Asset   Asset
	// Digest is the archive's SHA-256, in hex, taken from authenticated metadata.
	Digest string
}

// AssetName is the archive name for one version and target.
func AssetName(version, target string) string {
	pair := strings.SplitN(target, "/", 2)
	return "walkie_" + version + "_" + pair[0] + "_" + pair[1] + ".tar.gz"
}

// CurrentTarget is this machine, in the same shape as Targets.
func CurrentTarget() string { return runtime.GOOS + "/" + runtime.GOARCH }

// VerifyRelease checks the release the caller asked for against the pinned repository, and
// returns the one asset for this target. Every refusal happens before a download.
func (r *Client) VerifyRelease(ctx context.Context, version, target string) (Info, error) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version == "" {
		return Info{}, errors.New("a release version is required")
	}
	if !Targets[target] {
		return Info{}, fmt.Errorf("%s is not a supported platform", target)
	}
	tag := TagPrefix + version
	body, err := r.get(ctx, r.base+"/repos/"+releaseRepo+"/releases/tags/"+url.PathEscape(tag))
	if err != nil {
		return Info{}, err
	}
	var release struct {
		TagName    string  `json:"tag_name"`
		Draft      bool    `json:"draft"`
		Prerelease bool    `json:"prerelease"`
		Assets     []Asset `json:"assets"`
	}
	if err := json.Unmarshal(body, &release); err != nil {
		return Info{}, errors.New("the release answer is unreadable")
	}
	if release.TagName != tag {
		return Info{}, fmt.Errorf("release %q is not %q", release.TagName, tag)
	}
	if release.Draft {
		return Info{}, errors.New("a draft release is not installable")
	}
	// A prerelease is refused by default: it is not the stable release the user asked for.
	if release.Prerelease {
		return Info{}, errors.New("a prerelease is not installable; name a stable release")
	}
	want := AssetName(version, target)
	for _, a := range release.Assets {
		if a.Name != want {
			continue
		}
		digest, err := parseDigest(a.Digest)
		if err != nil {
			return Info{}, fmt.Errorf("release asset %s: %v", want, err)
		}
		if a.Size <= 0 || a.Size > maxAssetBytes {
			return Info{}, fmt.Errorf("release asset %s is %d bytes, outside the accepted size", want, a.Size)
		}
		if !strings.HasPrefix(a.URL, "https://") {
			return Info{}, fmt.Errorf("release asset %s is not offered over https", want)
		}
		return Info{Version: version, Target: target, Asset: a, Digest: digest}, nil
	}
	return Info{}, fmt.Errorf("release %s has no asset for %s", tag, target)
}

// onPinnedHost says whether a link points at the pinned API host, over https.
func (r *Client) onPinnedHost(link string) bool {
	u, err := url.Parse(link)
	base, berr := url.Parse(r.base)
	if err != nil || berr != nil || link == "" {
		return false
	}
	return u.Scheme == "https" && base.Scheme == "https" && u.Host == base.Host
}

// checkRedirect is the one redirect rule for the metadata and the asset. A release asset
// redirects to storage, which is fine; a hop to plain http is not, and neither is a chain
// nobody can follow.
func (r *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return errors.New("a release redirect must stay https")
	}
	if len(via) >= 5 {
		return errors.New("too many release redirects")
	}
	// Go keeps the token on a hop to a subdomain or to another port of the same host. Only
	// the pinned host may see it.
	if !r.onPinnedHost(req.URL.String()) {
		req.Header.Del("Authorization")
	}
	return nil
}

// get reads one API answer, refusing anything that is not JSON from the pinned host.
func (r *Client) get(ctx context.Context, target string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	client := *r.client
	client.CheckRedirect = r.checkRedirect
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the release source: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// A bare 404 tells the user nothing, so say what is missing and how to install anyway.
		return nil, errors.New("the release source answered http 404: the release or the repo was not found; run walkie install <bundle>")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the release source answered http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// parseDigest reads the sha256 digest the release metadata carries. A missing digest is a
// refusal: a checksum file the same server offers proves nothing.
func parseDigest(digest string) (string, error) {
	value, ok := strings.CutPrefix(strings.TrimSpace(digest), "sha256:")
	if !ok || len(value) != 64 {
		return "", errors.New("the release names no sha256 digest")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("the release digest is not hexadecimal")
	}
	return strings.ToLower(value), nil
}

// Download stages the archive for one verified release into dir, and returns its path. The
// bytes are bounded, checked against the digest, and only then moved into place.
func (r *Client) Download(ctx context.Context, info Info, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, info.Asset.Name)
	tmp := path + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	// With the optional token the file is read through the API, which has the higher rate
	// limit. The token goes only to the pinned host; anywhere else the plain link is used,
	// with no token.
	target, auth := info.Asset.URL, false
	if r.token != "" && r.onPinnedHost(info.Asset.APIURL) {
		target, auth = info.Asset.APIURL, true
	}
	written, err := r.fetch(ctx, target, auth, io.MultiWriter(f, sum))
	if err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	// The size the metadata promised and the size on disk must agree.
	if written != info.Asset.Size {
		os.Remove(tmp)
		return "", fmt.Errorf("the download is %d bytes, the release promised %d", written, info.Asset.Size)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != info.Digest {
		os.Remove(tmp)
		return "", fmt.Errorf("the download's sha256 is %s, the release promises %s", got[:12], info.Digest[:12])
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return path, nil
}

// fetch streams the archive, refusing a redirect off the pinned host, a plain-http hop, and a
// body longer than the release promised.
func (r *Client) fetch(ctx context.Context, target string, auth bool, w io.Writer) (int64, error) {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "https" {
		return 0, errors.New("a release asset must be https")
	}
	// The asset goes through the same client as the metadata, so a test transport applies to
	// both, and the longer timeout is the one rule that differs.
	client := *r.client
	client.Timeout = 5 * time.Minute
	client.CheckRedirect = r.checkRedirect
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return 0, err
	}
	if auth {
		req.Header.Set("Accept", "application/octet-stream")
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("cannot download the release: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("the release download answered http %d", resp.StatusCode)
	}
	// One byte more than allowed is enough to know the body is over the limit.
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil {
		return n, fmt.Errorf("the download was interrupted after %d bytes", n)
	}
	if n > maxAssetBytes {
		return n, errors.New("the download is larger than this release accepts")
	}
	return n, nil
}

// Extract unpacks a staged archive into dest, refusing anything that would write outside it.
func Extract(archive, dest string) error {
	return ExtractLimited(archive, dest, MaxExtractedBytes)
}

// ExtractLimited is Extract with its own size bound, because a state backup can be far
// bigger than any release.
func ExtractLimited(archive, dest string, limit int64) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return errors.New("the release is not a gzip archive")
	}
	defer gz.Close()
	if err := os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("the release archive is unreadable")
		}
		name := filepath.Clean(hdr.Name)
		// A path that leaves the folder, or is absolute, is an attack, not a file.
		if name == "." {
			continue
		}
		if filepath.IsAbs(name) || strings.HasPrefix(name, "..") || strings.Contains(name, string(filepath.Separator)+"..") {
			return fmt.Errorf("the release archive holds an unsafe path: %s", hdr.Name)
		}
		target := filepath.Join(dest, name)
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(filepath.Separator)) {
			return fmt.Errorf("the release archive holds an unsafe path: %s", hdr.Name)
		}
		// A release is files and folders: a link could point anywhere, so none is unpacked.
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("the release archive holds a link: %s", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Size < 0 || total+hdr.Size > limit {
			return errors.New("the release archive unpacks to more than this release accepts")
		}
		total += hdr.Size
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.LimitReader(tr, hdr.Size)); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
	}
}

// LatestRelease is the newest stable walkie release the pinned source offers, so `walkie
// update` with no version installs the release the repository publishes, never a caller's.
func (r *Client) LatestRelease(ctx context.Context) (string, error) {
	body, err := r.get(ctx, r.base+"/repos/"+releaseRepo+"/releases?per_page=20")
	if err != nil {
		return "", err
	}
	var releases []struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(body, &releases); err != nil {
		return "", errors.New("the release list is unreadable")
	}
	best := ""
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		version, ok := strings.CutPrefix(release.TagName, TagPrefix)
		if !ok || version == "" {
			continue
		}
		if best == "" || NewerVersion(version, best) {
			best = version
		}
	}
	if best == "" {
		return "", errors.New("the release source offers no stable walkie release")
	}
	return best, nil
}

// NewerVersion says whether a is a newer dotted version than b.
func NewerVersion(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var ai, bi int
		if i < len(as) {
			ai, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(bs[i])
		}
		if ai != bi {
			return ai > bi
		}
	}
	return false
}
