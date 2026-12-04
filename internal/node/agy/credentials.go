package agy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Ported from 9router-go's internal/acp/agy/credentials.go and internal/atomicfile (MIT).

// Credentials are an account's OAuth pair, as the control plane sends them.
type Credentials = nodeproto.AgyCredentials

// AccountDir is the isolated home of one Antigravity account. agy reads its file-backed OAuth token from
// <dir>/.gemini/antigravity-cli/antigravity-oauth-token and its ACP sign-in method from
// <dir>/.gemini/antigravity-cli/cache/acp-auth-state.json.
type AccountDir struct {
	Root string // absolute isolated HOME
}

// NewAccountDir creates, or reuses, an account's home with owner-only folders.
func NewAccountDir(root string) (*AccountDir, error) {
	if root == "" {
		return nil, fmt.Errorf("empty account dir")
	}

	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve account dir: %w", err)
	}

	if err := os.MkdirAll(filepath.Join(abs, ".gemini", "antigravity-cli", "cache"), 0o700); err != nil {
		return nil, fmt.Errorf("create account dir: %w", err)
	}

	return &AccountDir{Root: abs}, nil
}

func (d *AccountDir) appDataDir() string { return filepath.Join(d.Root, ".gemini", "antigravity-cli") }

// WriteCredentials writes agy's file-backed OAuth credential, each file replaced whole. The payload is the shape
// of agy's FileTokenStorage (9router-go, after sidkang/agy-acp).
func (d *AccountDir) WriteCredentials(creds Credentials, now time.Time) error {
	if creds.AccessToken == "" || creds.RefreshToken == "" {
		return fmt.Errorf("incomplete credentials: access and refresh tokens are required")
	}

	cacheDir := filepath.Join(d.appDataDir(), "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return fmt.Errorf("create credential cache dir: %w", err)
	}

	expiry := creds.Expiry
	if expiry.IsZero() || expiry.Before(now) {
		expiry = now.Add(time.Hour)
	}

	expiresIn := max(int(expiry.Sub(now).Seconds()), 60)

	payload, err := json.Marshal(map[string]any{
		"token": map[string]any{
			"access_token":  creds.AccessToken,
			"token_type":    "Bearer",
			"refresh_token": creds.RefreshToken,
			"expiry":        expiry.UTC().Format(time.RFC3339),
			"expires_in":    expiresIn,
		},
		"auth_method": "consumer",
	})
	if err != nil {
		return fmt.Errorf("marshal credential payload: %w", err)
	}

	if err := writeFileAtomic(filepath.Join(d.appDataDir(), "antigravity-oauth-token"), payload, 0o600); err != nil {
		return fmt.Errorf("write credential: %w", err)
	}

	state, err := json.Marshal(map[string]string{"methodId": "oauth-personal"})
	if err != nil {
		return fmt.Errorf("marshal auth state: %w", err)
	}

	if err := writeFileAtomic(filepath.Join(cacheDir, "acp-auth-state.json"), state, 0o600); err != nil {
		return fmt.Errorf("write auth state: %w", err)
	}

	return nil
}

// Clear removes the credential files once the account's worker is gone; the folder stays for the next spawn.
func (d *AccountDir) Clear() error {
	for _, p := range []string{
		filepath.Join(d.appDataDir(), "antigravity-oauth-token"),
		filepath.Join(d.appDataDir(), "cache", "acp-auth-state.json"),
	} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("clear credential: %w", err)
		}
	}

	return nil
}

// writeFileAtomic replaces path through a synced temp file in its folder, so a failure leaves the previous content
// whole; an existing file keeps its mode (9router-go's atomicfile.WriteFile).
func writeFileAtomic(path string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	f, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer os.Remove(tmp) //nolint:errcheck // Gone after the rename.

	if _, err := f.Write(content); err != nil {
		_ = f.Close()

		return err
	}

	if err := f.Chmod(perm); err != nil {
		_ = f.Close()

		return err
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()

		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}

// relayAgentName is the custom agent every gateway pool worker runs as.
const relayAgentName = "hypomnema-relay"

// relayAgent drops agy's default prompt sections and built-in tools, so only the client's tools (through the MCP
// bridge) can act; mainAgent is required for --agent to find it (Hermes plugin design.md 3.1, measured on agy
// 1.2.10; the same fields are read by agy 1.5.24's `agents` listing).
const relayAgent = `---
name: hypomnema-relay
description: Model relay; the client runs every tool.
excludeDefaultComponents: true
inheritMcp: false
mainAgent: true
---
You are a model behind a gateway. Use only the tools you are offered; the client runs them.
`

// WriteRelayAgent writes the custom agent into the account's home, where agy reads agents.
func (d *AccountDir) WriteRelayAgent() error {
	dir := filepath.Join(d.Root, ".gemini", "config", "agents", relayAgentName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create relay agent dir: %w", err)
	}

	return writeFileAtomic(filepath.Join(dir, "agent.md"), []byte(relayAgent), 0o600)
}
