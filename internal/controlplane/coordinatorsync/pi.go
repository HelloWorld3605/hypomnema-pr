package coordinatorsync

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
)

const (
	piStateFile     = ".state.json"
	piInstallPrefix = ".install-"
)

// PiState is persisted in <CoordinatorHome>/pi/.state.json to track the active and previous pi versions and
// automatic retry backoff after a failed install.
type PiState struct {
	Current     string    `json:"current,omitempty"`
	Previous    string    `json:"previous,omitempty"`
	Wanted      string    `json:"wanted,omitempty"`
	Error       string    `json:"error,omitempty"`
	Tries       int       `json:"tries,omitempty"`
	Retry       int       `json:"retry,omitempty"`
	RetryAt     time.Time `json:"retry_at,omitempty"`
	LastAttempt time.Time `json:"last_attempt,omitempty"`
}

// PiResult describes the outcome of SyncPi.
type PiResult struct {
	// Installed is the active pi version after the call (may be the previous version if install failed).
	Installed string
	// Passed is non-empty when the target version is installed and verified, so agentclis can record it as passed.
	Passed string
	// Changed is true when SyncPi switched the active pi symlink.
	Changed bool
	// State is the updated .state.json snapshot.
	State PiState
}

// SyncPi ensures the target pi version is installed under <CoordinatorHome>/pi/versions/<version> and linked
// atomically from <CoordinatorHome>/pi/current.
//
// On any error, the staging directory is removed, current stays on the old version, and the failure + backoff
// are recorded in .state.json.
func SyncPi(ctx context.Context, o Options, target agentclis.HostTarget) (PiResult, error) {
	o = o.withDefaults()
	piRoot := filepath.Join(o.CoordinatorHome, "pi")
	versionsDir := filepath.Join(piRoot, "versions")

	if err := os.MkdirAll(versionsDir, 0o700); err != nil {
		return PiResult{}, fmt.Errorf("creating %s: %w", versionsDir, err)
	}

	_ = chownTree(piRoot, o.CoordinatorUser, o.SkipChown)
	_ = chownTree(versionsDir, o.CoordinatorUser, o.SkipChown)

	st := readPiState(piRoot)
	active := InstalledPiVersion(o.CoordinatorHome)

	if active != "" && st.Current == "" {
		st.Current = active
	}

	if target.Version == "" {
		return PiResult{Installed: active, State: st}, nil
	}

	if !semverPattern.MatchString(target.Version) {
		err := fmt.Errorf("invalid pi version %q", target.Version)

		return PiResult{Installed: active, State: st}, err
	}

	// Already running the target version via current symlink.
	if active == target.Version && hasVersionedPi(piRoot, target.Version) {
		st.Current = target.Version
		st.Wanted = ""
		st.Error = ""
		st.Tries = 0
		st.RetryAt = time.Time{}
		st.Retry = target.Retry
		_ = writePiState(piRoot, st, o.CoordinatorUser, o.SkipChown)

		return PiResult{Installed: target.Version, Passed: target.Version, State: st}, nil
	}

	// Reset retry counter when the target version changes or the owner bumped Retry.
	if st.Wanted != target.Version || target.Retry > st.Retry {
		st.Wanted = target.Version
		st.Error = ""
		st.Tries = 0
		st.RetryAt = time.Time{}
		st.Retry = target.Retry
	}

	now := o.Now().UTC()

	if st.Tries >= MaxTries {
		return PiResult{Installed: active, State: st}, nil
	}

	if !st.RetryAt.IsZero() && now.Before(st.RetryAt) {
		return PiResult{Installed: active, State: st}, nil
	}

	// Install or switch to target.Version.
	if err := installPiVersion(ctx, o, piRoot, target); err != nil {
		st.Wanted = target.Version
		st.Error = err.Error()
		st.Tries++
		st.Retry = target.Retry
		st.LastAttempt = now

		if st.Tries < MaxTries {
			st.RetryAt = now.Add(retryAfter << (st.Tries - 1))
		} else {
			st.RetryAt = time.Time{}
		}

		_ = writePiState(piRoot, st, o.CoordinatorUser, o.SkipChown)
		o.Logger.WarnContext(ctx, "pi install failed; keeping active version",
			slog.String("event", "coordinatorsync.pi_install_failed"),
			slog.String("wanted", target.Version),
			slog.String("installed", active),
			slog.Int("tries", st.Tries),
			slog.String("error", err.Error()))

		return PiResult{Installed: active, State: st}, err
	}

	if active != "" && active != target.Version {
		st.Previous = active
	}

	st.Current = target.Version
	st.Wanted = ""
	st.Error = ""
	st.Tries = 0
	st.RetryAt = time.Time{}
	st.Retry = target.Retry
	st.LastAttempt = now

	if err := writePiState(piRoot, st, o.CoordinatorUser, o.SkipChown); err != nil {
		return PiResult{Installed: target.Version, Passed: target.Version, Changed: true, State: st}, err
	}

	prunePiVersions(piRoot, st.Current, st.Previous)

	o.Logger.InfoContext(ctx, "pi updated",
		slog.String("event", "coordinatorsync.pi_updated"),
		slog.String("version", target.Version),
		slog.String("previous", st.Previous))

	return PiResult{Installed: target.Version, Passed: target.Version, Changed: true, State: st}, nil
}

func installPiVersion(ctx context.Context, o Options, piRoot string, target agentclis.HostTarget) error {
	versionDir := filepath.Join(piRoot, "versions", target.Version)
	piBin := filepath.Join(versionDir, "node_modules", ".bin", "pi")

	// If this version is already present on disk (e.g. rolling back to a fixed previous version), verify it and switch.
	if info, err := os.Stat(piBin); err == nil && !info.IsDir() {
		if err := verifyPiBinary(ctx, o, versionDir, target.Version); err == nil {
			return switchCurrentSymlink(piRoot, target.Version, o.CoordinatorUser, o.SkipChown)
		}
		// Broken directory: remove and reinstall cleanly.
		_ = os.RemoveAll(versionDir)
	}

	stage := filepath.Join(piRoot, fmt.Sprintf("%s%s-%d", piInstallPrefix, target.Version, os.Getpid()))
	_ = os.RemoveAll(stage)

	if err := os.MkdirAll(stage, 0o700); err != nil {
		return fmt.Errorf("creating staging dir: %w", err)
	}

	_ = chownTree(stage, o.CoordinatorUser, o.SkipChown)

	moved := false

	defer func() {
		if !moved {
			_ = os.RemoveAll(stage)
		}
	}()

	env := piCommandEnv(o)

	if target.Version == coordinator.PiPinVersion() {
		if err := stagePinnedPi(stage, o.CoordinatorUser, o.SkipChown); err != nil {
			return err
		}
	} else {
		if err := stageRemotePi(ctx, o, stage, env, target); err != nil {
			return err
		}
	}

	if _, err := runCoordinatorCmd(ctx, o, stage, env,
		"npm", "ci", "--omit=dev", "--no-fund", "--no-audit"); err != nil {
		return fmt.Errorf("npm ci: %w", err)
	}

	if err := verifyPiBinary(ctx, o, stage, target.Version); err != nil {
		return err
	}

	if err := os.Rename(stage, versionDir); err != nil {
		return fmt.Errorf("publishing %s: %w", versionDir, err)
	}

	moved = true

	return switchCurrentSymlink(piRoot, target.Version, o.CoordinatorUser, o.SkipChown)
}

func stagePinnedPi(stage, owner string, skipChown bool) error {
	for _, name := range []string{"package.json", "package-lock.json"} {
		data, err := coordinator.Files.ReadFile(name)
		if err != nil {
			return fmt.Errorf("reading embedded %s: %w", name, err)
		}

		dst := filepath.Join(stage, name)
		if err := os.WriteFile(dst, data, 0o644); err != nil { //nolint:gosec // npm metadata in stage dir
			return fmt.Errorf("writing %s: %w", name, err)
		}

		if err := chownPath(dst, owner, skipChown); err != nil {
			return err
		}
	}

	return nil
}

func stageRemotePi(
	ctx context.Context, o Options, stage string, env []string, target agentclis.HostTarget,
) error {
	if target.URL == "" || target.SHA512 == "" {
		return fmt.Errorf("pi %s has no verified tarball URL or SHA-512 checksum", target.Version)
	}

	if err := downloadAndVerifySHA512(ctx, o.HTTP, target.URL, target.SHA512); err != nil {
		return fmt.Errorf("verifying pi %s tarball: %w", target.Version, err)
	}

	pkg := struct {
		Private      bool              `json:"private"`
		Dependencies map[string]string `json:"dependencies"`
	}{
		Private:      true,
		Dependencies: map[string]string{coordinator.PiPackage: target.Version},
	}

	raw, err := json.MarshalIndent(pkg, "", "  ")
	if err != nil {
		return err
	}

	pkgPath := filepath.Join(stage, "package.json")
	if err := os.WriteFile(pkgPath, append(raw, '\n'), 0o644); err != nil { //nolint:gosec // npm metadata in stage dir
		return fmt.Errorf("writing package.json: %w", err)
	}

	if err := chownPath(pkgPath, o.CoordinatorUser, o.SkipChown); err != nil {
		return err
	}

	if _, err := runCoordinatorCmd(ctx, o, stage, env,
		"npm", "install", "--package-lock-only", "--omit=dev", "--no-fund", "--no-audit"); err != nil {
		return fmt.Errorf("generating package-lock.json: %w", err)
	}

	return nil
}

func downloadAndVerifySHA512(ctx context.Context, client *http.Client, url, wantHex string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %s", url, resp.Status)
	}

	h := sha512.New()
	if _, err := io.Copy(h, resp.Body); err != nil {
		return err
	}

	gotHex := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotHex, strings.TrimSpace(wantHex)) {
		return fmt.Errorf("SHA-512 mismatch: got %s, want %s", gotHex, wantHex)
	}

	return nil
}

func verifyPiBinary(ctx context.Context, o Options, dir, wantVersion string) error {
	bin := filepath.Join(dir, "node_modules", ".bin", "pi")
	env := piCommandEnv(o)

	out, err := runCoordinatorCmd(ctx, o, dir, env, bin, "--version")
	if err != nil {
		return fmt.Errorf("verifying pi --version: %w", err)
	}

	if !versionMatches(string(out), wantVersion) {
		return fmt.Errorf("pi --version reported %q, expected %s", strings.TrimSpace(string(out)), wantVersion)
	}

	return nil
}

func switchCurrentSymlink(piRoot, version, owner string, skipChown bool) error {
	target := filepath.Join("versions", version)
	link := filepath.Join(piRoot, "current")
	tmp := link + ".new"

	_ = os.Remove(tmp)

	if err := os.Symlink(target, tmp); err != nil {
		return fmt.Errorf("creating symlink %s -> %s: %w", tmp, target, err)
	}

	if err := replaceSymlink(tmp, link); err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("switching %s -> %s: %w", link, target, err)
	}

	// Best-effort lchown on parent ownership is not needed for symlinks, but keep skipChown referenced.
	_ = owner
	_ = skipChown

	return nil
}

func piCommandEnv(o Options) []string {
	pathVal := o.NodeBin + ":/usr/bin:/bin"
	if cur := os.Getenv("PATH"); cur != "" && o.Run != nil {
		pathVal = o.NodeBin + string(os.PathListSeparator) + cur
	}

	env := []string{"PATH=" + pathVal}
	if o.CoordinatorHome != "" {
		// Ensure npm writes its cache under the coordinator's writable home rather than inheriting /root from runuser.
		env = append(env, "HOME="+o.CoordinatorHome)
	}

	return env
}

func runCoordinatorCmd(
	ctx context.Context, o Options, dir string, env []string, name string, args ...string,
) ([]byte, error) {
	if o.Run != nil {
		return o.Run(ctx, dir, env, name, args...)
	}

	return defaultRunAsCoordinator(ctx, o.CoordinatorUser, dir, env, name, args...)
}

func hasVersionedPi(piRoot, version string) bool {
	bin := filepath.Join(piRoot, "versions", version, "node_modules", ".bin", "pi")
	info, err := os.Stat(bin)

	return err == nil && !info.IsDir()
}

// InstalledPiVersion reads the active pi version from <CoordinatorHome>/pi/current (falling back to the legacy
// <CoordinatorHome>/pi/node_modules/@earendil-works/pi-coding-agent/package.json layout).
func InstalledPiVersion(coordHome string) string {
	piRoot := filepath.Join(coordHome, "pi")

	// 1. Versioned symlink: $home/pi/current -> versions/<version>
	if dest, err := os.Readlink(filepath.Join(piRoot, "current")); err == nil {
		ver := filepath.Base(dest)
		if semverPattern.MatchString(ver) && hasVersionedPi(piRoot, ver) {
			return ver
		}
	}

	// 2. Legacy layout: $home/pi/node_modules/@earendil-works/pi-coding-agent/package.json
	legacyPkg := filepath.Join(piRoot, "node_modules", "@earendil-works", "pi-coding-agent", "package.json")
	if ver := readPackageVersion(legacyPkg); ver != "" {
		return ver
	}

	// 3. Fallback to legacy $home/pi/package.json if node_modules/.bin/pi exists.
	if info, err := os.Stat(filepath.Join(piRoot, "node_modules", ".bin", "pi")); err == nil && !info.IsDir() {
		raw, err := os.ReadFile(filepath.Join(piRoot, "package.json")) //nolint:gosec // coordinator's pi dir
		if err == nil {
			var pkg struct {
				Dependencies map[string]string `json:"dependencies"`
			}
			if json.Unmarshal(raw, &pkg) == nil {
				return strings.TrimSpace(pkg.Dependencies[coordinator.PiPackage])
			}
		}
	}

	return ""
}

func readPackageVersion(path string) string {
	raw, err := os.ReadFile(path) //nolint:gosec // coordinator's pi dir
	if err != nil {
		return ""
	}

	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return ""
	}

	return strings.TrimSpace(pkg.Version)
}

func readPiState(piRoot string) PiState {
	raw, err := os.ReadFile(filepath.Join(piRoot, piStateFile)) //nolint:gosec // coordinator's pi state file
	if err != nil {
		return PiState{}
	}

	var st PiState
	if err := json.Unmarshal(raw, &st); err != nil {
		return PiState{}
	}

	return st
}

func writePiState(piRoot string, st PiState, owner string, skipChown bool) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}

	return writeAtomic(filepath.Join(piRoot, piStateFile), append(raw, '\n'), 0o600, 0o700, owner, skipChown)
}

func prunePiVersions(piRoot, current, previous string) {
	versionsDir := filepath.Join(piRoot, "versions")

	entries, err := os.ReadDir(versionsDir)
	if err == nil {
		for _, e := range entries {
			name := e.Name()
			if name == current || name == previous {
				continue
			}

			_ = os.RemoveAll(filepath.Join(versionsDir, name))
		}
	}

	// Clean any leftover staging directories.
	rootEntries, err := os.ReadDir(piRoot)
	if err == nil {
		for _, e := range rootEntries {
			if strings.HasPrefix(e.Name(), piInstallPrefix) {
				_ = os.RemoveAll(filepath.Join(piRoot, e.Name()))
			}
		}
	}
}
