package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
)

// Scenario: the owner writes what the implementer keeps and what every agent
// knows about him. A worker of the implementer is offered both with its
// Task; it keeps a fact in its agent's memory, which the next worker is
// offered. A change over the limit is refused and changes nothing (issue #21).
// Each entry and note is offered after the day it was last written (issue
// #2176): the fact kept two days later carries its own day, the others keep
// theirs.
func TestAWorkerIsOfferedItsAgentsMemoryAndKeepsAFact(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	ctx := t.Context()

	_, err := w.s.Memories().SetAgentMemory(ctx, "implementer", "- Run the tests first.\n\nRun the tests first.\n")
	require.NoError(t, err)
	_, err = w.s.Memories().SetOwnerMemory(ctx, "The owner writes in Vietnamese.")
	require.NoError(t, err)

	w.tasks(NewTask{Ref: "a", Spec: "a"})
	first := w.dispatchOf(w.schedule().Created[0])

	offer := func(id string) Offer {
		t.Helper()

		pending, err := w.s.NodePending(ctx, w.node.ID)
		require.NoError(t, err)

		for _, o := range pending.Offers {
			if o.DispatchID == id {
				return o
			}
		}

		require.FailNow(t, "no offer of "+id)

		return Offer{}
	}

	o := offer(first.ID)
	assert.Equal(t, "[2026-11-07] Run the tests first.", o.Memory, "the owner's lines are the memory, once each")
	assert.Equal(t, "[2026-11-07] The owner writes in Vietnamese.", o.OwnerMemory)

	w.clock.now = t0.Add(48 * time.Hour)
	m, err := w.s.Memories().ChangeDispatchMemory(ctx, first.ID, false,
		memorystore.Op{Kind: memorystore.Add, Text: " Linh  reviews Go. "})
	require.NoError(t, err)
	assert.Equal(t, "implementer", m.Agent)
	assert.Equal(t, "Run the tests first.\nLinh reviews Go.", m.Text)
	assert.Equal(t, MaxMemory, m.Limit)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Run the tests first.", UpdatedAt: t0}, {Text: "Linh reviews Go.", UpdatedAt: t0.Add(48 * time.Hour)},
	}, m.Entries)

	_, err = w.s.Memories().ChangeDispatchMemory(ctx, first.ID, true,
		memorystore.Op{Kind: memorystore.Add, Text: strings.Repeat("x", 1400)})
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "over its limit of 1375")

	owner, err := w.s.Memories().OwnerMemory(ctx)
	require.NoError(t, err)
	assert.Equal(t, "The owner writes in Vietnamese.", owner.Text, "a refused change changes nothing")

	// A note the worker keeps (issue #589) is listed with its size in the next worker's offer, not given.
	dir, err := w.s.Memories().DispatchDir(ctx, first.ID)
	require.NoError(t, err)
	_, err = w.s.Memories().Run(ctx, dir, memorystore.Command{
		Command: memorystore.Create, Path: "/memories/release.md", FileText: new("Tag from main.\n"),
	})
	require.NoError(t, err)

	// Back to the node's day, so its last heartbeat is fresh for the next offer.
	w.clock.now = t0
	w.tasks(NewTask{Ref: "b", Spec: "b"})
	second := w.dispatchOf(w.schedule().Created[0])
	assert.Equal(t, "[2026-11-07] Run the tests first.\n[2026-11-09] Linh reviews Go.", offer(second.ID).Memory)
	assert.Equal(t, []string{"/memories/release.md (15B, 2026-11-09)"}, offer(second.ID).MemoryNotes)

	_, err = w.s.Memories().AgentMemory(ctx, "nobody")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = w.s.Memories().SetAgentMemory(ctx, "nobody", "x")
	require.ErrorIs(t, err, ErrNotFound)
}
