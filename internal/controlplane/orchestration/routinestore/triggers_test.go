package routinestore

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckTriggersValidation(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid github and inbox triggers and defaults max_wait", func(t *testing.T) {
		t.Parallel()

		out, err := CheckTriggers([]EventTrigger{
			{
				Source:          EventSourceGitHub,
				Kind:            GitHubEventPROpened,
				In:              []string{"kl3inIT/hypomnema"},
				FromOwner:       true,
				DebounceSeconds: DefaultDebounceSeconds,
			},
			{
				Source: EventSourceInbox,
				Kind:   InboxEventItemCreated,
				In:     []string{"gmail:me"},
			},
		})
		require.NoError(t, err)
		require.Len(t, out, 2)
		assert.Equal(t, DefaultMaxWaitSeconds, out[0].MaxWaitSeconds)
	})

	t.Run("rejects more than 20 triggers", func(t *testing.T) {
		t.Parallel()

		triggers := make([]EventTrigger, MaxTriggersPerRoutine+1)
		for i := range triggers {
			triggers[i] = EventTrigger{Source: EventSourceGitHub, Kind: GitHubEventPROpened}
		}

		_, err := CheckTriggers(triggers)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at most 20")
	})

	t.Run("rejects more than 10 in entries", func(t *testing.T) {
		t.Parallel()

		places := make([]string, MaxTriggerFilterItems+1)
		for i := range places {
			places[i] = fmt.Sprintf("org/repo-%d", i)
		}

		_, err := CheckTriggers([]EventTrigger{
			{Source: EventSourceGitHub, Kind: GitHubEventPROpened, In: places},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at most 10")
	})

	t.Run("rejects unsupported source or kind", func(t *testing.T) {
		t.Parallel()

		_, err := CheckTriggers([]EventTrigger{{Source: "gitlab", Kind: "mr_opened"}})
		require.Error(t, err)

		_, err = CheckTriggers([]EventTrigger{{Source: EventSourceGitHub, Kind: "unknown_event"}})
		require.Error(t, err)
	})

	t.Run("rejects from_owner on disallowed kinds", func(t *testing.T) {
		t.Parallel()

		_, err := CheckTriggers([]EventTrigger{
			{Source: EventSourceGitHub, Kind: GitHubEventComment, FromOwner: true},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "from_owner")
	})

	t.Run("rejects label on inbox source", func(t *testing.T) {
		t.Parallel()

		_, err := CheckTriggers([]EventTrigger{
			{Source: EventSourceInbox, Kind: InboxEventItemCreated, Label: "urgent"},
		})
		require.Error(t, err)
	})

	t.Run("rejects invalid debounce bounds", func(t *testing.T) {
		t.Parallel()

		_, err := CheckTriggers([]EventTrigger{
			{Source: EventSourceGitHub, Kind: GitHubEventPRPushed, MaxWaitSeconds: 60},
		})
		require.Error(t, err)

		_, err = CheckTriggers([]EventTrigger{
			{Source: EventSourceGitHub, Kind: GitHubEventPRPushed, DebounceSeconds: 60, MaxWaitSeconds: 30},
		})
		require.Error(t, err)
	})
}

func TestEventTriggerMatches(t *testing.T) {
	t.Parallel()

	base := IncomingEvent{
		Source:  EventSourceGitHub,
		Kind:    GitHubEventIssueLabeled,
		Key:     "del-1",
		Subject: "kl3inIT/hypomnema#1983",
		Place:   "kl3inIT/hypomnema",
		Actor:   "alice",
		ActorID: "101",
		Labels:  []string{"bug", "p1"},
		Text:    "Event triggers for Routines",
	}

	trig := EventTrigger{
		Source:       EventSourceGitHub,
		Kind:         GitHubEventIssueLabeled,
		In:           []string{"KL3INIT/HYPOMNEMA"},
		Subject:      "kl3inIT/hypomnema#1983",
		Label:        "P1",
		TextContains: "routines",
		From:         []string{"alice"},
	}
	assert.True(t, trig.Matches(base))

	// except_from overrides from.
	trigWithExcept := trig
	trigWithExcept.ExceptFrom = []string{"101"}
	assert.False(t, trigWithExcept.Matches(base))

	// Bot events are always dropped (loop prevention).
	botEv := base
	botEv.ActorIsBot = true
	assert.False(t, trig.Matches(botEv))

	// Owner's own events are dropped by default.
	ownerEv := base
	ownerEv.FromOwner = true
	assert.False(t, trig.Matches(ownerEv))

	// Owner's own pr_opened matches only when from_owner is opted in.
	prEv := IncomingEvent{
		Source:    EventSourceGitHub,
		Kind:      GitHubEventPROpened,
		Key:       "del-2",
		Place:     "kl3inIT/hypomnema",
		Actor:     "owner",
		FromOwner: true,
	}
	prTrigDefault := EventTrigger{Source: EventSourceGitHub, Kind: GitHubEventPROpened}
	assert.False(t, prTrigDefault.Matches(prEv))

	prTrigOwner := EventTrigger{Source: EventSourceGitHub, Kind: GitHubEventPROpened, FromOwner: true}
	assert.True(t, prTrigOwner.Matches(prEv))
}

func TestFoldEventAndDedup(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	ev1 := IncomingEvent{Source: EventSourceGitHub, Kind: GitHubEventPRPushed, Key: "k1", Subject: "r#1", OccurredAt: t0}
	ev2 := IncomingEvent{
		Source: EventSourceGitHub, Kind: GitHubEventPRPushed, Key: "k2", Subject: "r#1",
		OccurredAt: t0.Add(10 * time.Second),
	}
	evOld := IncomingEvent{
		Source: EventSourceGitHub, Kind: GitHubEventPRPushed, Key: "k0", Subject: "r#1",
		OccurredAt: t0.Add(-5 * time.Second),
	}

	latest, keys := FoldEvent(ev1, nil, ev2)
	assert.Equal(t, "k2", latest.Key)
	assert.Equal(t, 2, latest.CoalescedCount)
	assert.Equal(t, []string{"k1"}, keys)

	// Late arrival of an older event keeps the newer event as latest and remembers the older key.
	latest, keys = FoldEvent(latest, keys, evOld)
	assert.Equal(t, "k2", latest.Key)
	assert.Equal(t, 3, latest.CoalescedCount)
	assert.Equal(t, []string{"k1", "k0"}, keys)

	// Cap at MaxRunEventKeys (50).
	for i := range MaxRunEventKeys + 10 {
		next := IncomingEvent{
			Source: EventSourceGitHub, Kind: GitHubEventPRPushed,
			Key: fmt.Sprintf("k-%d", i), Subject: "r#1", OccurredAt: t0.Add(time.Duration(i+20) * time.Second),
		}
		latest, keys = FoldEvent(latest, keys, next)
	}

	assert.Len(t, keys, MaxRunEventKeys)
	assert.True(t, RunHasEventKey(latest.Key, marshalStringSlice(keys), latest.Key))
	assert.True(t, RunHasEventKey(latest.Key, marshalStringSlice(keys), keys[0]))
	assert.False(t, RunHasEventKey(latest.Key, marshalStringSlice(keys), "never-seen"))
}

func TestTruncateEventText(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", MaxEventTextLength+25)
	got := TruncateEventText(long, MaxEventTextLength)
	assert.Len(t, []rune(got), MaxEventTextLength)
	assert.Equal(t, strings.Repeat("é", MaxEventTextLength), got)
}
