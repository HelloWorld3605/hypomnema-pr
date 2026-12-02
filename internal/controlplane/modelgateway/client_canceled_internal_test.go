package modelgateway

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
)

// Scenario (issue #1625): a request its own client canceled is not a server failure. internal(), which listModels
// answers a failed read with, logs it at DEBUG and answers nothing, as the gateway's own routes do for a client that
// left (web.go webFailed) and as Coder checks both the error and the request's context (coderd/exp_chats.go:224).
// A real error, or a cancel or deadline from inside the server while the request is still active, stays an ERROR
// with its 500.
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
		level string
		code  int
	}{
		{"the client canceled", canceled,
			fmt.Errorf("reading provider sol: %w", context.Canceled), "DEBUG", http.StatusOK},
		{"a real error while the client canceled", canceled,
			errors.New("reading provider sol: database disk image is malformed"), "ERROR", http.StatusInternalServerError},
		{"a cancel from inside on an active request", t.Context,
			fmt.Errorf("reading provider sol: %w", context.Canceled), "ERROR", http.StatusInternalServerError},
		{"a deadline from inside on an active request", t.Context,
			fmt.Errorf("reading provider sol: %w", context.DeadlineExceeded), "ERROR", http.StatusInternalServerError},
		{"the request's own deadline", expired,
			fmt.Errorf("reading provider sol: %w", context.DeadlineExceeded), "ERROR", http.StatusInternalServerError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			s := &Server{logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			req := httptest.NewRequestWithContext(tc.ctx(), http.MethodGet, "/v1/models", nil)
			rec := httptest.NewRecorder()

			s.internal(rec, req, "modelgateway.list_models_failed", tc.err)

			var line map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &line), logs.String())
			assert.Equal(t, tc.level, line["level"])
			assert.Equal(t, "modelgateway.list_models_failed", line["event"])
			assert.Equal(t, tc.err.Error(), line["error"])
			assert.Equal(t, tc.code, rec.Code)

			if tc.code == http.StatusOK {
				assert.Empty(t, rec.Body.String(), "nobody reads an answer to a client that left")
			} else {
				assert.Contains(t, rec.Body.String(), "internal_error")
			}
		})
	}
}
