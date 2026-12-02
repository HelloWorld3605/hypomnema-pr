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

// Scenario (issue #1608): a connecting node says the machine's boot ID, as the kubelet's node status carries
// NodeSystemInfo.BootID. A check of an install says none, and a node whose ID could not be read leaves the field out,
// so a control plane of any release reads the hello as before.
func TestAConnectingNodeSaysItsBootID(t *testing.T) {
	t.Parallel()

	said := func(boot string, check bool) (string, map[string]json.RawMessage) {
		t.Helper()

		var raw map[string]json.RawMessage

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&raw))
			_ = json.NewEncoder(w).Encode(nodeproto.HelloResponse{NodeID: "nod_1"})
		}))
		defer srv.Close()

		d := New(Config{URL: srv.URL, Token: "t", BootID: boot}, nil, nil, nil)
		if check {
			_, err := d.Hello(t.Context())
			require.NoError(t, err)
		} else {
			_, err := d.hello(t.Context(), []nodeproto.Claim{}, []string{})
			require.NoError(t, err)
		}

		var hello nodeproto.HelloRequest

		body, err := json.Marshal(raw)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &hello))

		return hello.BootID, raw
	}

	boot, _ := said("boot-1", false)
	assert.Equal(t, "boot-1", boot)

	_, raw := said("boot-1", true)
	assert.NotContains(t, raw, "boot_id", "an install check")

	_, raw = said("", false)
	assert.NotContains(t, raw, "boot_id", "an ID that could not be read")
}

// Scenario (issues #1548 and #1553, compatibility): a control plane of a later release answers the hello with fields
// this node does not know, such as asks_across_epochs; the node reads the rest of the answer as before.
func TestANodeReadsTheHelloAnswerOfALaterControlPlane(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"node_id":"nod_1","asks_across_epochs":true,"a_field_of_a_later_release":{"x":1}}`))
	}))
	defer srv.Close()

	resp, err := New(Config{URL: srv.URL, Token: "t"}, nil, nil, nil).hello(t.Context(), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "nod_1", resp.NodeID)
}

// Scenario (issues #1546 and #1548, N2 of the joint design): a node that reports a worker's exit only once it is
// confirmed says so at hello, so that a control plane takes its exit during a stop it could not confirm for the
// stop's end. A node of an earlier release leaves the field out and is read as not saying it.
func TestANodeSaysItConfirmsItsExits(t *testing.T) {
	t.Parallel()

	var raw map[string]json.RawMessage

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&raw))
		_ = json.NewEncoder(w).Encode(nodeproto.HelloResponse{NodeID: "nod_1"})
	}))
	defer srv.Close()

	_, err := New(Config{URL: srv.URL, Token: "t"}, nil, nil, nil).hello(t.Context(), []nodeproto.Claim{}, []string{})
	require.NoError(t, err)

	assert.JSONEq(t, "true", string(raw["confirms_exits"]))
}
