package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node"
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

// Scenario (PR #2030 P1): an upgraded or minimal node has agy on PATH but no system `nc` (as on Ubuntu 24.04 nodes
// provisioned before firstboot installed netcat-openbsd). The real hypomnema-node binary must still serve an agy
// tool turn end-to-end when agy invokes `nc 127.0.0.1 <port>` to connect to the --ide-mcp-port bridge.
func TestAnAgyToolTurnRunsWithoutSystemNC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX PATH-isolated nc check")
	}

	binDir := t.TempDir()
	nodeBin := filepath.Join(t.TempDir(), "hypomnema-node")
	agyBin := filepath.Join(binDir, "agy")

	//nolint:gosec // The test's own binaries.
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", nodeBin, "../../cmd/hypomnema-node").CombinedOutput()
	require.NoError(t, err, string(out))

	//nolint:gosec // The test's own scripted agy.
	out, err = exec.CommandContext(t.Context(), "go", "build", "-o", agyBin,
		"../node/agy/testdata/fakeagy").CombinedOutput()
	require.NoError(t, err, string(out))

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

	n, token, err := svc.AddNode(t.Context(), "agy-no-nc", 1)
	require.NoError(t, err)

	nodeHome := t.TempDir()
	require.NoError(t, node.Configure(nodeHome, srv.URL, token, filepath.Join(nodeHome, "wt"), ""))

	runCtx, cancel := context.WithCancel(t.Context())
	//nolint:gosec // The test's own hypomnema-node binary.
	cmd := exec.CommandContext(runCtx, nodeBin, "run", "--home", nodeHome)
	cmd.Env = []string{
		"HOME=" + nodeHome,
		"PATH=" + binDir,
		"TMPDIR=" + t.TempDir(),
		"FAKE_AGY_MODE=exec-nc",
	}
	cmd.WaitDelay = 2 * time.Second

	var nodeOut lockedBuffer
	cmd.Stdout, cmd.Stderr = &nodeOut, &nodeOut
	require.NoError(t, cmd.Start())

	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	require.Eventually(t, func() bool { return nodes.Online(n.ID) }, 15*time.Second, 25*time.Millisecond,
		"node did not connect: %s", nodeOut.String())

	body, err := json.Marshal(map[string]any{
		"model":    "gemini-3.8-flash-high",
		"messages": []map[string]any{{"role": "user", "content": "weather?"}},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{
			"name": "get_weather", "parameters": map[string]any{"type": "object"},
		}}},
	})
	require.NoError(t, err)

	stream, err := nodes.OpenAgy(t.Context(), n.ID)
	require.NoError(t, err)
	defer stream.Close()

	require.NoError(t, stream.Send(t.Context(), nodeproto.AgyRequest{
		Kind: nodeproto.AgyTurn, AccountID: "acc_1", Model: "gemini-3.8-flash-high",
		Credentials: nodeproto.AgyCredentials{AccessToken: "a", RefreshToken: "r", Expiry: time.Now().Add(time.Hour)},
		Body:        body,
	}))

	var events []nodeproto.AgyEvent
	for {
		ev, err := stream.Next(t.Context())
		require.NoError(t, err)
		events = append(events, ev)

		if ev.Kind == nodeproto.AgyDone || ev.Kind == nodeproto.AgyFailed {
			break
		}
	}

	var errDetail string
	if len(events) > 0 && events[0].Error != nil {
		errDetail = fmt.Sprintf("firstError=%+v ", *events[0].Error)
	}

	require.Len(t, events, 2, "%sevents=%+v nodeLog=%s", errDetail, events, nodeOut.String())
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind)
	assert.Equal(t, "get_weather", events[0].ToolCall.Name)
	assert.JSONEq(t, `{"city":"Hanoi"}`, events[0].ToolCall.Arguments)
	assert.Equal(t, nodeproto.AgyDone, events[1].Kind)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}
