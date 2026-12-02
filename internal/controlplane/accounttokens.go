package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// A Claude subscription token the control plane keeps (issue #150): the
// owner pastes the token of `claude setup-token` once and it is a secret of
// the vault, as OpenClaw's `models auth paste-token` keeps one. An OpenCode Go
// key is kept the same way (issue #854), one account a key, and so are an
// OpenRouter key (issue #1216) and a Qoder Personal Access Token (issue #1736). The model
// gateway serves the account with it; it never leaves the control plane, and
// a Claude Code worker gets only its Dispatch's gateway key (issue #381,
// docs/decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md).

// maxAccountTokenBytes bounds what is read as a pasted token.
const maxAccountTokenBytes = 4096

// accountSecretName is the vault's name for an account's token, the same
// form the accounts logged in for the gateway use.
func accountSecretName(accountID string) string {
	return "account-" + strings.ReplaceAll(strings.ToLower(accountID), "_", "-")
}

// accountTokens keeps the accounts whose token the owner pastes.
type accountTokens struct {
	svc   *orchestration.Service
	vault *vault.Service
	// keys reads an account added with a key at once; its zero reads nothing.
	keys   keyReader
	logger *slog.Logger
}

// keyReader reads an account that holds a key again (subscription.Service.Reread) and gives the providers of its
// runtime the list read (VendorModels.UpdateRuntime), so a Qoder account's own list replaces its provider's seed
// when the account is added or refreshed, not at the next hourly reading (issue #1752).
type keyReader struct {
	subs   *subscription.Service
	models *subscription.VendorModels
}

// addReadTimeout bounds reading an account as it is added, which never fails the add: 9router-go's
// qoderPostLoginCatalogTimeout (internal/handlers/oauth/device_qoder_catalog.go).
const addReadTimeout = 10 * time.Second

// reread reads the account again; ok is false when there is nothing to read it with.
func (r keyReader) reread(ctx context.Context, id string) (got subscription.Reading, ok bool, err error) {
	if r.subs == nil {
		return subscription.Reading{}, false, nil
	}

	got, err = r.subs.Reread(ctx, id)
	if err != nil {
		return subscription.Reading{}, false, err
	}

	if got.ListsModels && got.ModelsErr == nil && r.models != nil {
		r.models.UpdateRuntime(ctx, got.Runtime)
	}

	return got, true, nil
}

// afterAdd reads an account just added, at most addReadTimeout; what it could not read is said, not an error.
func (r keyReader) afterAdd(ctx context.Context, id string) (subscription.Reading, bool) {
	ctx, cancel := context.WithTimeout(ctx, addReadTimeout)
	defer cancel()

	got, ok, err := r.reread(ctx, id)
	if err != nil {
		return subscription.Reading{}, false
	}

	return got, ok
}

// describeReading says what reading an account again found, in a line for the owner.
func describeReading(r subscription.Reading) string {
	var parts []string

	switch {
	case !r.ListsModels:
		parts = append(parts, "it lists no models")
	case r.ModelsErr != nil:
		parts = append(parts, "its models could not be read: "+r.ModelsErr.Error())
	default:
		parts = append(parts, fmt.Sprintf("%d models read", len(r.Models)))
	}

	switch {
	case !r.ReadsLimits:
		parts = append(parts, "it gives no limits")
	case r.LimitsErr != nil:
		parts = append(parts, "its limits could not be read: "+r.LimitsErr.Error())
	default:
		parts = append(parts, fmt.Sprintf("%d limits read", len(r.Limits.Windows)))
	}

	return strings.Join(parts, "; ")
}

// accountsAddToken is `accounts add <runtime> <label> --token FILE|-`: an
// account whose token the control plane keeps. The token is read from a file
// or standard input, never an argument, and is not printed.
func (o *owner) accountsAddToken(ctx context.Context, runtime, label, file string) error {
	if !o.vaultReady {
		return fmt.Errorf("%w: the vault has no key; set it up before keeping a token (secrets keygen)", ErrUsage)
	}

	token, err := o.readToken(file)
	if err != nil {
		return err
	}

	a, err := addTokenAccount(ctx, o.svc, o.vault, runtime, label, token)
	if err != nil {
		return err
	}

	o.printf("account %s (%s %s); its token is kept here and the model gateway serves it\n",
		a.ID, a.Runtime, a.Label)

	if got, ok := o.keys.afterAdd(ctx, a.ID); ok {
		o.printf("read now: %s\n", describeReading(got))
	}

	return nil
}

// Add keeps an account whose token the owner pasted on the Models page
// (issue #199): the account `accounts add --token` makes, as OpenClaw's
// `models auth paste-token` and 9router's "Paste token" keep one.
func (a accountTokens) Add(ctx context.Context, runtime, label, token string) (string, error) {
	token = strings.TrimSpace(token)
	if !tokenForm(token) {
		return "", fmt.Errorf("%w: the token is one line without spaces, as `claude setup-token` "+
			"prints it or OpenCode's Console, OpenRouter or Qoder shows a key", orchestration.ErrInvalid)
	}

	added, err := addTokenAccount(ctx, a.svc, a.vault, runtime, label, token)
	if err != nil {
		return "", err
	}

	if got, ok := a.keys.afterAdd(ctx, added.ID); ok && a.logger != nil &&
		(got.ModelsErr != nil || got.LimitsErr != nil) {
		a.logger.WarnContext(ctx, "an account added with a key could not be read in full",
			slog.String("event", "accounts.reread_failed"), slog.String("account", added.ID),
			slog.String("reading", describeReading(got)))
	}

	return added.ID, nil
}

// addTokenAccount makes the account and seals its token in the vault.
func addTokenAccount(ctx context.Context, svc *orchestration.Service, v *vault.Service,
	runtime, label, token string,
) (orchestration.Account, error) {
	// A Qoder account is a Personal Access Token, which the gateway exchanges for a job token (issue #1736): a token
	// of Qoder's OAuth login, which is left out, is refused here rather than at its first chat. The token is not said.
	if runtime == orchestration.QoderRuntime && !qoder.IsPAT(token) {
		return orchestration.Account{}, fmt.Errorf("%w: a Qoder account is a Personal Access Token, which starts "+
			"with pt-; make one in Qoder's settings", orchestration.ErrInvalid)
	}

	a, err := svc.AddTokenAccount(ctx, runtime, label, func(id string) string {
		return vault.Ref(accountSecretName(id))
	})
	if err != nil {
		return orchestration.Account{}, err
	}

	_, err = v.Create(ctx, vault.NewSecret{
		Name: accountSecretName(a.ID), Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: token},
		Metadata: map[string]string{"account": a.ID, "runtime": a.Runtime},
	})
	if err != nil {
		// An account that names a secret that is not there would be placed and fail: it is taken back.
		if removeErr := svc.RemoveAccountLogin(ctx, a.ID); removeErr != nil {
			return orchestration.Account{}, errors.Join(err, removeErr)
		}

		return orchestration.Account{}, fmt.Errorf("keeping the token of account %s: %w", a.ID, err)
	}

	return a, nil
}

// tokenForm says a token is one line without spaces, as `claude setup-token` prints it.
func tokenForm(token string) bool {
	return token != "" && len(token) <= maxAccountTokenBytes && !strings.ContainsAny(token, " \t\r\n")
}

// readToken reads a token from a file or, for "-", standard input: its first line.
func (o *owner) readToken(file string) (string, error) {
	in := o.in

	if file != "-" {
		f, err := os.Open(file) //nolint:gosec // the owner names the file on the server
		if err != nil {
			return "", fmt.Errorf("opening the token's file: %w", err)
		}
		defer f.Close() //nolint:errcheck // read only

		in = f
	}

	raw, err := io.ReadAll(io.LimitReader(in, maxAccountTokenBytes))
	if err != nil {
		return "", fmt.Errorf("reading the token: %w", err)
	}

	line, _, _ := strings.Cut(string(raw), "\n")

	token := strings.TrimSpace(line)
	if !tokenForm(token) {
		return "", fmt.Errorf("%w: the token is one line without spaces, as `claude setup-token` prints it or "+
			"OpenCode's Console shows a key", ErrUsage)
	}

	return token, nil
}
