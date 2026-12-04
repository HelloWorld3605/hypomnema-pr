// Package release reads a Hypomnema release the way the install script does (nodeapi/install.sh.tmpl): a manifest
// for one platform names a version, a URL and a SHA-256, and a download is kept only when it has that hash. The node
// updates itself with it (issue #69, after Nezha's agent) and so does the control plane (issue #279, after Beszel's
// `update`, internal/ghupdate/ghupdate.go).
package release

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxManifestBytes = 4 << 10
	// MaxBinaryBytes is the largest download kept.
	MaxBinaryBytes = 256 << 20
)

var (
	version   = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)
	described = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)-\d+-g[0-9a-f]+$`)
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

	// retryWaits are the waits before the second and the third try of a request answered with a status that is not
	// an HTTP status (issue #1628).
	retryWaits = []time.Duration{2 * time.Second, 5 * time.Second}
)

// Manifest is a release's manifest for one platform.
type Manifest struct {
	Version string
	URL     string
	SHA256  string
}

// IsRelease says whether v is a released version, vX.Y.Z, not a build of a commit.
func IsRelease(v string) bool { return version.MatchString(v) }

// AllowedURL is the install script's rule: https, or plain http for a release mirror on this machine.
func AllowedURL(url string) bool {
	return strings.HasPrefix(url, "https://") ||
		strings.HasPrefix(url, "http://127.0.0.1:") || strings.HasPrefix(url, "http://localhost:")
}

// Newer says whether the release a is newer than b. b is a release, or a build of a commit as `git describe` names
// it (vX.Y.Z-N-gHASH), which comes after vX.Y.Z: a release is newer than it only from the next version on. Anything
// else is never older than a release.
func Newer(a, b string) bool {
	pa := version.FindStringSubmatch(a)
	if pa == nil {
		return false
	}

	pb := version.FindStringSubmatch(b)
	if pb == nil {
		pb = described.FindStringSubmatch(b)
	}

	if pb == nil {
		return false
	}

	for i := 1; i <= 3; i++ {
		na, _ := strconv.Atoi(pa[i])
		nb, _ := strconv.Atoi(pb[i])

		if na != nb {
			return na > nb
		}
	}

	// The same version: a release is not newer than itself or than a commit after it.
	return false
}

// get asks for rawURL and returns its answer when its status is 200. An answer whose status is not an HTTP status, as
// GitHub's asset host answers 618 to a signed link that has expired, is asked again from rawURL after each of
// retryWaits; every other status is an error at once (issue #1628, after Memry PR 1623 and mise PR 16283). A status
// error names the tries and records each redirect hop, never a URL, a query or a token; transport errors strip any
// query, fragment or userinfo from the URL (issue #1641).
func get(ctx context.Context, client *http.Client, rawURL string) (*http.Response, error) {
	if !AllowedURL(rawURL) {
		return nil, fmt.Errorf("release URL %q is not https", redactURL(rawURL))
	}

	if client == nil {
		client = http.DefaultClient
	}

	var tries []string

	for try := 1; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, fmt.Errorf("building the request for %s: %w", redactURL(rawURL), sanitizeURLError(err))
		}

		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("fetching %s: %w", redactURL(rawURL), sanitizeURLError(err))
		}

		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}

		_ = resp.Body.Close()

		tries = append(tries, fmt.Sprintf("try %d: %s", try, hops(resp)))
		failed := fmt.Errorf("fetching %s: status %d, %s (%s)",
			named(req), resp.StatusCode, count(try, "try", "tries"), strings.Join(tries, "; "))

		if (resp.StatusCode >= 100 && resp.StatusCode <= 599) || try > len(retryWaits) {
			return nil, failed
		}

		if err := wait(ctx, retryWaits[try-1]); err != nil {
			return nil, fmt.Errorf("%w; stopped waiting to ask again: %w", failed, err)
		}
	}
}

// wait waits for d, or until ctx is done.
func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// named names what req asks for, its file and its host, without the rest of its URL.
func named(req *http.Request) string {
	return path.Base(req.URL.Path) + " from " + req.URL.Host
}

// redactURL strips query parameters, fragments, and userinfo from a URL so signed asset links never reach an error
// message or log (issue #1641).
func redactURL(raw string) string {
	if raw == "" {
		return ""
	}

	if u, err := url.Parse(raw); err == nil {
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		u.RawFragment = ""

		return u.String()
	}

	// If parsing failed (e.g. an invalid percent-escape in the query), cut off query/fragment and try again.
	clean, _, _ := strings.Cut(raw, "#")
	clean, _, _ = strings.Cut(clean, "?")

	if u, err := url.Parse(clean); err == nil {
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		u.RawFragment = ""

		return u.String()
	}

	return "<redacted URL>"
}

// sanitizeURLError rebuilds any *url.Error in err with its URL redacted so Go's net/http transport errors do not
// leak signed redirect links (issue #1641).
func sanitizeURLError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}

	return &url.Error{
		Op:  urlErr.Op,
		URL: redactURL(urlErr.URL),
		Err: sanitizeURLError(urlErr.Err),
	}
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return strconv.Itoa(n) + " " + many
}

// hops records each answer that led to resp, resp's last: the host that gave it, its status, the headers that say
// whether a cache gave it, and, for a signed link, the seconds its token had left when the host answered.
func hops(resp *http.Response) string {
	// The client closed the body of each redirect, and the caller resp's; only their headers are read.
	var parts []string
	for r := resp; r != nil && r.Request != nil; r = r.Request.Response {
		part := fmt.Sprintf("%s %d date=%q age=%q cache-control=%q x-cache=%q", r.Request.URL.Host, r.StatusCode,
			r.Header.Get("Date"), r.Header.Get("Age"), r.Header.Get("Cache-Control"), r.Header.Get("X-Cache"))

		if left, ok := linkLeft(r); ok {
			part += fmt.Sprintf(" link-left=%ds", left)
		}

		parts = append(parts, part)
	}

	slices.Reverse(parts)

	return strings.Join(parts, ", ")
}

// linkLeft is the seconds the signed link r answered had left when r was given, by the exp of the link's jwt and
// r's Date, or this machine's clock when r has none. ok is false when the link carries no such token.
func linkLeft(r *http.Response) (int64, bool) {
	parts := strings.Split(r.Request.URL.Query().Get("jwt"), ".")
	if len(parts) != 3 {
		return 0, false
	}

	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0, false
	}

	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == nil {
		return 0, false
	}

	at, err := http.ParseTime(r.Header.Get("Date"))
	if err != nil {
		at = time.Now()
	}

	return int64(*claims.Exp) - at.Unix(), true
}

// ReadManifest reads a release manifest: three lines, each exactly once, version=, url= and sha256=, as the install
// script requires.
func ReadManifest(ctx context.Context, client *http.Client, url string) (Manifest, error) {
	resp, err := get(ctx, client, url)
	if err != nil {
		return Manifest{}, err
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	var (
		m    Manifest
		seen = map[string]int{}
	)

	scanner := bufio.NewScanner(io.LimitReader(resp.Body, maxManifestBytes))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return Manifest{}, errors.New("the release manifest has a line that is not understood")
		}

		seen[key]++

		switch key {
		case "version":
			m.Version = value
		case "url":
			m.URL = value
		case "sha256":
			m.SHA256 = value
		default:
			return Manifest{}, errors.New("the release manifest has a line that is not understood")
		}
	}

	if err := scanner.Err(); err != nil {
		return Manifest{}, fmt.Errorf("reading the release manifest: %w", sanitizeURLError(err))
	}

	switch {
	case seen["version"] != 1 || seen["url"] != 1 || seen["sha256"] != 1:
		return Manifest{}, errors.New("the release manifest must name exactly one version, url and sha256")
	case !IsRelease(m.Version):
		return Manifest{}, fmt.Errorf("the release manifest's version %q is not a release", m.Version)
	case !hexSHA256.MatchString(m.SHA256):
		return Manifest{}, errors.New("the release manifest's sha256 is not 64 lower-case hex characters")
	case !AllowedURL(m.URL):
		return Manifest{}, errors.New("the release manifest's url is not allowed")
	}

	return m, nil
}

// Download writes the release's binary to path as an owner-only executable, and fails unless it has the manifest's
// hash.
func Download(ctx context.Context, client *http.Client, m Manifest, path string) error {
	resp, err := get(ctx, client, m.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700) //nolint:gosec // an executable, owner-only
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	sum := sha256.New()

	n, err := io.Copy(io.MultiWriter(out, sum), io.LimitReader(resp.Body, MaxBinaryBytes+1))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("downloading %s: %w", redactURL(m.URL), sanitizeURLError(err))
	}

	if n > MaxBinaryBytes {
		return fmt.Errorf("the download from %s is larger than %d bytes", redactURL(m.URL), MaxBinaryBytes)
	}

	if got := hex.EncodeToString(sum.Sum(nil)); got != m.SHA256 {
		return fmt.Errorf("the download's SHA-256 is %s, not the manifest's %s", got, m.SHA256)
	}

	return nil
}

// Reported is the version a binary reports with `<binary> version`.
func Reported(ctx context.Context, path string) (string, error) {
	// A binary just downloaded, whose hash was checked.
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return "", fmt.Errorf("running %s version: %w", path, err)
	}

	return strings.TrimSpace(string(out)), nil
}
