//go:build unix

package ytdlp

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeYtDlp prints version for --version and its arguments, one a line, otherwise.
func fakeYtDlp(version string) []byte {
	return []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo " + version + "; exit 0; fi\nprintf '%s\\n' \"$@\"\n")
}

// denoZip is Deno's release file: a .zip holding the deno program, which prints its version as Deno does.
func denoZip(t *testing.T, version string) []byte {
	t.Helper()

	var buf bytes.Buffer

	w := zip.NewWriter(&buf)

	header := &zip.FileHeader{Name: "deno", Method: zip.Deflate}
	header.SetMode(0o755)

	f, err := w.CreateHeader(header)
	require.NoError(t, err)

	_, err = f.Write([]byte("#!/bin/sh\necho 'deno " + version + " (stable, release, x86_64-unknown-linux-gnu)'\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	return buf.Bytes()
}

// served is a program whose file for this machine is body, served by a test server that counts its fetches.
func served(t *testing.T, name, version, member string, body []byte) (program, *atomic.Int32) {
	t.Helper()

	var fetched atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched.Add(1)

		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	sum := sha256.Sum256(body)

	return program{Name: name, Version: version, Releases: map[string]release{runtime.GOOS + "/" + runtime.GOARCH: {
		URL: server.URL, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(body)), Member: member,
	}}}, &fetched
}

func installer(dir string, programs ...program) *Installer {
	in := New(Config{Dir: dir})
	in.programs = programs

	return in
}

// Both programs are installed once under their versions, and yt-dlp runs with the pinned Deno as its JavaScript
// runtime, named by its path; an Installer started again on the same folder fetches nothing.
func TestRunInstallsBothProgramsOnceAndGivesYtDlpTheirDeno(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	yt, ytFetched := served(t, "yt-dlp", "2026.1.1", "", fakeYtDlp("2026.1.1"))
	dn, dnFetched := served(t, "deno", "9.9.9", "deno", denoZip(t, "9.9.9"))

	in := installer(dir, yt, dn)

	out, _, err := in.Run(t.Context(), "--flat-playlist", "ytsearch8:VETC")
	require.NoError(t, err)

	denoPath := filepath.Join(dir, "deno", "9.9.9", "deno")
	assert.Equal(t, "--js-runtimes\ndeno:"+denoPath+"\n--flat-playlist\nytsearch8:VETC\n", string(out))

	_, _, err = in.Run(t.Context(), "again")
	require.NoError(t, err)

	tools, err := installer(dir, yt, dn).Ensure(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Tools{YtDlp: filepath.Join(dir, "yt-dlp", "2026.1.1", "yt-dlp"), Deno: denoPath}, tools)
	assert.Equal(t, int32(1), ytFetched.Load())
	assert.Equal(t, int32(1), dnFetched.Load())

	_, err = os.Stat(filepath.Join(dir, "yt-dlp", downloadsDir))
	assert.True(t, os.IsNotExist(err), "the download is not kept")
}

// A file that is not the pinned one is deleted and nothing is installed; Run says which programs are missing and
// why, as a program that is not there.
func TestAFileThatIsNotThePinnedOneInstallsNothing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	yt, _ := served(t, "yt-dlp", "2026.1.1", "", fakeYtDlp("2026.1.1"))
	yt.Releases[runtime.GOOS+"/"+runtime.GOARCH] = release{
		URL: yt.Releases[runtime.GOOS+"/"+runtime.GOARCH].URL, SHA256: strings.Repeat("0", 64),
		Bytes: yt.Releases[runtime.GOOS+"/"+runtime.GOARCH].Bytes,
	}
	dn, dnFetched := served(t, "deno", "9.9.9", "deno", denoZip(t, "9.9.9"))

	_, _, err := installer(dir, yt, dn).Run(t.Context(), "ytsearch8:VETC")
	require.ErrorIs(t, err, exec.ErrNotFound)
	assert.Contains(t, err.Error(), "the control plane has not installed its pinned yt-dlp 2026.1.1 and deno 9.9.9")
	assert.Contains(t, err.Error(), "not the pinned "+strings.Repeat("0", 64)+"; nothing was installed")
	assert.Zero(t, dnFetched.Load(), "nothing else is fetched once one program failed")

	_, statErr := os.Stat(filepath.Join(dir, "yt-dlp", "2026.1.1"))
	assert.True(t, os.IsNotExist(statErr), "nothing is installed")
}

// A program that does not say it is the pinned release is not put in place.
func TestAProgramThatIsNotThePinnedReleaseIsNotPutInPlace(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	yt, _ := served(t, "yt-dlp", "2026.1.1", "", fakeYtDlp("2025.1.1"))
	dn, _ := served(t, "deno", "9.9.9", "deno", denoZip(t, "9.9.9"))

	_, err := installer(dir, yt, dn).Ensure(t.Context())
	require.ErrorContains(t, err, `yt-dlp 2026.1.1 says its version is "2025.1.1"`)

	entries, err := os.ReadDir(filepath.Join(dir, "yt-dlp"))
	require.NoError(t, err)
	assert.Empty(t, entries, "neither the program nor its unpacked folder is left")
}

// A new pin is a new folder; the version before is removed once the new one is in place.
func TestANewPinRemovesTheVersionBefore(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	old, _ := served(t, "yt-dlp", "2026.1.1", "", fakeYtDlp("2026.1.1"))
	pinned, _ := served(t, "yt-dlp", "2026.2.2", "", fakeYtDlp("2026.2.2"))
	dn, _ := served(t, "deno", "9.9.9", "deno", denoZip(t, "9.9.9"))

	_, err := installer(dir, old, dn).Ensure(t.Context())
	require.NoError(t, err)

	tools, err := installer(dir, pinned, dn).Ensure(t.Context())
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "yt-dlp", "2026.2.2", "yt-dlp"), tools.YtDlp)

	entries, err := os.ReadDir(filepath.Join(dir, "yt-dlp"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "2026.2.2", entries[0].Name())
}

// The pins have a file for each system the control plane is released for, each with a checksum and a size.
func TestThePinsHaveAFileForEachReleasedSystem(t *testing.T) {
	t.Parallel()

	for _, p := range New(Config{}).programs {
		for _, system := range []string{"linux/amd64", "linux/arm64"} {
			rel, ok := p.Releases[system]
			require.True(t, ok, "%s on %s", p.Name, system)
			assert.Len(t, rel.SHA256, 64)
			assert.Positive(t, rel.Bytes)
			assert.True(t, strings.HasPrefix(rel.URL, "https://github.com/"), rel.URL)
		}
	}
}
