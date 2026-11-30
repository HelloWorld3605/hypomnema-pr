package orchestration

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

type credential struct {
	token        Token
	node         Node
	nodeTokenID  string
	routineID    string
	routineRunID string
}

// lookupCredential validates the kind and checksum before looking up the hash
// in the corresponding store, as Omnara's authenticateBearerToken does. q
// carries the caller's transaction when the credential is part of a write.
func (s *Service) lookupCredential(
	ctx context.Context, q *store.Queries, secret string, allowed ...bearertoken.Kind,
) (out credential, err error) {
	kind, err := credentialKind(secret)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrNotFound, err)
	}

	if !slices.Contains(allowed, kind) {
		return out, fmt.Errorf("%w: credential kind %s is not accepted here", ErrNotFound, kind)
	}

	hash := bearertoken.Hash(secret)

	switch kind {
	case bearertoken.Owner, bearertoken.Coordinator:
		out.token, err = s.authenticateClientToken(ctx, q, kind, hash)
	case bearertoken.Bot:
		out.token, err = s.authenticateBotToken(ctx, hash)
	case bearertoken.Node:
		out.node, out.nodeTokenID, err = s.authenticateNodeToken(ctx, q, hash)
	case bearertoken.Run:
		out.routineID, out.routineRunID, err = routinestore.RunOfKeyHashTx(ctx, q, hash)
	default:
		return out, fmt.Errorf("%w: unsupported credential kind %s", ErrNotFound, kind)
	}

	return out, err
}

// Existing node tokens and Routine run keys have no checksum. They use the
// same hash lookup as new credentials of their kind.
func credentialKind(secret string) (bearertoken.Kind, error) {
	switch {
	case strings.HasPrefix(secret, "hyn_"):
		return bearertoken.Node, nil
	case strings.HasPrefix(secret, "hrk_"):
		return bearertoken.Run, nil
	default:
		return bearertoken.Parse(secret)
	}
}
