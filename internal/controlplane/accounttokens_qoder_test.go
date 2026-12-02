package controlplane

import (
	"bytes"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder/qodertest"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const qoderPAT = "pt-0123456789abcdefNEVERPRINTED"

// Scenario: issue #1736. The owner adds a Qoder Personal Access Token as an account, on standard input as an
// OpenCode Go key is added. It is never printed, is sealed in the database, and is what the gateway's account
// serves with; a token that is not a PAT (a job or device token of Qoder's OAuth login, left out) is refused, and the
// refusal does not say it. The account's list is read at once and replaces the provider's seed, lite with it
// (issue #1752).
func TestOwnerAddsAQoderPAT(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.PAT = qoderPAT
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	cfg := vaultConfig(t, path, "k1", keygen(t, "k1"))
	cfg.Qoder = stand.Endpoints()

	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := Command(t.Context(), cfg, args, strings.NewReader(stdin), &out)

		return out.String(), err
	}

	_, err := run("jt-a-job-token\n", "accounts", "add", "qoder", "pro", "--token", "-")
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Contains(t, err.Error(), "Personal Access Token")
	assert.NotContains(t, err.Error(), "jt-a-job-token")

	out, err := run(qoderPAT+"\n", "accounts", "add", "qoder", "pro", "--token", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "(qoder pro); its token is kept here and the model gateway serves it")
	assert.NotContains(t, out, qoderPAT)

	id := regexp.MustCompile(`acc_[a-z0-9]+`).FindString(out)
	require.NotEmpty(t, id)
	assert.Contains(t, out, "read now: 4 models read; 1 limits read")
	assert.Equal(t, []string{"cmodel", "dfmodel", "qmodel_latest", "smodel"}, qoderModels(t, path),
		"the account's own list, not the seed")

	out, err = run("", "accounts", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "qoder\tpro\tactive")
	assert.NotContains(t, out, qoderPAT)

	raw, err := os.ReadFile(path) //nolint:gosec // the test's own database
	require.NoError(t, err)
	assert.NotContains(t, string(raw), qoderPAT, "the PAT is sealed")
}

// Scenario: issue #1736. The owner pastes a Qoder PAT on the Models page. The account is there, the PAT is never
// answered, and the gateway's Qoder account serves with it; a token that is not a PAT is refused and nothing is kept.
// The account's own list replaces the provider's seed before the page is answered, lite gone (issue #1752).
func TestOwnerPastesAQoderPATOnTheModelsPage(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.PAT = qoderPAT
	api := newVaultAPI(t, func(cfg *Config) { cfg.Qoder = stand.Endpoints() })
	add := func(body map[string]any) (int, map[string]any, string) {
		status, out, raw, _ := api.call(api.owner, http.MethodPost, "/accounts", body)

		return status, out, raw
	}

	status, _, raw := add(map[string]any{"runtime": "qoder", "label": "pro", "token": "dt-device-token"})
	assert.Equal(t, http.StatusBadRequest, status, raw)
	assert.Contains(t, raw, "Personal Access Token")
	assert.NotContains(t, raw, "dt-device-token")

	status, out, raw := add(map[string]any{"runtime": "qoder", "label": "pro", "token": " " + qoderPAT + "\n"})
	require.Equal(t, http.StatusCreated, status, raw)
	assert.Equal(t, "qoder", out["runtime"])
	assert.NotContains(t, raw, qoderPAT, "the PAT is never answered")

	accounts, err := api.svc.ListAccounts(t.Context())
	require.NoError(t, err)
	require.Len(t, accounts, 1, "nothing is kept for a refused token")

	p, err := api.svc.Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err)
	assert.Equal(t, []string{"cmodel", "dfmodel", "qmodel_latest", "smodel"}, p.Models,
		"the account's own list, not the seed")

	got, err := newSubscriptions(Config{}, api.svc, api.tokens.vault, slog.New(slog.DiscardHandler)).
		Token(t.Context(), orchestration.QoderRuntime, "")
	require.NoError(t, err)
	assert.Equal(t, out["id"], got.AccountID)
	assert.Equal(t, qoderPAT, got.AccessToken)

	_, _, listed, _ := api.call(api.owner, http.MethodGet, "/accounts", nil)
	assert.NotContains(t, listed, qoderPAT)
}

// Scenario: issue #1752. `accounts refresh` of a Qoder account, which holds a PAT and has no token to refresh, reads
// the account again and says so: its list, which now leaves dfmodel out, is the provider's, and its credits are read.
// An account that is not there is still an error.
func TestRefreshingAQoderAccountReadsItAgain(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.PAT = qoderPAT
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	cfg := vaultConfig(t, path, "k1", keygen(t, "k1"))
	cfg.Qoder = stand.Endpoints()

	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := Command(t.Context(), cfg, args, strings.NewReader(stdin), &out)

		return out.String(), err
	}

	out, err := run(qoderPAT+"\n", "accounts", "add", "qoder", "pro", "--token", "-")
	require.NoError(t, err)

	id := regexp.MustCompile(`acc_[a-z0-9]+`).FindString(out)
	require.NotEmpty(t, id)
	require.Contains(t, qoderModels(t, path), "dfmodel")

	stand.Models = stand.Models[:1] // qmodel_latest alone

	out, err = run("", "accounts", "refresh", id)
	require.NoError(t, err)
	assert.Equal(t, "account "+id+" holds a key, which has nothing to refresh; read again: 3 models read; "+
		"1 limits read\n", out)
	assert.Equal(t, []string{"cmodel", "qmodel_latest", "smodel"}, qoderModels(t, path))
	assert.NotContains(t, out, qoderPAT)

	_, err = run("", "accounts", "refresh", "acc_nobody")
	require.ErrorIs(t, err, orchestration.ErrNotFound)
}

// qoderModels are the models of the provider qoder in the database at path, sorted.
func qoderModels(t *testing.T, path string) []string {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	p, err := orchestration.New(db, platform.SystemClock{}, platform.NewID).Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err)

	return slices.Sorted(slices.Values(p.Models))
}
