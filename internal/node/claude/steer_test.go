package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestSteeredUserLineBecomesNoticeItem(t *testing.T) {
	t.Parallel()

	raw := []byte(
		`{"type":"user","uuid":"msg_123","priority":"next","message":{"role":"user","content":"Focus on tests first."}}`,
	)
	items := itemsOf(raw)
	require.Len(t, items, 1)
	assert.Equal(t, nodeproto.ItemNotice, items[0].Kind)
	assert.Equal(t, "Focus on tests first.", items[0].Text)

	// Initial prompt without uuid is still omitted from transcript items.
	initial := []byte(`{"type":"user","message":{"role":"user","content":"Initial task spec."}}`)
	assert.Empty(t, itemsOf(initial))
}

func TestSteerRefusesAfterInputClosed(t *testing.T) {
	t.Parallel()

	tr := &turn{inputClosed: true}
	ok, reason := tr.Steer(t.Context(), nil, nodeproto.SteerMessage{ID: "msg_1", Body: "hello"})
	assert.False(t, ok)
	assert.Contains(t, reason, "closed")
}
