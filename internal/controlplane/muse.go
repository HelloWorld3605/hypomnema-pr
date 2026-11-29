package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening/ytdlp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// The Muse pool (issue #782): the owner's Muse accounts, asked in the shared
// browser's Chrome, each in a browser context of its own, with muse.db and
// muse-media beside the control plane's database. A control plane without the
// browser or the vault's keys has no Muse, and says why.

// museBrowser gives the pool the shared browser's contexts.
type museBrowser struct{ *browser.Engine }

func (b museBrowser) Page(ctx context.Context, key string, cookies []browser.Cookie) (muse.Page, error) {
	return b.Engine.Page(ctx, key, cookies)
}

// openMuse opens the pool, or answers nil with why it cannot be had.
func openMuse(
	ctx context.Context, cfg Config, svc *orchestration.Service, secrets *vault.Service, shared *browser.Engine,
	logger *slog.Logger,
) *muse.Service {
	switch {
	case cfg.BrowserOff:
		logger.InfoContext(ctx, "Muse is off: the shared browser is off", slog.String("event", "muse.off"))

		return nil
	case cfg.VaultKeys == nil:
		logger.InfoContext(ctx, "Muse is off: its accounts' cookies are kept in the vault, which has no key",
			slog.String("event", "muse.off"))

		return nil
	}

	m, err := muse.Open(ctx, filepath.Join(filepath.Dir(cfg.Database.Path), "muse.db"), muse.Config{
		Accounts: svc, Secrets: secrets, Browser: museBrowser{shared}, SecretName: accountSecretName, Logger: logger,
	})
	if err != nil {
		logger.WarnContext(ctx, "Muse cannot be used", slog.String("error", err.Error()))

		return nil
	}

	return m
}

// listeningMuse is the Muse pool as listening asks it; nil when this control plane has none, never a nil pool in
// an interface.
func listeningMuse(pool *muse.Service) listening.Muse {
	if pool == nil {
		return nil
	}

	return pool
}

// listeningBrowser gives the signed-in listening sources the shared browser's contexts (issue #1291).
type listeningBrowser struct{ *browser.Engine }

func (b listeningBrowser) Page(ctx context.Context, key string, cookies []browser.Cookie) (listening.Page, error) {
	return b.Engine.Page(ctx, key, cookies)
}

// listeningAccounts are the shared browser and the vault as the signed-in listening sources keep their accounts with
// them, each nil when this control plane has it off, as Muse is off without them: a vault with no key keeps no
// cookie, and with the browser off only a pasted cookie header signs in.
func listeningAccounts(cfg Config, secrets *vault.Service, shared *browser.Engine) (listening.AccountBrowser,
	listening.Secrets,
) {
	var (
		b listening.AccountBrowser
		v listening.Secrets
	)

	if !cfg.BrowserOff && shared != nil {
		b = listeningBrowser{shared}
	}

	if cfg.VaultKeys != nil {
		v = secrets
	}

	return b, v
}

// listeningSecretName names the vault secret of a listening source's account.
func listeningSecretName(source string) string {
	return "listening-account-" + source
}

// listeningYtDlp is the yt-dlp YouTube's and TikTok's listening reads run (issue #1374): the control plane's own
// pinned yt-dlp and Deno in yt-dlp/ beside the database, installed in the background as ffmpeg is; with
// HYPOMNEMA_YTDLP=0, a yt-dlp that says it is off, wrapping exec.ErrNotFound as a missing program does.
func listeningYtDlp(ctx context.Context, cfg Config, logger *slog.Logger) listening.Command {
	if cfg.YtDlpOff {
		return func(context.Context, ...string) ([]byte, string, error) {
			return nil, "", fmt.Errorf("yt-dlp is off on this control plane (HYPOMNEMA_YTDLP=0): %w", exec.ErrNotFound)
		}
	}

	installer := ytdlp.New(ytdlp.Config{Dir: filepath.Join(filepath.Dir(cfg.Database.Path), "yt-dlp"), Logger: logger})
	installer.Start(ctx)

	return installer.Run
}
