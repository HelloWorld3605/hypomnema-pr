package opencodefree_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/opencodefree"
)

var now = time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)

// sent is a request body as OpenCode receives it.
type sent struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	} `json:"tools"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Temperature float64 `json:"temperature"`
}

func decode(t *testing.T, body []byte) sent {
	t.Helper()

	var out sent
	require.NoError(t, json.Unmarshal(body, &out))

	return out
}

// cliToolNames are the CLI's tools in OmniRoute's order (opencodeCliPrompt.ts OPENCODE_CLI_TOOLS).
var cliToolNames = []string{
	"bash", "edit", "glob", "grep", "read", "skill", "task", "todowrite", "webfetch", "websearch", "write",
}

// Scenario: issue #1706, decision 3. A caller's JSON request with its own system message and its own tool, one named
// read as the CLI's, reaches OpenCode as the CLI's request: the CLI's prompt first, for this model and day, the
// caller's messages after it, the caller's tools first and in their shape, every other CLI tool after them, a
// stream with its usage, the model as OpenCode names it, the rest as the caller sent it.
func TestTheBodyIsTheCLIsRequestAroundTheCallersOwn(t *testing.T) {
	t.Parallel()

	raw := `{"model":"opencode-free/hy4-flash-free","temperature":0.2,"stream":false,
		"messages":[{"role":"system","content":"You answer in French."},{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}},
		         {"type":"function","function":{"name":"read","description":"the caller's read","parameters":{}}}]}`

	body, injected, err := opencodefree.Body([]byte(raw), "hy4-flash-free", now)
	require.NoError(t, err)

	got := decode(t, body)
	assert.Equal(t, "hy4-flash-free", got.Model)
	assert.True(t, got.Stream, "the free tier answers only a stream")
	assert.True(t, got.StreamOptions.IncludeUsage)
	assert.InDelta(t, 0.2, got.Temperature, 1e-9, "the caller's fields stay")

	require.Len(t, got.Messages, 3)
	assert.Equal(t, "system", got.Messages[0].Role)
	assert.Equal(t, opencodefree.Prompt("hy4-flash-free", now), got.Messages[0].Content)
	assert.True(t, strings.HasPrefix(got.Messages[0].Content, "You are opencode, an interactive CLI tool"))
	assert.Contains(t, got.Messages[0].Content, "You are powered by the model named hy4-flash-free. "+
		"The exact model ID is opencode/hy4-flash-free")
	assert.Contains(t, got.Messages[0].Content, "Today's date: Wed Dec 02 2026")
	assert.Equal(t, []string{"system", "user"}, []string{got.Messages[1].Role, got.Messages[2].Role})
	assert.Equal(t, "You answer in French.", got.Messages[1].Content, "the caller's system message follows")

	var names []string
	for _, tool := range got.Tools {
		names = append(names, tool.Function.Name)
	}

	assert.Equal(t, append([]string{"lookup", "read"}, without(cliToolNames, "read")...), names)
	assert.Equal(t, "the caller's read", got.Tools[1].Function.Description, "the caller's own read is kept")
	assert.Equal(t, without(cliToolNames, "read"), injected, "only what the caller did not declare is injected")
	assert.Contains(t, string(got.Tools[2].Function.Parameters), `"command"`, "the CLI's own schema, not a stub")
}

// Scenario: issue #1706, decision 3. A request that already starts with the CLI's prompt does not get it twice, and
// a request with no tools gets them all.
func TestTheBodyDoesNotRepeatThePromptAndInjectsEveryTool(t *testing.T) {
	t.Parallel()

	first, _, err := opencodefree.Body([]byte(`{"messages":[{"role":"user","content":"hi"}]}`), "iceman-free", now)
	require.NoError(t, err)

	again, injected, err := opencodefree.Body(first, "iceman-free", now)
	require.NoError(t, err)

	got := decode(t, again)
	require.Len(t, got.Messages, 2)
	assert.Equal(t, "system", got.Messages[0].Role)
	assert.Len(t, got.Tools, len(cliToolNames), "the tools are declared once")
	assert.Empty(t, injected, "every CLI tool was declared already")

	_, injected, err = opencodefree.Body([]byte(`{"messages":[]}`), "iceman-free", now)
	require.NoError(t, err)
	assert.Equal(t, cliToolNames, injected)
}

// Scenario: a body the contract cannot be laid over is the caller's to fix.
func TestTheBodyRefusesWhatIsNoChatRequest(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{`[]`, `{"model":"m"}`, `{"messages":{}}`, `{"messages":[],"tools":{}}`} {
		_, _, err := opencodefree.Body([]byte(raw), "m", now)
		assert.Error(t, err, raw)
	}
}

func without(list []string, name string) []string {
	var out []string

	for _, item := range list {
		if item != name {
			out = append(out, item)
		}
	}

	return out
}
