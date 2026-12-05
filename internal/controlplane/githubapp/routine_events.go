package githubapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

// RoutineEventHandler receives normalized GitHub webhook events for Routine triggers (issue #1983).
type RoutineEventHandler func(ctx context.Context, ev routinestore.IncomingEvent) error

// WithRoutineEvents sets the callback invoked with normalized Routine trigger events from GitHub deliveries.
func (a *App) WithRoutineEvents(h RoutineEventHandler) *App {
	a.onRoutineEvent = h

	return a
}

// dispatchRoutineEvents normalizes ev into v1 Routine trigger events and forwards each to onRoutineEvent.
func (a *App) dispatchRoutineEvents(ctx context.Context, cred Credential, ev Event) error {
	if a.onRoutineEvent == nil {
		return nil
	}

	events := a.normalizeRoutineEvents(cred, ev)
	if len(events) == 0 {
		return nil
	}

	var errs []error
	for _, out := range events {
		if err := a.onRoutineEvent(ctx, out); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func (a *App) normalizeRoutineEvents(cred Credential, ev Event) []routinestore.IncomingEvent {
	repo := ev.Repo()
	if repo == "" || ev.Delivery == "" {
		return nil
	}

	base := routinestore.IncomingEvent{
		Source:     routinestore.EventSourceGitHub,
		Key:        "github:" + ev.Delivery,
		Place:      repo,
		Actor:      ev.Sender.Login,
		ActorIsBot: isBotUser(cred, ev.Sender),
		FromOwner:  a.isOwner(cred, ev.Sender),
	}
	if ev.Sender.ID > 0 {
		base.ActorID = strconv.FormatInt(ev.Sender.ID, 10)
	}

	switch ev.Name {
	case "pull_request":
		return a.normalizePREvent(base, repo, ev)
	case "check_suite", "workflow_run":
		return a.normalizeCIEvent(base, repo, ev)
	case "issues":
		return a.normalizeIssueEvent(base, repo, ev)
	case "issue_comment":
		if ev.Action != "created" || ev.Issue == nil || ev.Comment == nil || ev.Issue.Number <= 0 {
			return nil
		}

		out := base
		out.Kind = routinestore.GitHubEventComment
		out.Subject = fmt.Sprintf("%s#%d", repo, ev.Issue.Number)
		out.URL = ev.Comment.HTMLURL
		out.Labels = labelNames(ev.Issue.Labels)
		out.Text = ev.Comment.Body
		out.OccurredAt = a.eventTime(ev.Comment.CreatedAt)

		return []routinestore.IncomingEvent{out}
	case "pull_request_review_comment":
		if ev.Action != "created" || ev.PullRequest == nil || ev.Comment == nil || ev.PullRequest.Number <= 0 {
			return nil
		}

		out := base
		out.Kind = routinestore.GitHubEventComment
		out.Subject = fmt.Sprintf("%s#%d", repo, ev.PullRequest.Number)
		out.URL = ev.Comment.HTMLURL
		out.Labels = labelNames(ev.PullRequest.Labels)
		out.Text = ev.Comment.Body
		out.OccurredAt = a.eventTime(ev.Comment.CreatedAt)

		return []routinestore.IncomingEvent{out}
	case "pull_request_review":
		if ev.Action != "submitted" || ev.PullRequest == nil || ev.Review == nil || ev.PullRequest.Number <= 0 {
			return nil
		}

		out := base
		out.Kind = routinestore.GitHubEventReviewSubmitted
		out.Subject = fmt.Sprintf("%s#%d", repo, ev.PullRequest.Number)
		out.URL = ev.Review.HTMLURL
		out.Labels = labelNames(ev.PullRequest.Labels)
		out.Text = reviewText(ev.Review.State, ev.Review.Body)
		out.OccurredAt = a.eventTime(ev.Review.SubmittedAt)

		return []routinestore.IncomingEvent{out}
	default:
		return nil
	}
}

func (a *App) normalizePREvent(base routinestore.IncomingEvent, repo string, ev Event) []routinestore.IncomingEvent {
	pr := ev.PullRequest
	if pr == nil || pr.Number <= 0 {
		return nil
	}

	var (
		kind string
		ts   time.Time
	)

	switch ev.Action {
	case "opened":
		kind = routinestore.GitHubEventPROpened
		ts = pr.Created
	case "synchronize":
		kind = routinestore.GitHubEventPRPushed
		ts = pr.Updated
	case "closed":
		if pr.Merged {
			kind = routinestore.GitHubEventPRMerged
			if pr.MergedAt != nil {
				ts = *pr.MergedAt
			}
		} else {
			kind = routinestore.GitHubEventPRClosed
			if pr.ClosedAt != nil {
				ts = *pr.ClosedAt
			}
		}

		if ts.IsZero() {
			ts = pr.Updated
		}
	default:
		return nil
	}

	out := base
	out.Kind = kind
	out.Subject = fmt.Sprintf("%s#%d", repo, pr.Number)
	out.URL = pr.HTMLURL
	if out.URL == "" {
		out.URL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, pr.Number)
	}

	out.Labels = labelNames(pr.Labels)
	out.Text = joinNonEmpty("\n\n", pr.Title, pr.Body)
	out.OccurredAt = a.eventTime(ts)

	return []routinestore.IncomingEvent{out}
}

func (a *App) normalizeCIEvent(base routinestore.IncomingEvent, repo string, ev Event) []routinestore.IncomingEvent {
	if ev.Action != "completed" {
		return nil
	}

	suite := ev.CheckSuite
	if ev.Name == "workflow_run" {
		suite = ev.WorkflowRun
	}

	if suite == nil {
		return nil
	}

	var kind string
	switch strings.ToLower(suite.Conclusion) {
	case "success":
		kind = routinestore.GitHubEventCIPassed
	case "failure", "timed_out", "action_required", "startup_failure":
		kind = routinestore.GitHubEventCIFailed
	default:
		return nil
	}

	label := suite.Name
	if label == "" {
		label = ev.Name
	}

	text := label + ": " + suite.Conclusion
	if suite.HeadBranch != "" {
		text = fmt.Sprintf("%s (%s): %s", label, suite.HeadBranch, suite.Conclusion)
	}

	ts := a.eventTime(suite.UpdatedAt)

	if len(suite.PullRequests) == 0 {
		out := base
		out.Kind = kind
		if suite.HeadBranch != "" {
			out.Subject = repo + "@" + suite.HeadBranch
		}

		out.URL = suite.HTMLURL
		out.Text = text
		out.OccurredAt = ts

		return []routinestore.IncomingEvent{out}
	}

	events := make([]routinestore.IncomingEvent, 0, len(suite.PullRequests))
	for _, pr := range suite.PullRequests {
		if pr.Number <= 0 {
			continue
		}

		out := base
		out.Kind = kind
		out.Subject = fmt.Sprintf("%s#%d", repo, pr.Number)
		if len(suite.PullRequests) > 1 {
			out.Key = fmt.Sprintf("%s:%s", base.Key, out.Subject)
		}

		out.URL = suite.HTMLURL
		out.Text = text
		out.OccurredAt = ts
		events = append(events, out)
	}

	return events
}

func (a *App) normalizeIssueEvent(base routinestore.IncomingEvent, repo string, ev Event) []routinestore.IncomingEvent {
	issue := ev.Issue
	if issue == nil || issue.Number <= 0 {
		return nil
	}

	var (
		kind string
		ts   time.Time
	)

	switch ev.Action {
	case "opened":
		kind = routinestore.GitHubEventIssueOpened
		ts = issue.CreatedAt
	case "labeled":
		kind = routinestore.GitHubEventIssueLabeled
		ts = issue.UpdatedAt
	default:
		return nil
	}

	labels := labelNames(issue.Labels)
	if ev.Label != nil && ev.Label.Name != "" && !slices.Contains(labels, ev.Label.Name) {
		labels = append(labels, ev.Label.Name)
	}

	out := base
	out.Kind = kind
	out.Subject = fmt.Sprintf("%s#%d", repo, issue.Number)
	out.URL = issue.HTMLURL
	if out.URL == "" {
		out.URL = fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue.Number)
	}

	out.Labels = labels
	out.Text = joinNonEmpty("\n\n", issue.Title, issue.Body)
	out.OccurredAt = a.eventTime(ts)

	return []routinestore.IncomingEvent{out}
}

func (a *App) eventTime(ts time.Time) time.Time {
	if !ts.IsZero() {
		return ts.UTC()
	}

	return a.now().UTC()
}

func isBotUser(cred Credential, u User) bool {
	if cred.BotUserID != 0 && u.ID == cred.BotUserID {
		return true
	}

	if u.Type != "" && u.Type != "User" {
		return true
	}

	return strings.HasSuffix(strings.ToLower(u.Login), "[bot]")
}

func labelNames(labels []Label) []string {
	if len(labels) == 0 {
		return nil
	}

	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if name := strings.TrimSpace(l.Name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}

	return out
}

func reviewText(state, body string) string {
	state = strings.TrimSpace(state)
	body = strings.TrimSpace(body)

	switch {
	case state != "" && body != "":
		return state + ": " + body
	case body != "":
		return body
	default:
		return state
	}
}

func joinNonEmpty(sep string, parts ...string) string {
	var kept []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			kept = append(kept, s)
		}
	}

	return strings.Join(kept, sep)
}
