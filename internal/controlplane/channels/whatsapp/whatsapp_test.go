package whatsapp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owner names a person by their number as people write it; the Channel knows them by WhatsApp's id of it.
func TestAPersonIsNamedByTheirNumber(t *testing.T) {
	t.Parallel()

	for _, who := range []string{"+1 555 010 0002", "1-555-010-0002", "(1) 555.010.0002", "15550100002@s.whatsapp.net"} {
		id, err := PersonOf(who)
		require.NoError(t, err, who)
		assert.Equal(t, "15550100002@s.whatsapp.net", id, who)
		assert.Equal(t, "+15550100002", NumberOf(id))
	}

	for _, who := range []string{"", "someone@example.com", "+1 555", "120363000000000001@g.us"} {
		_, err := PersonOf(who)
		require.Error(t, err, who)
	}

	assert.Equal(t, "+15550100000", NumberOf("15550100000.0:7@s.whatsapp.net"), "a device is its number")
}

// A Bot's Markdown is written in WhatsApp's marks, code left as it is (Hermes' format_message).
func TestABotsMarkdownIsWrittenInWhatsAppsMarks(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "*Plan*\n*bold*, *also*, ~gone~, docs (https://example.com) and `**kept**`\n```\n**kept**\n```",
		formatted("## Plan\n**bold**, __also__, ~~gone~~, [docs](https://example.com) and `**kept**`\n"+
			"```\n**kept**\n```"))
}
