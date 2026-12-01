package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #1625): a request its own client canceled is not a server failure. fail() logs it at DEBUG and
// answers nothing, as the client API does for a page that left (clientapi/errors.go writeError) and as Coder checks
// both the error and the request's context (coderd/exp_chats.go:224). A real error, or a cancel or deadline from
// inside the server while the request is still active, stays an ERROR with its 500; a conflict or a not-found keeps
// its 409.
func TestARequestItsClientCanceledIsNotLoggedAsAnError(t *testing.T) {
	t.Parallel()

	canceled := func() context.Context {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		return ctx
	}

	expired := func() context.Context {
		ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
		t.Cleanup(cancel)

		return ctx
	}

	cases := []struct {
		name  string
		ctx   func() context.Context
		err   error
		level string // "" is no line
		code  int
	}{
		{"the client canceled", canceled,
			fmt.Errorf("reading the live run of chat c1: %w", context.Canceled), "DEBUG", http.StatusOK},
		{"a real error while the client canceled", canceled,
			errors.New("reading the live run of chat c1: database disk image is malformed"), "ERROR",
			http.StatusInternalServerError},
		{"a cancel from inside on an active request", t.Context,
			fmt.Errorf("reading the live run of chat c1: %w", context.Canceled), "ERROR", http.StatusInternalServerError},
		{"a deadline from inside on an active request", t.Context,
			fmt.Errorf("reading the live run of chat c1: %w", context.DeadlineExceeded), "ERROR",
			http.StatusInternalServerError},
		{"the request's own deadline", expired,
			fmt.Errorf("reading the live run of chat c1: %w", context.DeadlineExceeded), "ERROR",
			http.StatusInternalServerError},
		{"a not-found while the client canceled", canceled,
			fmt.Errorf("chat c1: %w", orchestration.ErrNotFound), "", http.StatusConflict},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			s := New(nil, nil, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			req := httptest.NewRequestWithContext(tc.ctx(), http.MethodGet, "/agent/v1/chats", nil)
			rec := httptest.NewRecorder()

			s.fail(rec, req, tc.err)

			assert.Equal(t, tc.code, rec.Code)

			if tc.level == "" {
				assert.Empty(t, logs.String())

				return
			}

			var line map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &line), logs.String())
			assert.Equal(t, tc.level, line["level"])
			assert.Equal(t, "agentapi.failed", line["event"])
			assert.Equal(t, tc.err.Error(), line["error"])

			if tc.code == http.StatusOK {
				assert.Empty(t, rec.Body.String(), "nobody reads an answer to a client that left")
			} else {
				assert.Contains(t, rec.Body.String(), "the control plane could not answer")
			}
		})
	}
}
