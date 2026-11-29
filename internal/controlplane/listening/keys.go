package listening

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// The owner's API keys a backend reads with (issue #1293): each kept in the vault as a generic secret, its value
// opened only at the moment of a call and never shown, logged or answered; the page shows only that it is there and
// takes a new one in its place, as the web search's keyed providers keep theirs (websearch pool.go, the Web search
// page's AddKeyDialog). No call checks a key when it is saved: no reference does (issue #1293's design table, research
// note §5b), and the first real search shows the result.

// maxKey is the longest key taken, the web search's (api/openapi.yaml WebSearchNewKey, maxLength 1024).
const maxKey = 1024

// openKey opens the key kept under secret; an error never carries its value.
func (s *Service) openKey(ctx context.Context, secret string) (string, error) {
	if s.acc.secrets == nil {
		return "", Fail(CodeBroken, "this control plane has no vault")
	}

	opened, err := s.acc.secrets.Open(ctx, secret)
	if err != nil {
		return "", err
	}

	key := strings.TrimSpace(opened.Payload[vault.KeyValue])
	if key == "" {
		return "", fmt.Errorf("%w: the secret %s holds no key", vault.ErrNotFound, secret)
	}

	return key, nil
}

// hasKey says whether the vault holds the backend's key and can open it.
func (s *Service) hasKey(ctx context.Context, k *APIKey) bool {
	_, err := s.openKey(ctx, k.Secret)

	return err == nil
}

// SetKey keeps a key for a source's keyed backend in the vault, in place of the one before, and ends the backend's
// rest, so the next search asks it with the new key. The key is never logged nor in an error.
func (s *Service) SetKey(ctx context.Context, source, backend, key string) error {
	key = strings.TrimSpace(key)

	p := s.platform(source)
	if p.Name == "" {
		return fmt.Errorf("%w: no listening source %q", ErrNotFound, source)
	}

	var k *APIKey

	for _, b := range p.Backends {
		if b.Name == backend {
			k = b.Key
		}
	}

	switch {
	case k == nil:
		return fmt.Errorf("%w: %s's backend %q reads without a key", ErrInvalid, source, backend)
	case key == "":
		return fmt.Errorf("%w: the key is empty", ErrInvalid)
	case len(key) > maxKey:
		return fmt.Errorf("%w: the key is longer than %d characters", ErrInvalid, maxKey)
	case s.acc.secrets == nil:
		return fmt.Errorf("%w: this control plane keeps no keys (no vault)", ErrInvalid)
	}

	_, err := s.acc.secrets.Rotate(ctx, k.Secret, vault.Payload{vault.KeyValue: key})
	if errors.Is(err, vault.ErrNotFound) {
		_, err = s.acc.secrets.Create(ctx, vault.NewSecret{
			Name: k.Secret, Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: key},
		})
	}

	if err != nil {
		return fmt.Errorf("keeping %s's key: %w", Label(source), err)
	}

	s.mu.Lock()
	delete(s.resting, source+"/"+backend)
	s.mu.Unlock()

	return nil
}
