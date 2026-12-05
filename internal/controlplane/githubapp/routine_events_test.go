package githubapp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func registeredWithService(t *testing.T, gh *githubapptest.GitHub) (*githubapp.App, *orchestration.Service) {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys, svc.Profiles().ProvidersUsingKeyRef)
	app := githubapp.New(svc, secrets, "https://hypomnema.example", gh.Client(), slog.New(slog.DiscardHandler))

	registration, _, err := app.StartRegistration()
	require.NoError(t, err)

	u, err := url.Parse(registration)
	require.NoError(t, err)
	require.NoError(t, app.CompleteRegistration(t.Context(), u.Query().Get("state"), "the-manifest-code"))
	require.NoError(t, app.SyncInstallations(t.Context()))

	return app, svc
}

func deliverWebhook(t *testing.T, app *githubapp.App, secret, event, delivery string, payload map[string]any) {
	t.Helper()

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, githubapp.EventsPath, bytes.NewReader(body))
	req.Header.Set(githubapp.EventHeader, event)
	req.Header.Set(githubapp.DeliveryHeader, delivery)
	req.Header.Set(githubapp.SignatureHeader, githubapp.Sign(body, secret))

	rec := httptest.NewRecorder()
	app.ServeEvents(rec, req)
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
}

func TestEventsIncludesIssues(t *testing.T) {
	t.Parallel()

	assert.Contains(t, githubapp.Events, "issues")

	manifest := githubapp.Manifest("https://hypomnema.example")
	events, ok := manifest["default_events"].([]string)
	require.True(t, ok)
	assert.Contains(t, events, "issues")
}

func TestWebhookRoutineEventNormalization(t *testing.T) {
	t.Parallel()

	gh := githubapptest.New(t)
	app, _ := registeredWithService(t, gh)

	var (
		mu       sync.Mutex
		received = map[string]routinestore.IncomingEvent{}
	)
	app.WithRoutineEvents(func(_ context.Context, ev routinestore.IncomingEvent) error {
		mu.Lock()
		received[ev.Key] = ev
		mu.Unlock()

		return nil
	})

	ts := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	alice := map[string]any{"login": "alice", "id": 101, "type": "User"}
	botSender := map[string]any{"login": "dependabot[bot]", "id": 202, "type": "Bot"}
	ownerSender := map[string]any{"login": "kl3inIT", "id": githubapptest.OwnerUserID, "type": "User"}

	cases := []struct {
		name     string
		event    string
		delivery string
		payload  map[string]any
		wantKind string
		wantSubj string
		wantBot  bool
		wantOwn  bool
		wantLbls []string
	}{
		{
			name:     "pr_opened",
			event:    "pull_request",
			delivery: "del-pr-open",
			payload: map[string]any{
				"action":     "opened",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"pull_request": map[string]any{
					"number": 42, "title": "Add triggers", "body": "Details here", "state": "open",
					"html_url":   "https://github.com/kl3inIT/hypomnema/pull/42",
					"labels":     []map[string]any{{"name": "enhancement"}},
					"created_at": ts.Format(time.RFC3339),
					"head":       map[string]any{"sha": "abc123", "ref": "feat"},
				},
			},
			wantKind: routinestore.GitHubEventPROpened,
			wantSubj: "kl3init/hypomnema#42",
			wantLbls: []string{"enhancement"},
		},
		{
			name:     "pr_pushed",
			event:    "pull_request",
			delivery: "del-pr-push",
			payload: map[string]any{
				"action":     "synchronize",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     ownerSender,
				"pull_request": map[string]any{
					"number": 42, "title": "Add triggers", "state": "open",
					"updated_at": ts.Format(time.RFC3339),
					"head":       map[string]any{"sha": "def456", "ref": "feat"},
				},
			},
			wantKind: routinestore.GitHubEventPRPushed,
			wantSubj: "kl3init/hypomnema#42",
			wantOwn:  true,
		},
		{
			name:     "pr_merged",
			event:    "pull_request",
			delivery: "del-pr-merge",
			payload: map[string]any{
				"action":     "closed",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"pull_request": map[string]any{
					"number": 42, "title": "Add triggers", "state": "closed", "merged": true,
					"merged_at": ts.Format(time.RFC3339),
				},
			},
			wantKind: routinestore.GitHubEventPRMerged,
			wantSubj: "kl3init/hypomnema#42",
		},
		{
			name:     "pr_closed",
			event:    "pull_request",
			delivery: "del-pr-close",
			payload: map[string]any{
				"action":     "closed",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"pull_request": map[string]any{
					"number": 43, "title": "Abandoned", "state": "closed", "merged": false,
					"closed_at": ts.Format(time.RFC3339),
				},
			},
			wantKind: routinestore.GitHubEventPRClosed,
			wantSubj: "kl3init/hypomnema#43",
		},
		{
			name:     "ci_failed",
			event:    "workflow_run",
			delivery: "del-ci-fail",
			payload: map[string]any{
				"action":     "completed",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"workflow_run": map[string]any{
					"name": "CI", "conclusion": "failure", "head_branch": "feat",
					"html_url":      "https://github.com/kl3inIT/hypomnema/actions/runs/99",
					"updated_at":    ts.Format(time.RFC3339),
					"pull_requests": []map[string]any{{"number": 42}},
				},
			},
			wantKind: routinestore.GitHubEventCIFailed,
			wantSubj: "kl3init/hypomnema#42",
		},
		{
			name:     "ci_passed",
			event:    "check_suite",
			delivery: "del-ci-pass",
			payload: map[string]any{
				"action":     "completed",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     botSender,
				"check_suite": map[string]any{
					"conclusion": "success", "head_branch": "main",
					"updated_at":    ts.Format(time.RFC3339),
					"pull_requests": []map[string]any{{"number": 44}},
				},
			},
			wantKind: routinestore.GitHubEventCIPassed,
			wantSubj: "kl3init/hypomnema#44",
			wantBot:  true,
		},
		{
			name:     "issue_opened",
			event:    "issues",
			delivery: "del-iss-open",
			payload: map[string]any{
				"action":     "opened",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"issue": map[string]any{
					"number": 100, "title": "Bug report", "body": "Steps to reproduce",
					"html_url":   "https://github.com/kl3inIT/hypomnema/issues/100",
					"labels":     []map[string]any{{"name": "bug"}},
					"created_at": ts.Format(time.RFC3339),
				},
			},
			wantKind: routinestore.GitHubEventIssueOpened,
			wantSubj: "kl3init/hypomnema#100",
			wantLbls: []string{"bug"},
		},
		{
			name:     "issue_labeled",
			event:    "issues",
			delivery: "del-iss-label",
			payload: map[string]any{
				"action":     "labeled",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"label":      map[string]any{"name": "urgent"},
				"issue": map[string]any{
					"number": 100, "title": "Bug report",
					"labels":     []map[string]any{{"name": "bug"}},
					"updated_at": ts.Format(time.RFC3339),
				},
			},
			wantKind: routinestore.GitHubEventIssueLabeled,
			wantSubj: "kl3init/hypomnema#100",
			wantLbls: []string{"bug", "urgent"},
		},
		{
			name:     "comment",
			event:    "issue_comment",
			delivery: "del-comment",
			payload: map[string]any{
				"action":     "created",
				"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":     alice,
				"issue":      map[string]any{"number": 100, "title": "Bug report"},
				"comment": map[string]any{
					"id": 500, "body": "Please check this", "user": alice,
					"html_url":   "https://github.com/kl3inIT/hypomnema/issues/100#issuecomment-500",
					"created_at": ts.Format(time.RFC3339),
				},
			},
			wantKind: routinestore.GitHubEventComment,
			wantSubj: "kl3init/hypomnema#100",
		},
		{
			name:     "review_submitted",
			event:    "pull_request_review",
			delivery: "del-review",
			payload: map[string]any{
				"action":       "submitted",
				"repository":   map[string]any{"full_name": "kl3inIT/hypomnema"},
				"sender":       alice,
				"pull_request": map[string]any{"number": 42, "title": "Add triggers"},
				"review": map[string]any{
					"id": 600, "state": "changes_requested", "body": "Fix the typo", "user": alice,
					"html_url":     "https://github.com/kl3inIT/hypomnema/pull/42#pullrequestreview-600",
					"submitted_at": ts.Format(time.RFC3339),
				},
			},
			wantKind: routinestore.GitHubEventReviewSubmitted,
			wantSubj: "kl3init/hypomnema#42",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			deliverWebhook(t, app, gh.Secret, tc.event, tc.delivery, tc.payload)

			mu.Lock()
			got, ok := received["github:"+tc.delivery]
			mu.Unlock()
			require.True(t, ok, "expected routine event for delivery %s", tc.delivery)

			assert.Equal(t, routinestore.EventSourceGitHub, got.Source)
			assert.Equal(t, tc.wantKind, got.Kind)
			assert.Equal(t, "github:"+tc.delivery, got.Key)
			assert.Equal(t, tc.wantSubj, got.Subject)
			assert.Equal(t, "kl3init/hypomnema", got.Place)
			assert.Equal(t, tc.wantBot, got.ActorIsBot)
			assert.Equal(t, tc.wantOwn, got.FromOwner)
			if tc.wantLbls != nil {
				assert.Equal(t, tc.wantLbls, got.Labels)
			}
		})
	}
}

func TestWebhookTriggersRoutineAndRespectsBotAndOwnerFlags(t *testing.T) {
	t.Parallel()

	gh := githubapptest.New(t)
	app, svc := registeredWithService(t, gh)
	app.WithRoutineEvents(func(ctx context.Context, ev routinestore.IncomingEvent) error {
		_, err := svc.TriggerRoutineEvent(ctx, ev)

		return err
	})

	r, err := svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot:      orchestration.DefaultBotID,
		Name:     "pr-triage",
		Kind:     routinestore.RoutinePrompt,
		Prompt:   "Review this pull request.",
		Announce: true,
		Triggers: []routinestore.EventTrigger{{
			Source: routinestore.EventSourceGitHub,
			Kind:   routinestore.GitHubEventPROpened,
			In:     []string{"kl3inIT/hypomnema"},
		}},
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	now := time.Now().UTC().Add(time.Second)

	// Bot event is dropped by loop prevention.
	deliverWebhook(t, app, gh.Secret, "pull_request", "del-bot-pr", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
		"sender":     map[string]any{"login": "dependabot[bot]", "id": 999, "type": "Bot"},
		"pull_request": map[string]any{
			"number": 1, "title": "Bump deps", "state": "open", "created_at": now.Format(time.RFC3339),
		},
	})
	runs, err := svc.Routines().ListRoutineRuns(t.Context(), r.ID, 10)
	require.NoError(t, err)
	assert.Empty(t, runs, "bot event must not trigger routine")

	// Owner event is dropped when FromOwner is false.
	deliverWebhook(t, app, gh.Secret, "pull_request", "del-owner-pr", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
		"sender":     map[string]any{"login": "kl3inIT", "id": githubapptest.OwnerUserID, "type": "User"},
		"pull_request": map[string]any{
			"number": 2, "title": "Owner PR", "state": "open", "created_at": now.Format(time.RFC3339),
		},
	})
	runs, err = svc.Routines().ListRoutineRuns(t.Context(), r.ID, 10)
	require.NoError(t, err)
	assert.Empty(t, runs, "owner event must not trigger routine when from_owner is false")

	// Non-owner human event starts a Routine run.
	deliverWebhook(t, app, gh.Secret, "pull_request", "del-human-pr", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
		"sender":     map[string]any{"login": "alice", "id": 101, "type": "User"},
		"pull_request": map[string]any{
			"number": 3, "title": "External PR", "body": "Ready for review", "state": "open",
			"created_at": now.Format(time.RFC3339),
		},
	})
	runs, err = svc.Routines().ListRoutineRuns(t.Context(), r.ID, 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, routinestore.StartedByEvent, runs[0].StartedBy)
	require.NotNil(t, runs[0].Event)
	assert.Equal(t, "github:del-human-pr", runs[0].Event.Key)
	assert.Equal(t, "kl3init/hypomnema#3", runs[0].Event.Subject)
}
