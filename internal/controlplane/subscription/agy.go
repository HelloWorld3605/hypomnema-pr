package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Antigravity through the official agy CLI on the nodes (issue #1867). The control plane owns the account's tokens
// and their refresh, as for the direct path; a node is given a snapshot of the pair with each request and sends
// nothing of it back (9router-go writes the source connection's pair into the agy home before each spawn,
// internal/handlers/chat/agy_acp_credentials.go and internal/acp/agy/credentials.go).

// AgyCredentials is an Antigravity account's token pair for agy. A token that ends within the vendor's lead (30
// minutes) is refreshed first, so the pair a node writes lives well past a turn and agy never refreshes it itself
// (inference: Google's tokens last an hour; the background refresh keeps the same lead).
func (s *Service) AgyCredentials(ctx context.Context, accountID string) (nodeproto.AgyCredentials, error) {
	a, err := s.Get(ctx, accountID)
	if err != nil {
		return nodeproto.AgyCredentials{}, err
	}

	if a.Runtime != antigravityRuntime {
		return nodeproto.AgyCredentials{}, fmt.Errorf("%w: account %s is not an Antigravity account", ErrNoTokens,
			accountID)
	}

	if a.State != StateActive {
		return nodeproto.AgyCredentials{}, fmt.Errorf("%w: account %s", vault.ErrLoginRequired, accountID)
	}

	if a.AccessTokenExpiresAt != nil && a.AccessTokenExpiresAt.Sub(s.clock.Now()) <= antigravityRefreshLead {
		if err := s.refresh(ctx, a, 0, nil); err != nil && !errors.Is(err, vault.ErrConflict) {
			return nodeproto.AgyCredentials{}, err
		}
	}

	name, ok := vault.NameFromRef(a.SecretRef)
	if !ok {
		return nodeproto.AgyCredentials{}, fmt.Errorf("%w: account %s", ErrNoTokens, accountID)
	}

	opened, err := s.vault.Open(ctx, name)
	if err != nil {
		return nodeproto.AgyCredentials{}, fmt.Errorf("opening the tokens of account %s: %w", accountID, err)
	}

	if opened.LoginRequired {
		return nodeproto.AgyCredentials{}, fmt.Errorf("%w: account %s", vault.ErrLoginRequired, accountID)
	}

	creds := nodeproto.AgyCredentials{
		AccessToken: opened.Payload[vault.KeyAccessToken], RefreshToken: opened.Payload[vault.KeyRefreshToken],
	}
	if opened.AccessTokenExpiresAt != nil {
		creds.Expiry = *opened.AccessTokenExpiresAt
	}

	if creds.AccessToken == "" || creds.RefreshToken == "" {
		return nodeproto.AgyCredentials{}, fmt.Errorf("%w: account %s has no token pair for agy", ErrNoTokens,
			accountID)
	}

	return creds, nil
}

// AgyUsage reads an account's quota on a node with `agy -p /usage` (issue #1867): agy's print envelope, or ok false
// when the account's provider is served direct and its limits are read as before.
type AgyUsage interface {
	ReadUsage(ctx context.Context, accountID string) (envelope []byte, ok bool, err error)
}

// SetAgyUsage has the Antigravity limits read through the nodes when the provider is on agy.
func (a *Antigravity) SetAgyUsage(u AgyUsage) { a.usage = u }

// AgyUsageError is a failed reading on a node, of the kind the node gave it (nodeproto.AgyErr*).
type AgyUsageError struct {
	Kind    string
	Message string
}

func (e *AgyUsageError) Error() string { return "agy /usage on a node: " + e.Message }

// Is reads an auth failure as the vendor refusing the token for its limits, as a 401 of the direct call is.
func (e *AgyUsageError) Is(target error) bool {
	return target == ErrLimitsRefused && (e.Kind == nodeproto.AgyErrAuth || e.Kind == nodeproto.AgyErrPolicy)
}

// usageWindows reads agy's /usage envelope (Orca's parseAntigravityUsageEnvelope, verified on agy 1.2.11): status
// SUCCESS, command usage, and its data's groups of buckets. The buckets are the summary's of the direct path in
// agy's snake_case, so they are read by the same rules (quotaSummary.windows).
func usageWindows(envelope []byte) ([]Window, error) {
	var v struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						ID                string   `json:"id"`
						Name              string   `json:"name"`
						Window            string   `json:"window"`
						RemainingFraction *float64 `json:"remaining_fraction"`
						ResetTime         string   `json:"reset_time"`
						Disabled          bool     `json:"disabled"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}

	if err := json.Unmarshal(envelope, &v); err != nil {
		return nil, fmt.Errorf("agy's usage does not parse: %w", err)
	}

	if v.Status != "SUCCESS" || v.Command.Name != "usage" {
		return nil, fmt.Errorf("agy's answer is not a usage reply (status %q, command %q)", v.Status, v.Command.Name)
	}

	var summary quotaSummary

	for _, g := range v.Command.Data.Groups {
		group := quotaGroup{DisplayName: g.Name}

		for _, b := range g.Buckets {
			group.Buckets = append(group.Buckets, struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				Disabled          bool     `json:"disabled"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
			}{
				BucketID: b.ID, DisplayName: b.Name, Window: strings.ToLower(b.Window), Disabled: b.Disabled,
				RemainingFraction: b.RemainingFraction, ResetTime: b.ResetTime,
			})
		}

		summary.Groups = append(summary.Groups, group)
	}

	windows := summary.windows()
	if len(windows) == 0 {
		return nil, errors.New("agy's usage named no window") //nolint:err113 // A name, as the direct path's.
	}

	return windows, nil
}

// WithAgyUsage has the Antigravity vendor read its accounts' limits through the nodes while the provider is on agy.
func (s *Service) WithAgyUsage(u AgyUsage) *Service {
	if a, ok := s.vendors[antigravityRuntime].(*Antigravity); ok {
		a.SetAgyUsage(u)
	}

	return s
}
