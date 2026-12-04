package e2e

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #1867): the gateway asks a node for an Antigravity turn. The control plane opens an agy stream on
// the node's socket, the node's daemon presents it, runs the turn with its agy (here the scripted one of
// internal/node/agy's tests), and the turn's text and its end come back to the control plane. The account's token
// pair is written into the account's own home on the node.
func TestAnAgyTurnRunsOnTheNodeThroughItsDaemon(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agy")
	//nolint:gosec // The test's own scripted agy.
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../node/agy/testdata/fakeagy").CombinedOutput()
	require.NoError(t, err, string(out))

	t.Setenv("FAKE_AGY_MODE", "hello")

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	logger := slog.New(slog.DiscardHandler)
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	mux := http.NewServeMux()
	nodes := nodeapi.New(svc, logger)
	nodes.Register(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	n, token, err := svc.AddNode(t.Context(), "agy-node", 1)
	require.NoError(t, err)

	state, err := statedb.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)

	home := t.TempDir()
	turns := agy.NewService(home, func() (string, error) { return bin, nil }, logger)
	t.Cleanup(turns.Close)

	d := daemon.New(daemon.Config{
		URL: srv.URL, Token: token, WorktreeRoot: "/srv/wt", Version: "test", Agy: turns,
	}, state, newFakeRunner(), logger)

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() { done <- d.Run(ctx) }()

	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Logf("the node stopped: %v", err)
		}

		_ = state.Close()
	})

	require.Eventually(t, func() bool { return nodes.Online(n.ID) }, 10*time.Second, 20*time.Millisecond)

	stream, err := nodes.OpenAgy(t.Context(), n.ID)
	require.NoError(t, err)
	defer stream.Close()

	require.NoError(t, stream.Send(t.Context(), nodeproto.AgyRequest{
		Kind: nodeproto.AgyTurn, AccountID: "acc_1", Model: "gemini-3.8-flash-high",
		Credentials: nodeproto.AgyCredentials{AccessToken: "a", RefreshToken: "r", Expiry: time.Now().Add(time.Hour)},
		Body:        json.RawMessage(`{"model":"flash","messages":[{"role":"user","content":"hi"}]}`),
	}))

	var text string

	for {
		ev, err := stream.Next(t.Context())
		require.NoError(t, err)

		if ev.Kind == nodeproto.AgyText {
			text += ev.Text

			continue
		}

		require.Equal(t, nodeproto.AgyDone, ev.Kind, "%+v", ev.Error)

		break
	}

	assert.Equal(t, "Hello world", text)

	token2, err := os.ReadFile( //nolint:gosec // the test's own folder
		filepath.Join(home, "acc_1", ".gemini", "antigravity-cli", "antigravity-oauth-token"))
	require.NoError(t, err)
	assert.Contains(t, string(token2), `"refresh_token":"r"`)
}
