package agenttool

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeSecret is a made-up value, no real credential.
const fakeSecret = "sk-fake-cli-0123456789" //nolint:gosec // G101: a made-up value

// secretAPI stands for the agent API's tools route: it answers the secret tools for the agent key "key".
func secretAPI(t *testing.T) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PathToolsCall || r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"no credential"}`))

			return
		}

		var (
			call BrowserCall
			args SecretReadArgs
		)

		if json.NewDecoder(r.Body).Decode(&call) != nil ||
			(call.Tool == ToolSecretRead && json.Unmarshal(call.Arguments, &args) != nil) {
			w.WriteHeader(http.StatusBadRequest)

			return
		}

		text := "vmap-llm-nonprod (generic: value)\n"
		isError := false

		if call.Tool == ToolSecretRead {
			text = fakeSecret
			if args.Name != "vmap-llm-nonprod" {
				text, isError = "no secret "+args.Name, true
			}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}}, "isError": isError,
		})
	}))
	t.Cleanup(srv.Close)

	return srv
}

// Scenario (issue #1785): a script lists the secrets, takes one's value on standard output for a pipe, or runs one
// command with it in that command's environment. The value is never an argument of the command, and the command
// does not get the agent's key. A secret that is not there fails the command with the tool's words.
func TestTheSecretCommandGivesAValueOnStdoutOrInOneCommandsEnvironment(t *testing.T) {
	t.Setenv(EnvKey, "the-agents-key")

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run a command with")
	}

	srv := secretAPI(t)
	client := SecretClient{URL: srv.URL, Key: "key"}

	var out bytes.Buffer

	require.NoError(t, client.Main(t.Context(), []string{"list"}, nil, &out, &out))
	assert.Equal(t, "vmap-llm-nonprod (generic: value)\n", out.String())

	out.Reset()
	require.NoError(t, client.Main(t.Context(), []string{"get", "vmap-llm-nonprod"}, nil, &out, &out))
	assert.Equal(t, fakeSecret, out.String(), "the value alone, for a pipe")

	out.Reset()
	require.NoError(t, client.Main(t.Context(), []string{
		"run", "vmap-llm-nonprod", "--env", "VMAP_KEY", "--",
		sh, "-c", `printf '%s|%s|%s' "$VMAP_KEY" "$*" "${` + EnvKey + `:-none}"`, "sh", "a", "b",
	}, nil, &out, &out))
	assert.Equal(t, fakeSecret+"|a b|none", out.String(), "in the environment, not the arguments or the agent's key")

	err = client.Main(t.Context(), []string{"run", "vmap-llm-nonprod", "--env", "K", "--", sh, "-c", "exit 3"},
		nil, &out, &out)

	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 3, exit.Code, "the command's own code")

	err = client.Main(t.Context(), []string{"get", "missing"}, nil, &out, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no secret missing")

	for _, wrong := range [][]string{
		{}, {"get"}, {"run", "vmap-llm-nonprod", "--", "true"}, {"run", "vmap-llm-nonprod", "--env", "1X", "--", "x"},
		{"get", "a", "b"}, {"list", "x"},
	} {
		err := client.Main(t.Context(), wrong, nil, &out, &out)
		require.Error(t, err, strings.Join(wrong, " "))
		assert.Contains(t, err.Error(), "usage:", strings.Join(wrong, " "))
	}

	err = SecretClient{URL: srv.URL, Key: "wrong"}.Main(t.Context(), []string{"list"}, nil, &out, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused")
}
