package controlplane

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: the AWS cost source names its Connection as "aws:<label>"; the account it reads is the account of that
// Connection's role, and its session the role's. A Connection of another kind, or one that does not exist, has no
// account.
func TestTheAWSCostSourceReadsTheAccountOfItsConnection(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	_, err = svc.SaveServiceConnection(t.Context(), orchestration.Connection{
		Integration: "aws", Label: "main-read", Account: "123456789012", Secret: "integration-aws-main",
		Address: "arn:aws:iam::123456789012:role/hypomnema/read",
	}, nil)
	require.NoError(t, err)

	var asked []string

	accounts := awsCostAccounts{svc: svc, roles: func(label string) aws.CredentialsProvider {
		asked = append(asked, label)

		return credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "not-a-secret", "")
	}}

	account, err := accounts.Account(t.Context(), "aws:main-read")
	require.NoError(t, err)
	assert.Equal(t, "123456789012", account.ID)
	assert.NotNil(t, account.Credentials)
	assert.Equal(t, []string{"main-read"}, asked, "the session is the Connection's role")

	_, err = accounts.Account(t.Context(), "aws:gone")
	require.ErrorIs(t, err, orchestration.ErrNotFound)

	_, err = accounts.Account(t.Context(), "superset:main")
	require.ErrorIs(t, err, orchestration.ErrInvalid)
}
