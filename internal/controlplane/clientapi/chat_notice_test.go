package clientapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

func TestShownChatMessageHumanizesSystemNotices(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		msg  orchestration.ChatMessage
		want string
		hide bool
	}{
		{
			name: "former main chat multiple runs moved",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Runs run_01abc, run_02def, run_03ghi moved to chat cht_main99, " +
					"the Bot's main chat now; their events wake that chat.",
			},
			want: "3 runs moved to this bot's main chat",
		},
		{
			name: "former main chat single run moved",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Run run_01abc moved to chat cht_main99, the Bot's main chat now; their events wake that chat.",
			},
			want: "1 run moved to this bot's main chat",
		},
		{
			name: "new main chat adoption notice from run_custody",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Runs run_01abc, run_02def moved here from chat cht_old11 when this chat became the Bot's " +
					"main chat; this chat coordinates them now and their events wake it. Read each one's " +
					"current Tasks, unanswered questions and review evidence before acting: " +
					"hypomnema runs show <run> --json",
			},
			want: "2 runs moved here from the previous main chat",
		},
		{
			name: "new main chat adoption notice from migration 00173",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Run run_01abc moved here from chat cht_old11, the Bot's main chat before; this chat " +
					"coordinates them now and their events wake it. Read each one's current Tasks, " +
					"unanswered questions and review evidence before acting: hypomnema runs show <run> --json",
			},
			want: "1 run moved here from the previous main chat",
		},
		{
			name: "display_text is preferred over legacy humanization for new main chat",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Runs run_01abc, run_02def moved here from chat cht_old11 when this chat became the Bot's " +
					"main chat; this chat coordinates them now and their events wake it.",
				DisplayText: "2 Runs moved to this chat",
			},
			want: "2 Runs moved to this chat",
		},
		{
			name: "display_text is preferred over legacy humanization for former main chat",
			msg: orchestration.ChatMessage{
				Role:        orchestration.ChatSystem,
				Kind:        orchestration.ChatWake,
				Text:        "Runs run_01abc, run_02def moved to chat cht_main99, the Bot's main chat now; their events wake that chat.",
				DisplayText: "2 Runs moved to the main chat",
			},
			want: "2 Runs moved to the main chat",
		},
		{
			name: "routed run notice on sender chat",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Run run_01abc went to chat cht_atlas22 of Atlas, which owns org/repo; " +
					"that chat plans and coordinates it, and its events wake it.",
			},
			want: "Run routed to Atlas's chat",
		},
		{
			name: "routed run notice on destination chat",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Scout created run run_01abc on org/repo from its chat cht_scout33; it is yours, " +
					"since this Bot owns org/repo. Read its objective, plan its Tasks and coordinate it " +
					"to its end: hypomnema runs show run_01abc --json",
			},
			want: "Scout routed a run on org/repo to this chat",
		},
		{
			name: "owner assigned run notice",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "The owner assigned run run_01abc to this chat. Read its current Tasks, unanswered " +
					"questions and review evidence before acting: hypomnema runs show run_01abc --json",
			},
			want: "Run assigned to this chat",
		},
		{
			name: "connection granted notice",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Connection granted: the owner gave you google:work, always for this Bot. Go on with what you asked it for.",
			},
			want: "Connection granted: google:work",
		},
		{
			name: "connection declined notice",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Connection declined: the owner did not give you github:prod. Do not ask for it again " +
					"now; go on without it, or tell the owner what it would take.",
			},
			want: "Connection declined: github:prod",
		},
		{
			name: "connection not granted notice",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Connection not granted: slack:ops was not given, since the integration was removed. " +
					"Do not ask for it again now; go on without it, or tell the owner what it would take.",
			},
			want: "Connection not granted: slack:ops (the integration was removed)",
		},
		{
			name: "background command wake is hidden from human timeline",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatWake,
				Text: "Background command bg_0123456789ab exited with code 0 after 12s:\ndone",
			},
			hide: true,
		},
		{
			name: "legacy pi model call failed notice",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatFailed,
				Text: "pi's model call failed: overloaded",
			},
			want: "Model call failed: overloaded",
		},
		{
			name: "legacy pi compaction failed notice",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatSystem,
				Kind: orchestration.ChatFailed,
				Text: "pi's compaction failed: session too small",
			},
			want: "Context compaction failed: session too small",
		},
		{
			name: "owner message is untouched",
			msg: orchestration.ChatMessage{
				Role: orchestration.ChatOwner,
				Text: "Run run_01abc moved to chat cht_main99",
			},
			want: "Run run_01abc moved to chat cht_main99",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := shownChatMessage(orchestration.ToolsFull, tc.msg)
			if tc.hide {
				assert.False(t, ok)

				return
			}

			require.True(t, ok)
			assert.Equal(t, tc.want, got.Text)

			if tc.msg.Role == orchestration.ChatSystem {
				assert.NotContains(t, got.Text, "run_")
				assert.NotContains(t, got.Text, "cht_")
				assert.NotContains(t, got.Text, "bg_")
				assert.NotContains(t, got.Text, "hypomnema runs show")
				assert.NotContains(t, got.Text, "pi's")
			}
		})
	}
}
