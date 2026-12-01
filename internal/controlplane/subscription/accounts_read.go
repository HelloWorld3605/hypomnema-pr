package subscription

import (
	"context"
	"slices"
	"sync"
)

// accountsReadKey keys the accounts a request read once (WithAccountsRead).
type accountsReadKey struct{}

// accountsRead holds the accounts as the first List of a request read them, and how many lists of models had been
// read then (Service.listsRead).
type accountsRead struct {
	mu        sync.Mutex
	read      bool
	listsRead uint64
	accounts  []Account
}

// WithAccountsRead makes every List of the request of ctx, and every read built on it (servedOf, Get), give the
// accounts its first List read (issue #1582): a request that asks once per model, as GET /gateway/models does, reads
// them once, not once per model. It lives as long as the request: nothing is kept across requests. A request that
// changes an account, or reads one again on purpose to see a change (tokenAmong's stillServes), must not use it, as
// Gitea keeps its request cache to what does not change during the request (modules/cache/context.go,
// WithCacheContext and the warning on GetWithContextCache). A failed read is not kept, as Gitea's
// GetWithEphemeralCache keeps no error: the next List reads again. A list of models read meanwhile, by this request
// or another, may have changed an account (a refreshed token, a refused login): the next List reads them again
// (issue #1595).
func WithAccountsRead(ctx context.Context) context.Context {
	if _, ok := ctx.Value(accountsReadKey{}).(*accountsRead); ok {
		return ctx
	}

	return context.WithValue(ctx, accountsReadKey{}, &accountsRead{})
}

// withoutAccountsRead is ctx without the request's accounts (WithAccountsRead), for work that outlives the request:
// a list of models read in the background reads the accounts as they are then.
func withoutAccountsRead(ctx context.Context) context.Context {
	if _, ok := ctx.Value(accountsReadKey{}).(*accountsRead); !ok {
		return ctx
	}

	return context.WithValue(ctx, accountsReadKey{}, (*accountsRead)(nil))
}

// get is the accounts the request's last List read, reading them with list when none did yet or when a list of
// models was read since (listsRead, read before list is called). Each caller is given its own slice, so that one that
// sorts or trims it changes no other's.
func (r *accountsRead) get(
	ctx context.Context, listsRead uint64, list func(context.Context) ([]Account, error),
) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.read || r.listsRead < listsRead {
		accounts, err := list(ctx)
		if err != nil {
			return nil, err
		}

		r.accounts, r.read, r.listsRead = accounts, true, listsRead
	}

	return slices.Clone(r.accounts), nil
}
