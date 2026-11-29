package orchestration

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// A deactivated ChatGPT workspace (issue #1414). ChatGPT refuses the accounts of a deactivated workspace with 402
// deactivated_workspace (openai/codex#19756). Every Codex account of the workspace, its external_id, is taken out of
// use together and stays so until the owner turns it on again (EnableAccount): no timer, limits read, sign-in
// refresh or limit reset does. sub2api saves such an account as failed with its error
// (backend/internal/service/ratelimit_service.go:557-563) and stops every account with the same chatgpt_account_id
// at once (openai_team_linked_error.go). The owner is told once for each workspace and deactivation by an Inbox item,
// as sub2api handles one workspace once within its window; the item names the accounts and the gateway keys that used
// them in the last week, so it is clear what may stop working (the notice is the issue's own design).

// OffWorkspaceDeactivated is why an account is off when ChatGPT deactivated its workspace (Account.OffCode).
const OffWorkspaceDeactivated = "workspace_deactivated"

// offKeysSince is how far back the notice looks for the keys that used the accounts (issue #1414, row 6).
const offKeysSince = 7 * 24 * time.Hour

// maxOffReason bounds the provider's words kept for why an account is off.
const maxOffReason = 300

// WorkspaceOff is a deactivated workspace's accounts after TakeWorkspaceOff.
type WorkspaceOff struct {
	// Taken are the accounts this call took out of use; empty when they were already.
	Taken []string
	// Accounts are the labels of every account of the workspace that is off.
	Accounts []string
	// Keys are the names of the gateway keys that used them in the last week.
	Keys []string
	// Notice is the Inbox item that tells the owner, and Told says this call added it.
	Notice string
	Told   bool
}

// TakeWorkspaceOff takes an account, and every account of its runtime with the same vendor id (Codex: the ChatGPT
// workspace), out of use because the vendor deactivated the workspace, keeping reason (the provider's code and
// message) short and without secrets. It tells the owner once for each deactivation. An account already off for it
// stays as it is.
func (s *Service) TakeWorkspaceOff(ctx context.Context, runtime, accountID, reason string) (WorkspaceOff, error) {
	acct, err := s.read().GetAccount(ctx, accountID)
	if err != nil {
		return WorkspaceOff{}, notFound(err, "account", accountID)
	}

	if acct.Runtime != runtime {
		return WorkspaceOff{}, fmt.Errorf("%w: account %s is not a %s account", ErrInvalid, accountID, runtime)
	}

	reason = OffReason(reason)
	external := acct.ExternalID.String

	var out WorkspaceOff

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		out.Taken, err = q.TakeWorkspaceOff(ctx, store.TakeWorkspaceOffParams{
			Now: now, OffCode: nullString(OffWorkspaceDeactivated), OffReason: nullString(reason), Runtime: runtime,
			ID: accountID, ExternalID: external,
		})
		if err != nil {
			return fmt.Errorf("taking the workspace of account %s out of use: %w", accountID, err)
		}

		return nil
	})
	if err != nil {
		return WorkspaceOff{}, err
	}

	off, err := s.read().ListAccountsOff(ctx, store.ListAccountsOffParams{
		Runtime: runtime, ID: accountID, ExternalID: external,
	})
	if err != nil {
		return out, fmt.Errorf("reading the accounts of a deactivated workspace: %w", err)
	}

	if len(off) == 0 {
		return out, nil // The owner turned them on meanwhile.
	}

	ids := make([]string, 0, len(off))
	first := off[0].OffAt.Int64

	for _, a := range off {
		ids, out.Accounts = append(ids, a.ID), append(out.Accounts, a.Label)
		if a.OffAt.Valid && a.OffAt.Int64 < first {
			first = a.OffAt.Int64
		}
	}

	out.Keys, err = s.read().ListKeysThatUsedAccounts(ctx, store.ListKeysThatUsedAccountsParams{
		Since: s.clock.Now().Add(-offKeysSince).UnixMilli(), Accounts: ids,
	})
	if err != nil {
		return out, fmt.Errorf("reading the keys that used a deactivated workspace's accounts: %w", err)
	}

	workspace := external
	if workspace == "" {
		workspace = accountID
	}

	todo, told, err := s.Inbox().TellAccount(ctx, inboxstore.AccountNotice{
		// One notice for each workspace and deactivation: the first moment one of its accounts went off that is
		// still off; once the owner turned them all on, a new deactivation is a new notice.
		Key:    runtime + ":" + workspace + ":" + strconv.FormatInt(first, 10),
		Source: runtime + ":" + workspace,
		Title:  workspaceOffTitle(out.Accounts),
		Notes:  workspaceOffNotes(out.Accounts, out.Keys, millis(first)),
		Quote:  reason,
	})
	if err != nil {
		return out, fmt.Errorf("telling the owner of a deactivated workspace: %w", err)
	}

	out.Notice, out.Told = todo.ID, told

	return out, nil
}

func workspaceOffTitle(accounts []string) string {
	if len(accounts) == 1 {
		return "Workspace deactivated by OpenAI: Codex account " + accounts[0] + " is off"
	}

	return fmt.Sprintf("Workspace deactivated by OpenAI: %d Codex accounts are off", len(accounts))
}

func workspaceOffNotes(accounts, keys []string, at time.Time) string {
	used := "No gateway key used them in the last 7 days."
	if len(keys) > 0 {
		used = "Gateway keys that used them in the last 7 days, which may stop working: " + strings.Join(keys, ", ") +
			"."
	}

	return fmt.Sprintf("ChatGPT refused these Codex accounts because their workspace was deactivated (%s UTC). They "+
		"share one workspace and are out of use together: %s.\n\n%s\n\nAsk the workspace owner to check OpenAI's "+
		"email and billing; only a workspace owner can reactivate it. Adding credits or using a limit reset does not "+
		"bring the accounts back. They stay off until you turn them on again on the Models page; \"Check again\" "+
		"there reads their limits once without turning them on.", at.UTC().Format("2006-01-02 15:04"),
		strings.Join(accounts, ", "), used)
}

// secretWords are what may hold a secret in a provider's words: a bearer token, an API key, a JWT, and any long run
// of key-like characters. They are replaced before the words are kept (issue #1414, row 1).
var secretWords = regexp.MustCompile(`(?i)bearer\s+\S+|\bsk-[a-z0-9_\-]{6,}|` +
	`\beyJ[a-z0-9_\-]+\.[a-z0-9_\-]+\.?[a-z0-9_\-]*|[a-z0-9_\-+/=]{32,}`)

// OffReason is the provider's code and message as kept for why an account is off: secrets removed, one line, at most
// maxOffReason characters.
func OffReason(reason string) string {
	reason = secretWords.ReplaceAllString(reason, "[removed]")
	reason = strings.Join(strings.Fields(reason), " ")

	if utf8.RuneCountInString(reason) > maxOffReason {
		reason = string([]rune(reason)[:maxOffReason-1]) + "…"
	}

	return reason
}
