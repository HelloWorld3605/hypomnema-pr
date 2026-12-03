package clientcli

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// costSource stands in for the AWS cost source: it reads through a role of the AWS Integration and pays for its
// reads. The scheduler does not run in these tests, so it is never read.
type costSource struct{}

func (costSource) Name() string        { return "aws-cost" }
func (costSource) Integration() string { return "aws" }
func (costSource) DailyPaidCap() int   { return 20 }

func (costSource) Collect(context.Context, alerting.Read) (alerting.Collected, error) {
	return alerting.Collected{}, nil
}

// directory checks Connections and Bots in the orchestration database, as the control plane's does.
type alertingDirectory struct{ svc *orchestration.Service }

func (d alertingDirectory) Connection(ctx context.Context, integration, label string) error {
	_, err := d.svc.ConnectionOf(ctx, integration, label)

	return err
}

func (d alertingDirectory) Bot(ctx context.Context, id string) error {
	_, err := d.svc.GetBot(ctx, id)

	return err
}

// lateAlerting is the alerting layer, made once the world's database is: the API is given it before.
type lateAlerting struct{ clientapi.Alerting }

// alertingWorld serves the API with the alerting layer over the world's store and the AWS cost source registered.
func alertingWorld(t *testing.T) (*world, *alertingstore.Store) {
	t.Helper()

	late := &lateAlerting{}
	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithAlerting(late) })

	registry := alerting.NewRegistry()
	require.NoError(t, registry.Register(costSource{}, alerting.Timing{Every: 24 * time.Hour}))

	late.Alerting = alerting.New(alerting.Config{
		Store: w.svc.Alerting(), Registry: registry, Directory: alertingDirectory{svc: w.svc},
		Logger: slog.New(slog.DiscardHandler),
	})

	return w, w.svc.Alerting()
}

// Scenario: the owner switches the AWS cost source on from the terminal. Listed first, it is off with nothing set.
// --on and --off together, a Connection of another Integration, one that is not there and a Bot that is not there are
// refused. aws:main-read with the Bot vmap, by its name, switches it on, says that nothing is read or paid until its
// schedule, and the list shows it on, not read yet, with no paid request of today's 20. --no-bot names none; --off
// switches it off and keeps its Connection. A coordinator's token is refused.
func TestSettingTheAlertingSourcesFromTheCLI(t *testing.T) {
	t.Parallel()

	w, _ := alertingWorld(t)
	ctx := t.Context()
	w.login(t, bearertoken.Owner)

	_, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "vmap"})
	require.NoError(t, err)

	for _, label := range []struct{ integration, label string }{{"aws", "main-read"}, {"google", "work"}} {
		_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
			Integration: label.integration, Label: label.label, Account: "123456789012", Secret: "conn-" + label.label,
		}, nil)
		require.NoError(t, err)
	}

	out, err := w.cmd(t, "alerting", "sources")
	require.NoError(t, err)
	assert.Equal(t, "aws-cost\toff\toff\tconnection -\tbot -\tevery 24h0m0s\tlast success -\tlast attempt -\t"+
		"paid today 0/20\n", out)

	_, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on", "--off")
	require.ErrorContains(t, err, "--on or --off")

	_, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on", "--connection", "google:work")
	require.ErrorContains(t, err, "reads through a Connection of aws")

	_, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on", "--connection", "aws:nobody")
	require.ErrorContains(t, err, "there is no Connection aws:nobody")

	_, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on", "--connection", "aws:main-read",
		"--bot", "nobody")
	require.ErrorContains(t, err, "no bot has this id or name")

	_, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on")
	require.ErrorContains(t, err, "name one with --connection")

	out, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on", "--connection", "aws:main-read",
		"--bot", "vmap")
	require.NoError(t, err)
	assert.Equal(t, "aws-cost\ton\tunknown\tconnection aws:main-read\tbot vmap\tevery 24h0m0s\tlast success -\t"+
		"last attempt -\tpaid today 0/20\n"+
		"aws-cost is on. Nothing is read or paid now: its first read comes on its schedule, every 24h0m0s.\n", out)

	out, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--on", "--no-bot")
	require.NoError(t, err)
	assert.Contains(t, out, "\tconnection aws:main-read\tbot -\t", "the Connection stays")

	out, err = w.cmd(t, "alerting", "sources", "set", "aws-cost", "--off")
	require.NoError(t, err)
	assert.Equal(t, "aws-cost\toff\toff\tconnection aws:main-read\tbot -\tevery 24h0m0s\tlast success -\t"+
		"last attempt -\tpaid today 0/20\n", out)

	out, err = w.cmd(t, "alerting", "sources", "--json")
	require.NoError(t, err)

	var listed struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed))
	assert.Equal(t, []map[string]any{{
		"name": "aws-cost", "enabled": false, "connection": "aws:main-read", "integration": "aws", "bot": "",
		"every_seconds": float64(86400), "paid_today": float64(0), "paid_cap": float64(20), "health": "off",
	}}, listed.Data)

	w.login(t, bearertoken.Coordinator)

	_, err = w.cmd(t, "alerting", "sources")
	require.ErrorContains(t, err, "forbidden")
}

// failedRead answers the sources as the alerting layer does after the AWS cost source's read that succeeded and a
// later one that failed.
type failedRead struct {
	clientapi.Alerting

	success, attempt time.Time
}

func (f failedRead) Sources(context.Context) ([]alerting.SourceStatus, error) {
	return []alerting.SourceStatus{{
		Name: "aws-cost", Enabled: true, Connection: "aws:main-read", Integration: "aws", Every: 24 * time.Hour,
		LastSuccess: &f.success, LastAttempt: &f.attempt, LastError: "AccessDeniedException: no ce:GetCostAndUsage",
		PaidToday: 1, PaidCap: 20, Health: alerting.HealthFailed,
	}}, nil
}

// Scenario: after a failed read, the list shows the last read that succeeded apart from the last attempt and why
// it failed (review of PR #1778).
func TestTheSourceListShowsTheLastReadThatSucceededApartFromAFailedAttempt(t *testing.T) {
	t.Parallel()

	success := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	attempt := success.Add(24 * time.Hour)
	w := newWorldWith(t, nil, func(s *clientapi.Server) {
		s.WithAlerting(failedRead{success: success, attempt: attempt})
	})
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "alerting", "sources")
	require.NoError(t, err)
	assert.Equal(t, "aws-cost\ton\tfailed\tconnection aws:main-read\tbot -\tevery 24h0m0s\tlast success "+
		when(&success)+"\tlast attempt "+when(&attempt)+" failed: AccessDeniedException: no ce:GetCostAndUsage\t"+
		"paid today 1/20\n", out)
}

// Scenario: two findings of the AWS cost source and one of another source; the AWS one told and resolved. The list is
// the open ones, the oldest first, by default and with --open; --all adds the resolved one, the newest first;
// --source keeps one source's. --json gives each finding's fingerprint, state, times, last notice and body.
func TestListingTheAlertingFindingsFromTheCLI(t *testing.T) {
	t.Parallel()

	w, store := alertingWorld(t)
	ctx := t.Context()
	w.login(t, bearertoken.Owner)

	observe := func(source, subject, rule, title string, severity alertingstore.Severity) alertingstore.Finding {
		t.Helper()

		f, _, err := store.Observe(ctx, alertingstore.Observation{
			Fingerprint: alertingstore.Fingerprint{Source: source, Subject: subject, Rule: rule},
			Title:       title, Severity: severity, Labels: map[string]string{"account": "123456789012"},
			Blocks: []alertingstore.Block{{Kind: alertingstore.BlockText, Text: title + "."}},
		}, alertingstore.StateFiring)
		require.NoError(t, err)

		// Findings that start in one millisecond are ordered by their random ids: each starts in its own.
		time.Sleep(2 * time.Millisecond)

		return f
	}

	ec2 := observe("aws-cost", "123456789012/Amazon EC2", "daily-rise", "Amazon EC2 costs more",
		alertingstore.SeverityCritical)
	require.NoError(t, store.RecordNotice(ctx, ec2.ID, alertingstore.SeverityCritical))
	require.NoError(t, store.Resolve(ctx, ec2.ID))
	ec2, err := store.GetFinding(ctx, ec2.ID)
	require.NoError(t, err)

	s3 := observe("aws-cost", "123456789012/Amazon S3", "new-service", "New AWS service Amazon S3",
		alertingstore.SeverityWarning)
	disk := observe("servers", "zm", "disk", "zm's disk is full", alertingstore.SeverityCritical)

	line := func(f alertingstore.Finding, notice string) string {
		return f.Source + "/" + f.Subject + "/" + f.Rule + "\t" + string(f.Severity) + "\t" + string(f.State) + "\t" +
			f.Title + "\tstarts " + when(&f.StartsAt) + "\tends " + when(f.EndsAt) + "\t" + notice + "\n"
	}

	open := line(s3, "never told") + line(disk, "never told")

	out, err := w.cmd(t, "alerting", "findings")
	require.NoError(t, err)
	assert.Equal(t, open, out, "the open ones by default")

	out, err = w.cmd(t, "alerting", "findings", "--open")
	require.NoError(t, err)
	assert.Equal(t, open, out)

	_, err = w.cmd(t, "alerting", "findings", "--open", "--all")
	require.ErrorContains(t, err, "not both")

	out, err = w.cmd(t, "alerting", "findings", "--all", "--source", "aws-cost")
	require.NoError(t, err)
	assert.Equal(t, line(s3, "never told")+line(ec2, "told "+when(ec2.NotifiedAt)+" at critical"), out,
		"the newest first")

	out, err = w.cmd(t, "alerting", "findings", "--all", "--source", "aws-cost", "--json")
	require.NoError(t, err)

	var listed struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed))
	require.Len(t, listed.Data, 2)

	resolved := listed.Data[1]
	for _, key := range []string{"starts_at", "last_seen_at", "ends_at", "notified_at"} {
		assert.NotEmpty(t, resolved[key], key)
		delete(resolved, key)
	}

	assert.Equal(t, map[string]any{
		"id": ec2.ID, "source": "aws-cost", "subject": "123456789012/Amazon EC2", "rule": "daily-rise",
		"title": "Amazon EC2 costs more", "severity": "critical", "state": "resolved",
		"labels":            map[string]any{"account": "123456789012"},
		"blocks":            []any{map[string]any{"kind": "text", "text": "Amazon EC2 costs more."}},
		"notified_severity": "critical",
	}, resolved)
	assert.NotContains(t, listed.Data[0], "ends_at", "an open finding has not ended")
	assert.NotContains(t, listed.Data[0], "notified_at", "nor was it told")
}
