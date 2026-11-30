package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Client tokens (issue #41): the owner's and each coordinator's key to the
// client API, as Omnara's personal access tokens. A token is shown once; only
// its SHA-256 is kept. A coordinator token coordinates the Runs it creates.

// Token is a client token without its secret.
type Token struct {
	ID        string
	Name      string
	Kind      bearertoken.Kind
	CreatedAt time.Time
	RevokedAt *time.Time
	// RevokeReason says why a revoked token stopped (issue #996); empty for a live one or one revoked before
	// reasons were kept.
	RevokeReason bearertoken.RevokeReason
	// LastUsedAt is when the token last authenticated, written at most once an hour (issue #996); nil for one
	// never used since it was kept.
	LastUsedAt *time.Time
	// Chat and Bot are what a Bot token (bearertoken.Bot) is bound to: the
	// chat its pi runs for and the Bot it runs as. Empty for other kinds.
	Chat string
	Bot  string
	// Routine is the Routine whose script's run a Bot token is made for
	// (issue #211); such a token has no chat. Empty for a pi's.
	Routine string
	// RoutineRun is that run: the token works only while the run is live, and what it may do is the run's own
	// snapshot (issue #1023, reviews of #1037).
	RoutineRun string
}

// AddToken records a client token and returns it with its secret, which is
// shown only here.
func (s *Service) AddToken(ctx context.Context, name string, kind bearertoken.Kind) (Token, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !slices.Contains(bearertoken.ClientKinds, kind) {
		return Token{}, "", fmt.Errorf("%w: a token needs a name and a kind (owner or coordinator)", ErrInvalid)
	}

	secret, err := bearertoken.Generate(kind)
	if err != nil {
		return Token{}, "", err
	}

	id := s.newID("tok")

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.InsertClientToken(ctx, store.InsertClientTokenParams{
			ID: id, Name: name, Kind: string(kind), TokenHash: bearertoken.Hash(secret), Now: now,
		}); err != nil {
			return fmt.Errorf("%w: inserting token %q: %w", ErrConflict, name, err)
		}

		return nil
	})
	if err != nil {
		return Token{}, "", fmt.Errorf("adding a token: %w", err)
	}

	t, err := s.GetToken(ctx, id)

	return t, secret, err
}

// GetToken returns one token.
func (s *Service) GetToken(ctx context.Context, id string) (Token, error) {
	row, err := s.read().GetClientToken(ctx, id)
	if err != nil {
		return Token{}, notFound(err, "token", id)
	}

	return tokenFromRow(row), nil
}

// ListTokens returns every token, revoked ones included, by name.
func (s *Service) ListTokens(ctx context.Context) ([]Token, error) {
	rows, err := s.read().ListClientTokens(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing tokens: %w", err)
	}

	out := make([]Token, 0, len(rows))
	for _, r := range rows {
		out = append(out, tokenFromRow(r))
	}

	return out, nil
}

// RevokeToken stops a token from working. Revoking twice is a conflict. A coordinator token takes its children
// with it, each with the reason parent_revoked (issue #996), as Orca revokes a device's children recursively
// (runtime-rpc-mobile-devices.ts): the gateway keys of the chats whose pi runs under it, and the agent sessions and
// gateway keys of the Dispatches of the Runs it created, in the same commit; then the Bot tokens made under it,
// which are kept in memory (they were already refused by their parent's revocation, bottokens.go).
func (s *Service) RevokeToken(ctx context.Context, id string) error {
	var kind bearertoken.Kind

	err := s.writeTx(ctx, func(tx *sql.Tx, q *store.Queries, now int64) error {
		row, err := q.GetClientToken(ctx, id)
		if err != nil {
			return notFound(err, "token", id)
		}

		kind = bearertoken.Kind(row.Kind)

		n, err := q.RevokeClientToken(ctx, store.RevokeClientTokenParams{
			Now: validInt(now), Reason: revokeReason(bearertoken.RevokedByOwner), ID: id,
		})
		if err != nil {
			return fmt.Errorf("revoking token %s: %w", id, err)
		}

		if n != 1 {
			return fmt.Errorf("%w: token %s is already revoked", ErrConflict, id)
		}

		if kind != bearertoken.Coordinator {
			return nil
		}

		if err := q.RevokeAgentSessionsOfCoordinatorToken(ctx, store.RevokeAgentSessionsOfCoordinatorTokenParams{
			Now: validInt(now), Reason: revokeReason(bearertoken.RevokedParentRevoked), TokenID: id,
		}); err != nil {
			return fmt.Errorf("revoking the agent sessions under token %s: %w", id, err)
		}

		if s.gatewayKeys == nil {
			return nil
		}

		return s.gatewayKeys.RevokeCoordinatorKeysTx(ctx, tx, id, now)
	})
	if err != nil {
		return err
	}

	if kind == bearertoken.Coordinator {
		s.endBotTokens(func(b botToken) bool { return b.coordinatorID == id })
	}

	return nil
}

// CoordinatorTokenID returns the id of the coordinator token of that name, revoked or not, which a chat's pi runs
// under: its gateway key names it, and the gateway refuses a key under a revoked one in the transaction that would
// make it, so revoking the token ends the key and no new one is made (issue #996).
func (s *Service) CoordinatorTokenID(ctx context.Context, name string) (string, error) {
	row, err := s.read().GetClientTokenByName(ctx, name)
	if err != nil {
		return "", notFound(err, "coordinator token", name)
	}

	if bearertoken.Kind(row.Kind) != bearertoken.Coordinator {
		return "", fmt.Errorf("%w: token %q is not a coordinator token", ErrInvalid, name)
	}

	return row.ID, nil
}

// AuthenticateToken returns the token a secret belongs to. A malformed,
// unknown or revoked secret is ErrNotFound; the form is checked before the
// database is read.
func (s *Service) AuthenticateToken(ctx context.Context, secret string) (Token, error) {
	found, err := s.lookupCredential(ctx, s.read(), secret, bearertoken.Owner, bearertoken.Coordinator, bearertoken.Bot)

	return found.token, err
}

func (s *Service) authenticateClientToken(
	ctx context.Context, q *store.Queries, kind bearertoken.Kind, hash string,
) (Token, error) {
	row, err := q.GetClientTokenByHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, fmt.Errorf("%w: no token has this secret", ErrNotFound)
	}

	if err != nil {
		return Token{}, fmt.Errorf("authenticating a token: %w", err)
	}

	t := tokenFromRow(row)

	switch {
	case t.RevokedAt != nil:
		return Token{}, fmt.Errorf("%w: token %s is revoked", ErrNotFound, t.ID)
	case t.Kind != kind:
		return Token{}, fmt.Errorf("%w: token %s has another kind", ErrNotFound, t.ID)
	}

	before := s.clock.Now().Add(-bearertoken.TouchEvery).UnixMilli()
	if !row.LastUsedAt.Valid || row.LastUsedAt.Int64 <= before {
		err := s.write(ctx, func(q *store.Queries, now int64) error {
			return q.TouchClientToken(ctx, store.TouchClientTokenParams{Now: now, ID: t.ID, Before: before})
		})
		if err != nil {
			return Token{}, fmt.Errorf("recording the use of token %s: %w", t.ID, err)
		}
	}

	return t, nil
}

func tokenFromRow(r store.ClientToken) Token {
	return Token{
		ID: r.ID, Name: r.Name, Kind: bearertoken.Kind(r.Kind), CreatedAt: millis(r.CreatedAt),
		RevokedAt: optionalTime(r.RevokedAt), RevokeReason: bearertoken.RevokeReason(r.RevokeReason.String),
		LastUsedAt: optionalTime(r.LastUsedAt),
	}
}

// revokeReason is how a reason is stored.
func revokeReason(r bearertoken.RevokeReason) sql.NullString {
	return sql.NullString{String: string(r), Valid: true}
}

// Once makes a client's create safe to repeat (an Idempotency-Key, as
// Omnara's): the same caller and key with the same request returns the first
// result; with another request it is ErrIdempotencyConflict. The zero value
// does nothing.
type Once struct {
	// Caller is the token id; Key is the client's key.
	Caller string
	Key    string
}

// ErrIdempotencyConflict means the key was already used for another request.
var ErrIdempotencyConflict = errors.New("idempotency key was used for another request")

// once runs fn inside the open transaction unless the key has a receipt, in
// which case it returns the stored result. It shares the node calls' receipts.
func once[T any](ctx context.Context, q *store.Queries, now int64, o Once, method string, request any,
	fn func() (T, error),
) (T, error) {
	var out T

	if o.Key == "" {
		return fn()
	}

	if o.Caller == "" {
		return out, fmt.Errorf("%w: an idempotency key needs its caller", ErrInvalid)
	}

	hash, err := requestHash(method, request)
	if err != nil {
		return out, err
	}

	r, err := q.GetReceipt(ctx, store.GetReceiptParams{Caller: o.Caller, RequestID: o.Key})
	if err == nil {
		if r.Method != method || r.PayloadHash != hash {
			return out, fmt.Errorf("%w: key %q", ErrIdempotencyConflict, o.Key)
		}

		if err := json.Unmarshal([]byte(r.Response), &out); err != nil {
			return out, fmt.Errorf("decoding the stored result of %q: %w", o.Key, err)
		}

		return out, nil
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("reading receipt %q: %w", o.Key, err)
	}

	if out, err = fn(); err != nil {
		return out, err
	}

	response, err := json.Marshal(out)
	if err != nil {
		return out, fmt.Errorf("encoding the result: %w", err)
	}

	if err := q.InsertReceipt(ctx, store.InsertReceiptParams{
		Caller: o.Caller, RequestID: o.Key, Method: method, PayloadHash: hash, Response: string(response), Now: now,
	}); err != nil {
		return out, fmt.Errorf("storing receipt %q: %w", o.Key, err)
	}

	return out, nil
}

func requestHash(method string, request any) (string, error) {
	return payloadHash(method, NodeCall{}, request)
}
