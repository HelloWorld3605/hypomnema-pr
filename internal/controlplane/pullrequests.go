package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/kl3inIT/hypomnema/internal/controlplane/connproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/pullrequests"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// pullRequests wires the pullrequests.Follower to the control plane's orchestration service, optional GitHub App,
// and vault-backed Connection client factory.
func (c connections) pullRequests(publicURL string, logger *slog.Logger) *pullrequests.Follower {
	var app pullrequests.App
	if c.app != nil {
		app = c.app
	}

	return pullrequests.New(c.svc, app, c.repoClient, publicURL, logger)
}

// repoClient is the client and token to reach repo's host with: its Connection's token and route. A repository
// without a token is orchestration.ErrCannotFollow.
func (c connections) repoClient(ctx context.Context, repo githost.Repo) (*http.Client, string, error) {
	conn, ok, err := c.svc.ConnectionFor(ctx, repo.Host, repo.Path)
	if err != nil {
		return nil, "", err
	}

	if !ok {
		return nil, "", fmt.Errorf("%s/%s: %w", repo.Host, repo.Path, orchestration.ErrCannotFollow)
	}

	opened, err := c.vault.Open(ctx, conn.Secret)
	if err != nil {
		return nil, "", vaultError(err)
	}

	token := opened.Payload[vault.KeyValue]
	if token == "" {
		return nil, "", fmt.Errorf("%s/%s: %w", repo.Host, repo.Path, orchestration.ErrCannotFollow)
	}

	if c.identities == nil {
		return nil, "", fmt.Errorf("no route to %s", repo.Host)
	}

	way, err := c.identities.ways.For(connproxy.Route{Proxy: conn.Proxy, Dial: conn.DialAddress})
	if err != nil {
		return nil, "", err
	}

	return &http.Client{Transport: way}, token, nil
}
