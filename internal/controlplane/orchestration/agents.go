package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/connproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Agents using the owner's accounts (issue #103, step 3).
//
// A Connection is used by an agent in one of two ways, and never by default:
//
//   - a Run is given Connections when it is created ("google:work"); its
//     workers may use those and no other. A coordinator may give a Run only
//     what it may use itself.
//   - the coordinator may use, in any chat, the Connections the owner
//     switched on for chats.
//
// A worker's credential to ask for a token is its Dispatch's own key (an
// agent session): made as the offer is sent and revoked when the Dispatch
// settles, as its model gateway key is (issue #107) and as the conventions'
// vault Session per Dispatch. The coordinator's is its own token.

// MaxRunUses bounds the Connections one Run may be given.
const MaxRunUses = 16

// Use names a Connection as it is given to a Run: "google:work".
func Use(integration, label string) string { return integration + ":" + label }

// SplitUse reads "integration:label".
func SplitUse(use string) (integration, label string, ok bool) {
	integration, label, ok = strings.Cut(use, ":")

	return integration, label, ok && integration != "" && ValidConnectionLabel(label)
}

// runUses checks the Connections a new Run asks for and returns them in a
// fixed order. Each must exist; one a coordinator asks for must be switched
// on for chats, and one a Bot asks for must be on its list (issue #169), so
// that it passes on only what it has.
func runUses(ctx context.Context, q *store.Queries, asked []string, byCoordinator bool, bot *Bot,
) ([]string, error) {
	if len(asked) > MaxRunUses {
		return nil, fmt.Errorf("%w: a run uses at most %d accounts", ErrInvalid, MaxRunUses)
	}

	out := make([]string, 0, len(asked))

	for _, use := range asked {
		integration, label, ok := SplitUse(strings.TrimSpace(use))
		if !ok {
			return nil, fmt.Errorf("%w: %q: an account is named integration:label, such as google:work", ErrInvalid, use)
		}

		row, err := q.GetConnection(ctx, store.GetConnectionParams{Integration: integration, Label: label})
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s has no connection %s", ErrNotFound, integration, label)
		}

		if err != nil {
			return nil, fmt.Errorf("reading connection %s:%s: %w", integration, label, err)
		}

		if byCoordinator && row.Chats == 0 {
			return nil, fmt.Errorf("%w: the coordinator may not use %s:%s, so it cannot give it to a run; the owner "+
				"allows it for chats in Settings, Integrations", ErrInvalid, integration, label)
		}

		if bot != nil && !bot.Connections.Allows(Use(integration, label)) {
			return nil, fmt.Errorf("%w: bot %s may not use %s:%s, so it cannot give it to a run; the owner allows it "+
				"on the bot's page", ErrForbidden, bot.Name, integration, label)
		}

		// A worker reads a Connection whole: one the Bot reaches only part of is not passed on (issue #562).
		if bot != nil {
			if _, limited := bot.ScopeOf(Use(integration, label)); limited {
				part := "may read only some dashboards"
				if integration == GitHubIntegration {
					part = "reaches only some repositories"
				}

				return nil, fmt.Errorf("%w: bot %s %s of %s:%s, so it cannot give it to a run", ErrForbidden, bot.Name,
					part, integration, label)
			}
		}

		out = append(out, Use(integration, label))
	}

	slices.Sort(out)

	return slices.Compact(out), nil
}

func joinUses(uses []string) sql.NullString { return nullString(strings.Join(uses, ",")) }

func splitUses(stored sql.NullString) []string {
	if stored.String == "" {
		return nil
	}

	return strings.Split(stored.String, ",")
}

// toolsOf names the tools the Integrations of a Run's Connections are called
// with: what a node must have to take the Run's work.
func toolsOf(uses []string) []string {
	var out []string

	for _, use := range uses {
		integration, _, _ := SplitUse(use)
		// A tool only for Bots is not asked of a node: a worker reaches that account with its own token (#685).
		if def, ok := agenttool.Of(integration); ok && !def.BotsOnly && !slices.Contains(out, def.Name) {
			out = append(out, def.Name)
		}
	}

	return out
}

// SetConnectionChats says whether the coordinator may use a Connection in
// chats.
func (s *Service) SetConnectionChats(ctx context.Context, integration, label string, allowed bool) (Connection, error) {
	err := s.write(ctx, func(q *store.Queries, now int64) error {
		chats := int64(0)
		if allowed {
			chats = 1
		}

		n, err := q.SetConnectionChats(ctx, store.SetConnectionChatsParams{
			Chats: chats, Now: now, Integration: integration, Label: label,
		})
		if err != nil {
			return fmt.Errorf("changing connection %s:%s: %w", integration, label, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: %s has no connection %s", ErrNotFound, integration, label)
		}

		return nil
	})
	if err != nil {
		return Connection{}, err
	}

	return s.ConnectionOf(ctx, integration, label)
}

// SetConnectionProxy sets the proxy a Connection's requests go through (issue #850), read by connproxy.Parse;
// empty clears it, and the Connection goes direct.
func (s *Service) SetConnectionProxy(ctx context.Context, integration, label, proxy string) (Connection, error) {
	address, err := connproxy.Parse(proxy)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetConnectionProxy(ctx, store.SetConnectionProxyParams{
			Proxy: nullString(address), Now: now, Integration: integration, Label: label,
		})
		if err != nil {
			return fmt.Errorf("changing connection %s:%s: %w", integration, label, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: %s has no connection %s", ErrNotFound, integration, label)
		}

		return nil
	})
	if err != nil {
		return Connection{}, err
	}

	return s.ConnectionOf(ctx, integration, label)
}

// SetConnectionDialAddress sets where a Connection's requests are dialed instead of their host's (issue #850),
// read by connproxy.ParseDial; empty clears it.
func (s *Service) SetConnectionDialAddress(ctx context.Context, integration, label, dial string) (Connection, error) {
	address, err := connproxy.ParseDial(dial)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetConnectionDialAddress(ctx, store.SetConnectionDialAddressParams{
			DialAddress: nullString(address), Now: now, Integration: integration, Label: label,
		})
		if err != nil {
			return fmt.Errorf("changing connection %s:%s: %w", integration, label, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: %s has no connection %s", ErrNotFound, integration, label)
		}

		return nil
	})
	if err != nil {
		return Connection{}, err
	}

	return s.ConnectionOf(ctx, integration, label)
}

// AgentSession is a Dispatch's key to the agent API, without the key.
type AgentSession struct {
	ID         string
	DispatchID string
	// Uses are the Connections the key may ask a token for.
	Uses []string
	// ByCoordinator says the Dispatch's Run was created by a coordinator,
	// which could give it only what the owner allowed for chats. Such a key
	// works for a Connection only while that is still allowed: what the owner
	// takes back from the coordinator, its Runs lose too. A key whose Dispatch
	// cannot be found counts as one.
	ByCoordinator bool
	// Scoped are the Connections of Uses that the Bot whose Run it is now
	// reaches only part of (issue #562): a worker reads a Connection whole, so
	// it is not given one of these, even when the Run was made before the
	// scope was set; every one of Uses when that Bot is gone. Read when
	// asked, as ByCoordinator is.
	Scoped []string
	// OwnerReadOnly says the Bot whose Run it is only reads the owner's own accounts (Bot.OwnerAccounts, issue
	// #1023): its workers only read his Google too.
	OwnerReadOnly bool
}

// AddAgentSession makes a Dispatch's key and returns it once; only its hash
// is kept. A key with no Connection opens no account: it says which worker
// asks, which is what the shared browser needs (issue #212).
func (s *Service) AddAgentSession(ctx context.Context, dispatchID string, uses []string) (string, error) {
	if dispatchID == "" {
		return "", fmt.Errorf("%w: an agent session needs its dispatch", ErrInvalid)
	}

	secret, err := bearertoken.Generate(bearertoken.Session)
	if err != nil {
		return "", err
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		// Read in the transaction that makes the key, so a revocation committed before it is seen (issue #996).
		ended, err := q.DispatchCredentialsEnded(ctx, dispatchID)
		if err != nil {
			return fmt.Errorf("checking what dispatch %s's key hangs from: %w", dispatchID, err)
		}

		if ended > 0 {
			return fmt.Errorf("%w: the coordinator token of dispatch %s's run is revoked or its node removed",
				ErrConflict, dispatchID)
		}

		return q.InsertAgentSession(ctx, store.InsertAgentSessionParams{
			ID: s.newID("ags"), KeyHash: bearertoken.Hash(secret), DispatchID: dispatchID,
			Uses: strings.Join(uses, ","), Now: now,
		})
	})
	if err != nil {
		return "", fmt.Errorf("keeping the agent session of dispatch %s: %w", dispatchID, err)
	}

	return secret, nil
}

// AgentSessionOf returns the session a key belongs to; ErrNotFound when the
// key is not one, or was revoked.
func (s *Service) AgentSessionOf(ctx context.Context, secret string) (AgentSession, error) {
	if kind, err := bearertoken.Parse(secret); err != nil || kind != bearertoken.Session {
		return AgentSession{}, fmt.Errorf("%w: not an agent session's key", ErrNotFound)
	}

	row, err := s.read().GetAgentSessionByHash(ctx, bearertoken.Hash(secret))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentSession{}, fmt.Errorf("%w: the agent session ended", ErrNotFound)
	}

	if err != nil {
		return AgentSession{}, fmt.Errorf("reading an agent session: %w", err)
	}

	before := s.clock.Now().Add(-bearertoken.TouchEvery).UnixMilli()
	if !row.LastUsedAt.Valid || row.LastUsedAt.Int64 <= before {
		err := s.write(ctx, func(q *store.Queries, now int64) error {
			return q.TouchAgentSession(ctx, store.TouchAgentSessionParams{Now: now, ID: row.ID, Before: before})
		})
		if err != nil {
			return AgentSession{}, fmt.Errorf("recording the use of agent session %s: %w", row.ID, err)
		}
	}

	byCoordinator, bot, err := s.runOrigin(ctx, row.DispatchID)
	if err != nil {
		return AgentSession{}, err
	}

	var uses []string
	if row.Uses != "" {
		uses = strings.Split(row.Uses, ",")
	}

	session := AgentSession{ID: row.ID, DispatchID: row.DispatchID, Uses: uses, ByCoordinator: byCoordinator}

	if bot != "" {
		b, found, err := botIfAny(ctx, s.read(), bot)
		if err != nil {
			return AgentSession{}, err
		}

		session.OwnerReadOnly = b.ReadsOwnerAccountsOnly()

		// A Bot that is gone cannot say what it may reach: its Run's workers get none of its Connections.
		for _, use := range uses {
			if _, limited := b.ScopeOf(use); !found || limited {
				session.Scoped = append(session.Scoped, use)
			}
		}
	}

	return session, nil
}

// May says whether the session's worker may use a Connection: one its Run
// was given, or the owner gave every worker when its Dispatch was offered
// (dispatchUses), not the owner's own sign-in, while the owner still allows it
// for chats, or for every worker, when a coordinator made the Run, and not one
// its Bot now reaches only part of.
func (a AgentSession) May(c Connection) bool {
	use := Use(c.Integration, c.Label)

	return !c.User() && slices.Contains(a.Uses, use) && (!a.ByCoordinator || c.Chats || c.Workers) &&
		!slices.Contains(a.Scoped, use)
}

// runOrigin reports whether a Dispatch's Run was created by a coordinator,
// and the Bot whose Run it is, if any. It is read when asked, not kept with
// the key. A Dispatch or a Run that is gone answers by a coordinator: the
// stricter of the two.
func (s *Service) runOrigin(ctx context.Context, dispatchID string) (byCoordinator bool, bot string, err error) {
	q := s.read()

	dispatch, err := q.GetDispatch(ctx, dispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, "", nil
	}

	if err != nil {
		return false, "", fmt.Errorf("reading dispatch %s: %w", dispatchID, err)
	}

	task, err := q.GetTask(ctx, dispatch.TaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, "", nil
	}

	if err != nil {
		return false, "", fmt.Errorf("reading task %s: %w", dispatch.TaskID, err)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, "", nil
	}

	if err != nil {
		return false, "", fmt.Errorf("reading run %s: %w", task.RunID, err)
	}

	return run.CoordinatorTokenID.Valid, run.BotID.String, nil
}

// RevokeAgentSessions stops every key of a Dispatch that settled from working;
// none is no error.
func (s *Service) RevokeAgentSessions(ctx context.Context, dispatchID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		_, err := q.RevokeAgentSessionsOfDispatch(ctx, store.RevokeAgentSessionsOfDispatchParams{
			Now: validInt(now), Reason: revokeReason(bearertoken.RevokedDispatchEnded), DispatchID: dispatchID,
		})
		if err != nil {
			return fmt.Errorf("revoking the agent sessions of dispatch %s: %w", dispatchID, err)
		}

		return nil
	})
}

// DispatchesWithAgentSessions lists the Dispatches that have a key that
// still works.
func (s *Service) DispatchesWithAgentSessions(ctx context.Context) ([]string, error) {
	ids, err := s.read().ListDispatchesWithAgentSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing dispatches with agent sessions: %w", err)
	}

	return ids, nil
}
