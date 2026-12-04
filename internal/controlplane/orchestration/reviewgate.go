package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// ObserveGitHubReviewHead queues the merge status of an open head named by a signed pull_request delivery.
// A Task can own the branch before its Dispatch finishes. An exemption for a quick Task requires its push
// record, as in the follower. Only a branch and head with no worker association get "no review needed".
func (s *Service) ObserveGitHubReviewHead(ctx context.Context, r githost.Request, branch, sha string) error {
	head, pr := strings.ToLower(sha), requestURL(githost.GitHub, r)
	if r.Repo.Host != githost.GitHubHost || r.Repo.Path == "" || r.Number <= 0 || branch == "" ||
		!fullSHA.MatchString(head) {
		return nil
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		taskID, quick, err := reviewTaskOfGitHubHead(ctx, q, r.Repo.Path, branch, head)
		if err != nil {
			return err
		}
		if err := q.RequeueMovedReviewStatus(ctx, store.RequeueMovedReviewStatusParams{
			PullRequest: pr, HeadSha: head, Now: now,
		}); err != nil {
			return err
		}

		switch {
		case taskID == "":
			return q.QueueUnreviewedStatus(ctx, store.QueueUnreviewedStatusParams{
				PullRequest: pr, HeadSha: head, Now: now,
			})
		case quick:
			return q.QueueNoReviewStatus(ctx, store.QueueNoReviewStatusParams{
				PullRequest: pr, HeadSha: head, TaskID: nullString(taskID), Now: now,
			})
		default:
			return q.QueuePendingReviewStatus(ctx, store.QueuePendingReviewStatusParams{
				PullRequest: pr, HeadSha: head, TaskID: nullString(taskID), Now: now,
			})
		}
	})
	if err != nil {
		return fmt.Errorf("queueing the review status of %s at %s: %w", pr, short(head), err)
	}

	return nil
}

func reviewTaskOfGitHubHead(ctx context.Context, q *store.Queries, repo, branch, head string) (string, bool, error) {
	pusher, err := q.ReviewTaskOfPublishedHead(ctx, store.ReviewTaskOfPublishedHeadParams{
		Repo: repo, Branch: branch, Sha: head,
	})
	switch {
	case err == nil:
		quick := pusher.Branch == branch && pusher.Kind == "quick" && !reviewerProfile(pusher.Profile)
		if quick {
			// A quick Task waives nothing it continues: work an earlier Task pushed to the branch needs its review.
			reviewable, err := q.BranchHasReviewableWork(ctx, branch)
			if err != nil {
				return "", false, err
			}

			quick = !reviewable
		}

		return pusher.ID, quick, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", false, err
	}

	defaultTask, ownBranch := strings.CutPrefix(branch, "hyp/")
	if !ownBranch {
		defaultTask = ""
	}

	id, err := q.ReviewTaskOfBranch(ctx, store.ReviewTaskOfBranchParams{
		Repo: repo, Branch: branch, DefaultTask: defaultTask,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}

	return id, false, err
}

// queueFollowedGitHubHead covers worker PRs whose webhook was missed or arrived before publish_branch finished.
func (s *Service) queueFollowedGitHubHead(ctx context.Context, f FollowedRequest, st githost.RequestState) error {
	if f.Kind != githost.GitHub || st.Status != githost.RequestOpen || !fullSHA.MatchString(f.Head) {
		return nil
	}

	row, err := s.read().ReviewStatusOfHead(ctx, store.ReviewStatusOfHeadParams{
		PullRequest: f.URL, HeadSha: f.Head,
	})
	switch {
	case err == nil && row.Reason != "unreviewed" && row.Outcome.String != statusMoved &&
		row.Outcome.String != statusClosed:
		return nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("reading the review status of %s: %w", f.URL, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.RequeueMovedReviewStatus(ctx, store.RequeueMovedReviewStatusParams{
			PullRequest: f.URL, HeadSha: f.Head, Now: now,
		}); err != nil {
			return err
		}

		return q.QueuePendingReviewStatus(ctx, store.QueuePendingReviewStatusParams{
			PullRequest: f.URL, HeadSha: f.Head, TaskID: nullString(f.TaskID), Now: now,
		})
	})
	if err != nil {
		return fmt.Errorf("queueing the review status of %s: %w", f.URL, err)
	}

	return nil
}
