package zalo

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPhoto = "jpeg bytes"

type mediaTransport func(*http.Request) (*http.Response, error)

func (f mediaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func photoResponse(status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"image/jpeg"}},
		Body:       io.NopCloser(strings.NewReader(testPhoto)),
	}
}

func keptPhoto(t *testing.T, transport mediaTransport) (*account, mediaJob) {
	t.Helper()

	svc, err := open(t.Context(), filepath.Join(t.TempDir(), "zalo.db"), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, svc.Close()) })

	svc.http = &http.Client{Transport: transport}
	acc := svc.newAccount(func() {}, whoAmI{UID: "100"}, nil)
	job := mediaJob{account: acc.uid, chat: "u1", id: "photo1"}
	added, err := acc.keepMessage(t.Context(), incoming{
		ID: job.id, Chat: job.chat, From: job.chat, At: 1, Kind: "chat.photo",
		Media: &mediaOf{Type: "image", URL: "https://cdn.example.test/photo.jpg"},
	})
	require.NoError(t, err)
	require.True(t, added)

	return acc, job
}

func photoState(t *testing.T, a *account, job mediaJob) (path, reason string) {
	t.Helper()

	require.NoError(t, a.svc.mirror.db.QueryRowContext(t.Context(),
		`SELECT local_path, media_error FROM zl_messages WHERE account = ? AND chat_id = ? AND msg_id = ?`,
		job.account, job.chat, job.id).Scan(&path, &reason))

	return path, reason
}

func TestQueuedMediaRetriesAndRecordsFailures(t *testing.T) {
	retry := []time.Duration{0, 1500 * time.Millisecond, 4500 * time.Millisecond}
	cases := []struct {
		name         string
		status       int
		thenOK       bool
		transportErr error
		attempts     []time.Duration
		reason       string
	}{
		{name: "502 throughout", status: http.StatusBadGateway, attempts: retry, reason: "HTTP 502"},
		{name: "502 then success", status: http.StatusBadGateway, thenOK: true, attempts: retry[:2]},
		{name: "429 then success", status: http.StatusTooManyRequests, thenOK: true, attempts: retry[:2]},
		{name: "429 throughout", status: http.StatusTooManyRequests, attempts: retry},
		{name: "timeout throughout", transportErr: syscall.ETIMEDOUT, attempts: retry},
		{
			name: "unknown host", attempts: retry[:1], reason: "no such host",
			transportErr: &net.DNSError{Err: "no such host", Name: "cdn.example.test", IsNotFound: true},
		},
		{
			name: "temporary DNS failure", attempts: retry[:1],
			transportErr: &net.DNSError{Err: "server misbehaving", Name: "cdn.example.test", IsTemporary: true},
		},
		{
			name: "DNS timeout", attempts: retry,
			transportErr: &net.DNSError{Err: "i/o timeout", Name: "cdn.example.test", IsTimeout: true},
		},
		{name: "HTTP 202", status: http.StatusAccepted, attempts: retry[:1]},
		{
			name: "no IPv6 route", attempts: retry[:1],
			transportErr: &net.OpError{Op: "dial", Net: "tcp6", Err: syscall.EHOSTUNREACH},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var attempts []time.Duration
				acc, job := keptPhoto(t, func(*http.Request) (*http.Response, error) {
					attempts = append(attempts, time.Since(start))
					if tc.transportErr != nil {
						return nil, tc.transportErr
					}
					if tc.thenOK && len(attempts) > 1 {
						return photoResponse(http.StatusOK), nil
					}

					return photoResponse(tc.status), nil
				})

				acc.downloadQueued(t.Context(), job)

				assert.Equal(t, tc.attempts, attempts, "request times within the job")
				path, reason := photoState(t, acc, job)
				if tc.reason == "" {
					assert.Empty(t, reason)
				} else {
					assert.Contains(t, reason, tc.reason)
				}
				if tc.thenOK {
					require.NotEmpty(t, path)
					data, err := os.ReadFile(path) //nolint:gosec // The download wrote this path under the test's temporary directory.
					require.NoError(t, err)
					assert.Equal(t, testPhoto, string(data))
				} else {
					assert.Empty(t, path)
				}

				pending, err := acc.svc.mirror.pendingMedia(t.Context(), job.account, 0, 10)
				require.NoError(t, err)
				if tc.reason != "" || tc.thenOK {
					assert.Empty(t, pending)
				} else {
					require.Len(t, pending, 1)
					assert.Equal(t, job.id, pending[0].id)
				}
			})
		})
	}
}

func TestCancelQueuedMediaDuringRetryWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		acc, job := keptPhoto(t, func(*http.Request) (*http.Response, error) {
			attempts++
			return photoResponse(http.StatusBadGateway), nil
		})

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			acc.downloadQueued(ctx, job)
		}()

		synctest.Wait()
		assert.Equal(t, 1, attempts)
		select {
		case <-done:
			t.Error("the job ended before it could wait to retry")
		default:
		}
		canceledAt := time.Now()
		cancel()
		<-done

		assert.Equal(t, canceledAt, time.Now(), "canceling ends the wait immediately")
		assert.Equal(t, 1, attempts)
		path, reason := photoState(t, acc, job)
		assert.Empty(t, path)
		assert.Empty(t, reason)
	})
}

func TestMediaRetriesARecordedFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		status := http.StatusBadGateway
		requests := 0
		acc, job := keptPhoto(t, func(*http.Request) (*http.Response, error) {
			requests++
			return photoResponse(status), nil
		})

		acc.downloadQueued(t.Context(), job)
		_, reason := photoState(t, acc, job)
		assert.Contains(t, reason, "HTTP 502")

		status = http.StatusOK
		requests = 0
		got, err := acc.Media(t.Context(), job.chat, job.id)
		require.NoError(t, err)
		assert.Equal(t, 1, requests)

		path, reason := photoState(t, acc, job)
		assert.Equal(t, got.Path, path)
		assert.Empty(t, reason)
		data, err := os.ReadFile(path) //nolint:gosec // The download wrote this path under the test's temporary directory.
		require.NoError(t, err)
		assert.Equal(t, testPhoto, string(data))
	})
}
