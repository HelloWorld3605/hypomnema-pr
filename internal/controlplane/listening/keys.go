package listening

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

// hasKey says whether the vault holds the backend's key and can open it, from the secret's metadata alone: the key
// is not opened, decrypted, to show the page or to choose the backends, only for a call (openKey; review round 1 of
// PR #1385).
func (s *Service) hasKey(ctx context.Context, k *APIKey) bool {
	if s.acc.secrets == nil {
		return false
	}

	info, err := s.acc.secrets.Get(ctx, k.Secret)

	return err == nil && !info.KeyMissing && info.Kind == vault.KindGeneric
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
	s.keys[source+"/"+backend]++
	s.mu.Unlock()

	return nil
}

// keyGeneration is how many keys were saved for a backend: what a call is asked with.
func (s *Service) keyGeneration(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.keys[id]
}

// restKeyed rests a backend after a failure, unless the owner saved another key since the call began: a spent quota
// or a refusal answered to the old key is not the new key's (review round 1 of PR #1385). Inference (finding-level):
// no reference keys a rest by the key; the web search rests each key apart ("A key that is rate limited, refused or
// out of credits rests on its own", web-search-screen.tsx), which this matches.
// The key is checked under the lock the rest is written under, so a key saved in between never inherits the old key's
// rest (review round 2 of PR #1385).
func (s *Service) restKeyed(id string, key int, f *SourceError) time.Time {
	return s.restIf(id, f, func() bool { return s.keys[id] == key })
}
