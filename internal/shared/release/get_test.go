package release_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/release"
)

const manifestBody = "version=v0.9.155\nurl=https://example.com/hypomnema\n" +
	"sha256=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

var answeredAt = time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)

// fakeJWT is a token whose payload says it expired two minutes before the asset host's answer, as GitHub's signed
// release links carry one (issue #1628).
func fakeJWT(exp time.Time) string {
	part := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

	return part(`{"alg":"HS256","typ":"JWT"}`) + "." + part(fmt.Sprintf(`{"exp":%d}`, exp.Unix())) +
		".c2VjcmV0LXNpZ25hdHVyZQ"
}

// releaseServer answers as GitHub does for releases/latest/download/<file>: a redirect to a signed link on another
// path, whose answer is statuses[n] for the nth request, then 200 with the manifest once they are used up. It counts
// the requests to the first URL.
type releaseServer struct {
	*httptest.Server

	first    atomic.Int32
	asked    atomic.Int32
	statuses []int
	jwt      string
}

func newReleaseServer(t *testing.T, statuses ...int) *releaseServer {
	t.Helper()

	s := &releaseServer{statuses: statuses, jwt: fakeJWT(answeredAt.Add(-2 * time.Minute))}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", answeredAt.Format(http.TimeFormat))

		if r.URL.Path == "/latest/download/controlplane-linux-amd64.txt" {
			s.first.Add(1)
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Cache", "HIT")
			w.Header().Set("Age", "7200")
			http.Redirect(w, r, "/assets/controlplane-linux-amd64.txt?sig=SECRETSIG&jwt="+s.jwt, http.StatusFound)

			return
		}

		n := int(s.asked.Add(1)) - 1
		if n < len(s.statuses) {
			w.WriteHeader(s.statuses[n])

			return
		}

		_, _ = w.Write([]byte(manifestBody))
	}))
	t.Cleanup(s.Close)

	return s
}

func (s *releaseServer) manifestURL() string {
	return s.URL + "/latest/download/controlplane-linux-amd64.txt"
}

// A status that is not an HTTP status, as GitHub's asset host answers 618 for an expired link, is asked again from the
// first URL (Memry PR 1623, mise PR 16283).
func TestReadManifestAsksAgainAfter618(t *testing.T) {
	release.SetRetryWaits(t, time.Millisecond, time.Millisecond)
	s := newReleaseServer(t, 618)

	m, err := release.ReadManifest(t.Context(), s.Client(), s.manifestURL())

	require.NoError(t, err)
	assert.Equal(t, "v0.9.155", m.Version)
	assert.Equal(t, int32(2), s.first.Load(), "the second try starts again from the first URL")
}

func TestReadManifestGivesUpAfterThreeTries618(t *testing.T) {
	release.SetRetryWaits(t, time.Millisecond, time.Millisecond)
	s := newReleaseServer(t, 618, 618, 618, 618)

	_, err := release.ReadManifest(t.Context(), s.Client(), s.manifestURL())

	require.Error(t, err)
	assert.Equal(t, int32(3), s.first.Load())
	assert.Contains(t, err.Error(), "status 618, 3 tries")
}

// The error records each hop of each try, with how long the signed link had left, and never the link or its token.
func TestErrorOf618HasNoLinkAndNoToken(t *testing.T) {
	release.SetRetryWaits(t, time.Millisecond, time.Millisecond)
	s := newReleaseServer(t, 618, 618, 618)

	_, err := release.ReadManifest(t.Context(), s.Client(), s.manifestURL())

	require.Error(t, err)

	msg := err.Error()
	for _, secret := range append([]string{"SECRETSIG", "sig=", "jwt", "?", "/assets", "/latest", "http"},
		strings.Split(s.jwt, ".")...) {
		assert.NotContains(t, msg, secret)
	}

	host := strings.TrimPrefix(s.URL, "http://")
	date := answeredAt.Format(http.TimeFormat)
	assert.Contains(t, msg, "controlplane-linux-amd64.txt from "+host)
	assert.Contains(t, msg, fmt.Sprintf(`try 3: %s 302 date=%q age="7200" cache-control="no-cache" x-cache="HIT"`,
		host, date))
	assert.Contains(t, msg, fmt.Sprintf(`%s 618 date=%q age="" cache-control="" x-cache="" link-left=-120s`,
		host, date))
	assert.Equal(t, 3, strings.Count(msg, "link-left=-120s"), msg)
}

// Every HTTP status is answered as before: one request, and its error.
func TestReadManifestDoesNotRetryOtherStatuses(t *testing.T) {
	release.SetRetryWaits(t, time.Millisecond, time.Millisecond)

	for _, status := range []int{
		http.StatusNotFound, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := newReleaseServer(t, status, status, status)

			_, err := release.ReadManifest(t.Context(), s.Client(), s.manifestURL())

			require.Error(t, err)
			assert.Equal(t, int32(1), s.first.Load())
			assert.Contains(t, err.Error(), fmt.Sprintf("status %d, 1 try", status))
		})
	}
}

func TestReadManifestStopsWaitingWhenCanceled(t *testing.T) {
	release.SetRetryWaits(t, time.Hour, time.Hour)
	s := newReleaseServer(t, 618, 618, 618)

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for s.asked.Load() == 0 {
			time.Sleep(time.Millisecond)
		}

		cancel()
	}()

	done := make(chan error, 1)
	go func() {
		_, err := release.ReadManifest(ctx, s.Client(), s.manifestURL())
		done <- err
	}()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), s.first.Load())
	case <-time.After(10 * time.Second):
		t.Fatal("ReadManifest still waits after its context was canceled")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// When a transport error happens after following a redirect to a signed asset URL, the returned error strips the query
// and fragment from Go's *url.Error while keeping scheme, host, path and the underlying error (issue #1641).
func TestTransportErrorAfterRedirectStripsSignedQuery(t *testing.T) {
	t.Parallel()

	jwt := fakeJWT(answeredAt.Add(time.Minute))
	transportErr := errors.New("connection reset by peer")

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/assets/controlplane-linux-amd64.txt?sig=SECRETSIG&jwt="+jwt+"#secretfrag",
			http.StatusFound)
	}))
	t.Cleanup(s.Close)

	base := s.Client().Transport
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/assets/controlplane-linux-amd64.txt" {
				return nil, transportErr
			}

			return base.RoundTrip(r)
		}),
	}

	_, err := release.ReadManifest(t.Context(), client, s.URL+"/latest/download/controlplane-linux-amd64.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, transportErr)

	var urlErr *url.Error
	require.ErrorAs(t, err, &urlErr)
	assert.Equal(t, s.URL+"/assets/controlplane-linux-amd64.txt", urlErr.URL)

	msg := err.Error()
	assert.Contains(t, msg, s.URL+"/assets/controlplane-linux-amd64.txt")

	for _, secret := range append([]string{"SECRETSIG", "sig=", "jwt", "?", "secretfrag", "#"},
		strings.Split(jwt, ".")...) {
		assert.NotContains(t, msg, secret)
	}
}

// Download also strips signed query strings, fragments, and userinfo from both transport errors and direct URL errors.
func TestDownloadErrorsStripSignedURLParts(t *testing.T) {
	t.Parallel()

	jwt := fakeJWT(answeredAt.Add(time.Minute))
	secrets := append([]string{"SECRETSIG", "MANIFESTSECRET", "secretpass", "sig=", "jwt", "?"},
		strings.Split(jwt, ".")...)

	t.Run("transport error after redirect", func(t *testing.T) {
		t.Parallel()

		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/latest/download/hypomnema" {
				http.Redirect(w, r, "/assets/hypomnema?sig=SECRETSIG&jwt="+jwt, http.StatusFound)

				return
			}

			// Drop the TCP connection on the redirected signed asset request to trigger a real transport error.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("response writer does not support hijacking")

				return
			}

			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		t.Cleanup(s.Close)

		m := release.Manifest{
			Version: "v0.9.155",
			URL:     s.URL + "/latest/download/hypomnema?token=MANIFESTSECRET",
			SHA256:  strings.Repeat("a", 64),
		}

		err := release.Download(t.Context(), s.Client(), m, filepath.Join(t.TempDir(), "hypomnema"))

		require.Error(t, err)

		msg := err.Error()
		assert.Contains(t, msg, s.URL+"/assets/hypomnema")

		for _, secret := range secrets {
			assert.NotContains(t, msg, secret)
		}
	})

	t.Run("body read error", func(t *testing.T) {
		t.Parallel()

		bodyErr := io.ErrUnexpectedEOF
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(errReader{err: bodyErr}),
				}, nil
			}),
		}

		m := release.Manifest{
			Version: "v0.9.155",
			URL:     "https://user:secretpass@example.com/assets/hypomnema?sig=SECRETSIG&jwt=" + jwt,
			SHA256:  strings.Repeat("a", 64),
		}

		err := release.Download(t.Context(), client, m, filepath.Join(t.TempDir(), "hypomnema"))

		require.Error(t, err)
		require.ErrorIs(t, err, bodyErr)

		msg := err.Error()
		assert.Contains(t, msg, "https://example.com/assets/hypomnema")

		for _, secret := range secrets {
			assert.NotContains(t, msg, secret)
		}
	})

	t.Run("disallowed scheme URL", func(t *testing.T) {
		t.Parallel()

		m := release.Manifest{
			Version: "v0.9.155",
			URL:     "http://example.com/assets/hypomnema?sig=SECRETSIG&jwt=" + jwt,
			SHA256:  strings.Repeat("a", 64),
		}

		err := release.Download(t.Context(), http.DefaultClient, m, filepath.Join(t.TempDir(), "hypomnema"))

		require.Error(t, err)

		msg := err.Error()
		assert.Contains(t, msg, "http://example.com/assets/hypomnema")

		for _, secret := range secrets {
			assert.NotContains(t, msg, secret)
		}
	})

	t.Run("unparseable signed URL in nested url.Error", func(t *testing.T) {
		t.Parallel()

		innerErr := errors.New("tls handshake timeout")
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, &url.Error{
					Op:  "Get",
					URL: "https://user:secretpass@example.com/assets/hypomnema?sig=%ZZSECRETSIG&jwt=" + jwt,
					Err: innerErr,
				}
			}),
		}

		_, err := release.ReadManifest(t.Context(), client, "https://example.com/latest/download/manifest.txt")

		require.Error(t, err)
		require.ErrorIs(t, err, innerErr)

		msg := err.Error()
		assert.Contains(t, msg, "https://example.com/assets/hypomnema")

		for _, secret := range secrets {
			assert.NotContains(t, msg, secret)
		}
	})
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
