package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #919): a node that keeps its own copies of the agent CLIs says so at hello, so that the control
// plane names Claude Code and Codex, a whole package and a SHA-512 only to a node that knows them; an older node,
// and a check of an install, say nothing and are not told.
func TestANodeSaysItKeepsTheAgentCLIs(t *testing.T) {
	t.Parallel()

	said := func(install func(context.Context, nodeproto.Tool) nodeproto.ToolState) bool {
		t.Helper()

		var hello nodeproto.HelloRequest

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&hello))
			_ = json.NewEncoder(w).Encode(nodeproto.HelloResponse{NodeID: "nod_1"})
		}))
		defer srv.Close()

		_, err := New(Config{URL: srv.URL, Token: "t", InstallTool: install}, nil, nil, nil).hello(t.Context(), nil, nil)
		require.NoError(t, err)

		return hello.ManagedCLIs
	}

	assert.True(t, said(func(_ context.Context, tool nodeproto.Tool) nodeproto.ToolState { return Installed(tool, nil) }))
	assert.False(t, said(nil), "a node that installs nothing")
}
