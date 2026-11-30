package orchestration

import (
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// chainStep is one migration's test in TestMigrationChain. It starts at the version before its migration, applies
// that migration and as few after it as its checks need, and checks the result with SQL there; a way back goes down
// only as far as the migration's test always went. It never migrates to the latest version.
type chainStep struct {
	name string
	// from is the version the step's database starts at.
	from func(t *testing.T) int64
	run  func(t *testing.T, db *sql.DB, p *goose.Provider)
}

// at is a step's version written as a number.
func at(version int64) func(*testing.T) int64 { return func(*testing.T) int64 { return version } }

// chainSteps are TestMigrationChain's steps, in the order of their versions.
//
// To add a migration's test to the chain: write it as a func(t, db, p) that starts at the version before its
// migration, with the rows it needs written by SQL; apply the migration with upOne (or UpTo a later version its
// checks need); check with SQL at that version; and go down no further than its own migration needs. Put it here at
// its version. A test that reads the migrated rows through the current Go API, or with CheckSchema, needs the latest
// version: it stays a test of its own on databaseAt, and only its way back joins the chain (issue #1433).
var chainSteps = []chainStep{
	{"HostTokensGoBack", at(27), testHostTokensGoBack},
	{"LarkBotGoesBack", at(46), testLarkBotGoesBack},
	{"ChatKindsGoBack", at(53), testChatKindsGoBack},
	{"LarkConnectionsGoBack", at(60), testLarkConnectionsGoBack},
	{"AttachmentsGoBack", at(63), testAttachmentsGoBack},
	{"ClaudeShortNamesGoBack", at(69), testClaudeShortNamesGoBack},
	{"CacheWrittenForAnHourGoesBack", at(77), testCacheWrittenForAnHourGoesBack},
	{"LarkTablesGoBack", at(79), testLarkTablesGoBack},
	{"ApprovalRowsGoBack", at(82), testApprovalRowsGoBack},
	{"BotIDsGoBack", at(84), testBotIDsGoBack},
	{"DailyLedgerGoesBack", at(120), testDailyLedgerGoesBack},
	{"VideoLooksGoBack", at(147), testVideoLooksGoBack},
	{"DepartmentsGoBack", at(148), testDepartmentsGoBack},
	{"GmailAndMeetingSourcesGoBack", at(beforeInboxSources), testGmailAndMeetingSourcesGoBack},
}

// TestMigrationChain runs each migration's step on a database at the version before the migration, in version
// order, so that the migrations before each step run once in the package and none after it run at all. It is
// Coder's TestMigrationChain (coder/coder#29460, coderd/database/migrations/migrate_test.go): Coder steps one
// database and each step cleans up its rows; here each step gets a copy of the chain's database at its version
// (sqlitetest.Chain, issue #1152), so its rows never reach another step and the steps run in parallel. Then the
// whole chain goes down and up again once, as Coder's TestMigrate/UpDownUp, for the Down of every migration a
// step's way back no longer runs.
func TestMigrationChain(t *testing.T) {
	t.Parallel()

	var last int64

	for _, step := range chainSteps {
		from := step.from(t)
		require.GreaterOrEqual(t, from, last, "%s is in the order of the versions", step.name)
		last = from

		// Made here, in order, so that each version is migrated from the one before it; each step keeps its copy.
		db, p := databaseAt(t, from)

		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			step.run(t, db, p)
		})
	}

	t.Run("UpDownUp", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, Migrate)})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		p, err := provider(db)
		require.NoError(t, err)

		_, err = p.DownTo(ctx, 0)
		require.NoError(t, err, "every migration goes down")

		version, err := p.GetDBVersion(ctx)
		require.NoError(t, err)
		assert.Zero(t, version)

		_, err = p.Up(ctx)
		require.NoError(t, err, "and up again")
		require.NoError(t, CheckSchema(ctx, db))
	})
}

// upOne applies the next migration, which must be version.
func upOne(t *testing.T, p *goose.Provider, version int64) {
	t.Helper()

	res, err := p.UpByOne(t.Context())
	require.NoError(t, err)
	require.Equal(t, version, res.Source.Version, "the migration the step tests")
}

// upTo migrates up to the migration whose file name ends with suffix, wherever it is numbered.
func upTo(t *testing.T, p *goose.Provider, suffix string) {
	t.Helper()

	_, err := p.UpTo(t.Context(), migrationVersion(t, suffix))
	require.NoError(t, err)
}
