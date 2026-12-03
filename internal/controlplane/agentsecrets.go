package controlplane

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// agentSecrets is how every Bot and worker reads the vault's secrets (issue #1785; the owner's decision of
// 2026-12-03): the control plane's own wiring between the agent API, which may not import the vault (issue #66),
// the vault, the record of reads and the masker. A read is recorded, then its values are registered to be masked,
// then they are returned: no value reaches an agent unrecorded, and none reaches it before what the control plane
// keeps can hide it, as GitHub Actions' runner adds a job's secrets to its masker before the job's first step
// (actions/runner src/Runner.Worker/Worker.cs:150-205).
type agentSecrets struct {
	vault *vault.Service
	svc   *orchestration.Service
	mask  *secretmask.Masker
}

var _ agentapi.Secrets = agentSecrets{}

// Names lists the vault's secrets, never a value.
func (a agentSecrets) Names(ctx context.Context) ([]agentapi.SecretName, error) {
	secrets, err := a.vault.List(ctx)
	if err != nil {
		return nil, secretError(err)
	}

	out := make([]agentapi.SecretName, 0, len(secrets))

	for _, s := range secrets {
		keys := []string{vault.KeyValue}
		if s.Kind == vault.KindOAuthTokenSet {
			keys = []string{vault.KeyAccessToken, vault.KeyRefreshToken, vault.KeyIDToken, vault.KeyScope}
		}

		out = append(out, agentapi.SecretName{Name: s.Name, Kind: string(s.Kind), Keys: keys})
	}

	return out, nil
}

// Read opens one secret for an agent. Telegram's two credentials stay write-only for everyone, the owner included
// (#1380), as on the Vault API.
func (a agentSecrets) Read(ctx context.Context, name string, by orchestration.SecretReadBy,
) (map[string]string, error) {
	opened, err := openOwnerSecret(ctx, a.vault, name)
	if err != nil {
		return nil, secretError(err)
	}

	// The version read is recorded, not its value: the masker opens it again when the control plane starts.
	by.VersionID = opened.VersionID

	if err := a.svc.RecordSecretRead(ctx, name, by); err != nil {
		return nil, err
	}

	maskPayload(a.mask, opened.Payload)

	return maps.Clone(opened.Payload), nil
}

// ChatForms are the strings a chat's pi keeps out of its session file (issue #1785, pi-secret-mask.mts): every form
// of every value read through the secret tool in that chat, at the version read, each with the placeholder the file
// keeps in its place. They are values the chat read already, so giving them again is no new read and is not
// recorded. A version that cannot be opened now (its secret deleted) is left out.
func (a agentSecrets) ChatForms(ctx context.Context, chatID string) ([]agentapi.MaskForm, error) {
	reads, err := a.svc.SecretsReadInChat(ctx, chatID)
	if err != nil {
		return nil, err
	}

	var out []agentapi.MaskForm

	seen := map[string]bool{}

	for _, r := range reads {
		opened, err := openRead(ctx, a.vault, r)
		if err != nil {
			continue
		}

		for _, key := range slices.Sorted(maps.Keys(opened.Payload)) {
			if key == vault.KeyScope {
				continue
			}

			label := r.Secret + " v" + strconv.Itoa(opened.Version)
			if key != vault.KeyValue {
				label += " " + key
			}

			for _, f := range secretmask.Forms(opened.Payload[key]) {
				if seen[f.Text] {
					continue
				}

				seen[f.Text] = true

				of := strings.TrimSpace(strings.TrimPrefix(f.Of, "value"))
				if of != "" {
					of = " " + of
				}

				out = append(out, agentapi.MaskForm{Placeholder: "«secret " + label + of + "»", Text: f.Text})
			}
		}
	}

	slices.SortStableFunc(out, func(x, y agentapi.MaskForm) int { return len(y.Text) - len(x.Text) })

	return out, nil
}

// openRead opens the version a read names, or the secret as it is now for a read recorded without one.
func openRead(ctx context.Context, secrets *vault.Service, r orchestration.ReadVersion) (vault.Opened, error) {
	if r.VersionID != "" {
		return secrets.OpenVersion(ctx, r.VersionID)
	}

	return secrets.Open(ctx, r.Secret)
}

// maskReadSecrets registers again, as the control plane starts, the values of every secret an agent read through
// its tool, at the version it read: the masker is memory only, as the runner's and OpenClaw's are
// (src/logging/secret-redaction-registry.ts), and a worker that read a value before a restart still reports after
// it. A rotated secret's earlier versions stay in the vault, so a value read before a rotation is masked. A version
// that cannot be opened now (its secret deleted, a token set's version pruned by a refresh, its root key gone) is
// skipped and named in the log: no value is kept anywhere else to mask it with.
func maskReadSecrets(ctx context.Context, svc *orchestration.Service, secrets *vault.Service,
	mask *secretmask.Masker, logger *slog.Logger,
) {
	reads, err := svc.SecretsReadByTool(ctx)
	if err != nil {
		logger.WarnContext(ctx, "the secrets agents read could not be listed to mask them",
			slog.String("event", "controlplane.secret_mask_failed"), slog.String("error", err.Error()))

		return
	}

	for _, r := range reads {
		opened, err := openRead(ctx, secrets, r)
		if err != nil {
			logger.InfoContext(ctx, "a secret agents read is not masked: it cannot be opened now",
				slog.String("event", "controlplane.secret_mask_skipped"), slog.String("secret", r.Secret),
				slog.String("error", err.Error()))

			continue
		}

		maskPayload(mask, opened.Payload)
	}
}

// maskPayload registers a secret's values to be masked; a token set's scope is not secret (vault.KeyScope) and stays.
func maskPayload(mask *secretmask.Masker, payload vault.Payload) {
	for _, key := range slices.Sorted(maps.Keys(payload)) {
		if key != vault.KeyScope {
			mask.Add(payload[key])
		}
	}
}
