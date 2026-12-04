package controlplane_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane"
	"github.com/kl3inIT/hypomnema/internal/controlplane/doctor"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

func TestDoctorCommandMissingDatabaseReportsFailWithoutCreatingFile(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "missing.db")
	cfg := controlplane.Config{
		HTTPAddr: "127.0.0.1:1",
		Database: sqlite.Config{Path: dbPath},
	}

	var out bytes.Buffer
	err := controlplane.Command(t.Context(), cfg, []string{"doctor", "--json"}, nil, &out)

	var exitErr *doctor.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 1, exitErr.Code)

	_, statErr := os.Stat(dbPath)
	assert.True(t, os.IsNotExist(statErr), "doctor must not create a missing database file")

	var report doctor.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	assert.False(t, report.OK)
	assert.Equal(t, doctor.StatusFail, report.Status)
}

func TestDoctorCommandMigratedDatabaseJSON(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == platform.PathReady {
			w.WriteHeader(http.StatusNoContent)

			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	dbPath := filepath.Join(t.TempDir(), "hypomnema.db")
	cfg := controlplane.Config{
		HTTPAddr: strings.TrimPrefix(srv.URL, "http://"),
		Database: sqlite.Config{Path: dbPath},
	}

	var migOut bytes.Buffer
	require.NoError(t, controlplane.Migrate(t.Context(), cfg, &migOut))

	var out bytes.Buffer
	err := controlplane.Command(t.Context(), cfg, []string{"doctor", "--json"}, nil, &out)
	// No failures expected (readyz=204, migrated DB=ok; socket/vault/disk are at most warn).
	require.NoError(t, err)

	var report doctor.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	assert.True(t, report.OK)

	var foundDB, foundReady bool
	for _, c := range report.Checks {
		if c.ID == "database.ready" {
			foundDB = true
			assert.Equal(t, doctor.StatusOK, c.Status)
		}

		if c.ID == "controlplane.ready" {
			foundReady = true
			assert.Equal(t, doctor.StatusOK, c.Status)
		}
	}

	assert.True(t, foundDB)
	assert.True(t, foundReady)
}

func TestDoctorCommandBadFlagReturnsUsage(t *testing.T) {
	t.Parallel()

	cfg := controlplane.Config{
		Database: sqlite.Config{Path: filepath.Join(t.TempDir(), "unused.db")},
	}

	var out bytes.Buffer
	err := controlplane.Command(t.Context(), cfg, []string{"doctor", "--bogus"}, nil, &out)
	assert.ErrorIs(t, err, controlplane.ErrUsage)
}
