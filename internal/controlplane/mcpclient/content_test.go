package mcpclient

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentJSONRejectsOversizedContentBeforeMarshaling(t *testing.T) {
	t.Parallel()

	r := newRedactor(nil)

	cases := []struct {
		name string
		data map[string]any
	}{
		{
			name: "oversized resource text",
			data: map[string]any{
				"contents": []*mcp.ResourceContents{
					{URI: "docs://big", MIMEType: "text/plain", Text: strings.Repeat("a", maxContentBytes+1)},
				},
			},
		},
		{
			name: "oversized resource blob",
			data: map[string]any{
				"contents": []*mcp.ResourceContents{
					{URI: "docs://blob", MIMEType: "application/octet-stream", Blob: make([]byte, maxContentBytes)},
				},
			},
		},
		{
			name: "oversized prompt message text",
			data: map[string]any{
				"description": "big prompt",
				"messages": []*mcp.PromptMessage{
					{Role: "user", Content: &mcp.TextContent{Text: strings.Repeat("b", maxContentBytes+1)}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := r.contentJSON(tc.data)
			require.ErrorIs(t, err, errContentTooLarge)
			assert.Nil(t, got)
		})
	}
}

func TestCheckContentBudgetAllocatesNothingOnOversizedResource(t *testing.T) {
	// Not parallel: testing.AllocsPerRun requires sequential execution.
	r := newRedactor(nil)
	data := map[string]any{
		"contents": []*mcp.ResourceContents{
			{URI: "docs://huge", MIMEType: "text/plain", Text: strings.Repeat("x", 1<<20)},
		},
	}

	allocs := testing.AllocsPerRun(50, func() {
		_, err := r.contentJSON(data)
		if !errors.Is(err, errContentTooLarge) {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	assert.Zero(t, allocs, "oversized content must be rejected before json.Marshal allocates")
}

func TestCollectContentRejectsOversizedItemBeforeMarshaling(t *testing.T) {
	t.Parallel()

	_, err := collectContent(t.Context(), func(context.Context, string) ([]*mcp.Resource, string, error) {
		return []*mcp.Resource{
			{URI: "docs://big", Name: "big", Description: strings.Repeat("d", maxContentBytes+1)},
		}, "", nil
	})
	require.ErrorIs(t, err, errContentTooLarge)
}
