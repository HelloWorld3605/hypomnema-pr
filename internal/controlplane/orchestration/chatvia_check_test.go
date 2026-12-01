package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewChatMessageCheckVia(t *testing.T) {
	t.Parallel()

	for _, via := range []ChatVia{"", ChatViaWeb, ChatViaAPI, ChatViaChannel} {
		require.NoError(t, NewChatMessage{Role: ChatOwner, Text: "hi", Via: via}.check("c"), "via %q", via)
	}

	err := NewChatMessage{Role: ChatOwner, Text: "hi", Via: "fax"}.check("c")
	require.ErrorIs(t, err, ErrInvalid, "an unknown source")

	err = NewChatMessage{Role: ChatCoordinator, Text: "hi", Via: ChatViaWeb}.check("c")
	assert.ErrorIs(t, err, ErrInvalid, "only a person's message has a source")
}
