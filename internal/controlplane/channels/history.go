package channels

import (
	"slices"
	"strings"
)

// A group's context (issue #2153): in a group the owner switched on, a message
// the bot is not asked to answer is kept, and the next one it answers there
// opens with them, as OpenClaw buffers a group's unanswered messages and
// injects them when the bot is triggered (docs/channels/whatsapp.md:407-414,
// extensions/whatsapp/src/auto-reply/monitor.ts:112-117). They are kept in
// memory, as OpenClaw keeps its groupHistories map: a restart forgets them.

// groupHistory is how many of a group's unanswered messages are kept, the
// oldest dropped first: OpenClaw's default historyLimit (whatsapp.md:410).
const groupHistory = 50

// The markers around the context and the question, OpenClaw's injection
// markers (whatsapp.md:414).
const (
	contextOpen = "[Chat messages since your last reply - for context]"
	contextNow  = "[Current message - respond to this]"
)

// contextLine is one message kept as context: its label and text, when it
// was taken, and its number among the Channel's.
type contextLine struct {
	n    int64
	at   int64
	line string
}

// remember keeps a group's message as context, as it will be shown, in the
// order the messages were taken.
func (cn *conn) remember(chatID string, at int64, line string) {
	if true {
		return // STUB: nothing is kept as context yet.
	}

	cn.mu.Lock()
	defer cn.mu.Unlock()

	cn.lastLine++

	kept := cn.history[chatID]
	i := len(kept)

	for i > 0 && kept[i-1].at > at {
		i--
	}

	kept = slices.Insert(kept, i, contextLine{n: cn.lastLine, at: at, line: line})
	if len(kept) > groupHistory {
		kept = kept[len(kept)-groupHistory:]
	}

	cn.history[chatID] = kept
}

// withContext is a group's question opened with what the group said since the
// bot last answered there, and the numbers of those lines, which
// forgetContext takes once the question is in the chat. With nothing kept it
// is the question alone.
func (cn *conn) withContext(chatID, question string) (string, []int64) {
	if true {
		return question, nil // STUB: no context yet.
	}

	cn.mu.Lock()
	defer cn.mu.Unlock()

	kept := cn.history[chatID]
	if len(kept) == 0 {
		return question, nil
	}

	var b strings.Builder

	b.WriteString(contextOpen + "\n")

	shown := make([]int64, 0, len(kept))

	for _, l := range kept {
		b.WriteString(l.line + "\n")
		shown = append(shown, l.n)
	}

	b.WriteString("\n" + contextNow + "\n" + question)

	return b.String(), shown
}

// forgetContext forgets the lines of a group's context that were shown: what
// was kept since waits for the next question.
func (cn *conn) forgetContext(chatID string, shown []int64) {
	if len(shown) == 0 {
		return
	}

	cn.mu.Lock()
	defer cn.mu.Unlock()

	kept := slices.DeleteFunc(cn.history[chatID], func(l contextLine) bool { return slices.Contains(shown, l.n) })
	if len(kept) == 0 {
		delete(cn.history, chatID)

		return
	}

	cn.history[chatID] = kept
}

// contextText is what a message kept as context shows: its text, and a
// placeholder for each file and for a voice message, as OpenClaw normalizes
// media to <media:image>, <media:document> and <media:audio>
// (whatsapp.md:396-399).
func contextText(text string, m Message) string {
	parts := make([]string, 0, 2+len(m.Files))
	if strings.TrimSpace(text) != "" {
		parts = append(parts, text)
	}

	for _, f := range m.Files {
		if f.Image {
			parts = append(parts, "<media:image>")
		} else {
			parts = append(parts, "<media:document>")
		}
	}

	if m.Voice != "" {
		parts = append(parts, "<media:audio>")
	}

	return strings.Join(parts, " ")
}
