package agentclis

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis/internal/store"
)

// lookup finds a CLI's latest stable release.
type lookup func(ctx context.Context) (Release, error)

const (
	// maxLookupBytes bounds an answer read during a lookup: a GitHub release with its notes and assets, a
	// manifest, a checksum list or a package's metadata.
	maxLookupBytes = 8 << 20
	// maxLookupError bounds the lookup error kept.
	maxLookupError = 500
)

var (
	// stable is a release's version: no alpha, beta or other prerelease (Orca's tag patterns, ^\d+\.\d+\.\d+$).
	stable    = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha512Hex = regexp.MustCompile(`^[0-9a-f]{128}$`)
	codexTag  = regexp.MustCompile(`^rust-v(\d+\.\d+\.\d+)$`)
	ompTag    = regexp.MustCompile(`^v(\d+\.\d+\.\d+)$`)
	// contentRange is a ranged answer's total for the first byte (Orca's /^bytes 0-0\/(\d+)$/).
	contentRange = regexp.MustCompile(`^bytes 0-0/(\d+)$`)
)

// Start looks the CLIs' releases up now and then whenever one is due, an hour after its last lookup, until ctx
// ends; the done channel closes then.
func (s *Service) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})

	go func() {
		defer close(done)

		tick := time.NewTicker(checkEvery)
		defer tick.Stop()

		for {
			s.LookUp(ctx)

			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()

	return done
}

// LookUp looks up each CLI whose last lookup is an hour old or more, or that was never looked up. A failed lookup
// keeps the last good release and records why.
func (s *Service) LookUp(ctx context.Context) {
	s.lookupMu.Lock()
	defer s.lookupMu.Unlock()

	q := store.New(s.db)

	rows, err := q.ListAgentCLIs(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "reading the agent CLIs' lookups", slog.String("event", "agentclis.read_failed"),
			slog.String("error", err.Error()))

		return
	}

	for _, r := range rows {
		if ctx.Err() != nil {
			return
		}

		if r.LookedAt.Valid && s.now().Sub(time.UnixMilli(r.LookedAt.Int64)) < lookupEvery {
			continue
		}

		find, ok := s.lookups[r.Name]
		if !ok {
			continue
		}

		s.lookUp(ctx, q, r.Name, find)
	}
}

func (s *Service) lookUp(ctx context.Context, q *store.Queries, name string, find lookup) {
	lookCtx, cancel := context.WithTimeout(ctx, s.timeout)
	release, err := find(lookCtx)

	if err == nil && lookCtx.Err() != nil {
		err = lookCtx.Err()
	}

	cancel()

	if ctx.Err() != nil {
		return // the control plane is stopping; this is no failure of the vendor's
	}

	now := s.now().UnixMilli()

	if err == nil {
		err = s.save(ctx, name, release, now)
	}

	if err != nil {
		reason := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			reason = fmt.Sprintf("the lookup took longer than %s", s.timeout)
		}

		if len(reason) > maxLookupError {
			reason = reason[:maxLookupError]
		}

		s.logger.WarnContext(ctx, "an agent CLI's release lookup failed", slog.String("event", "agentclis.lookup_failed"),
			slog.String("cli", name), slog.String("error", reason))

		if err := q.AgentCLILookupFailed(ctx, store.AgentCLILookupFailedParams{
			Now: now, LookupError: sql.NullString{String: reason, Valid: true}, Name: name,
		}); err != nil {
			s.logger.WarnContext(ctx, "recording a failed lookup", slog.String("event", "agentclis.write_failed"),
				slog.String("error", err.Error()))
		}

		return
	}

	s.logger.InfoContext(ctx, "an agent CLI's latest release", slog.String("event", "agentclis.looked_up"),
		slog.String("cli", name), slog.String("version", release.Version))
}

// save keeps a release and makes it the CLI's latest, in one transaction.
func (s *Service) save(ctx context.Context, name string, release Release, now int64) error {
	if !stable.MatchString(release.Version) {
		return fmt.Errorf("%s's latest release %q is not a stable version", name, release.Version)
	}

	if len(release.Files) == 0 {
		return fmt.Errorf("%s %s has no file for any system this fleet runs", name, release.Version)
	}

	raw, err := json.Marshal(release.Files)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // After a commit there is nothing to roll back.

	q := store.New(tx)

	if err := q.SaveAgentCLIRelease(ctx, store.SaveAgentCLIReleaseParams{
		Cli: name, Version: release.Version, Files: string(raw), Now: now,
	}); err != nil {
		return err
	}

	if err := q.AgentCLILookedUp(ctx, store.AgentCLILookedUpParams{
		Latest: sql.NullString{String: release.Version, Valid: true}, Now: now, Name: name,
	}); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	// A release saved again with other files lost its mark: let a node's use mark it again.
	s.passedMu.Lock()
	clear(s.passed)
	s.passedMu.Unlock()

	return nil
}

// claude looks up Claude Code's latest release and its manifest, whose checksums and sizes the native installer
// uses (Orca's claude-managed-runtime.ts). Claude Code's `latest` channel, as Orca, OpenMausBot and Coder follow;
// a fixed version is the way back from a bad one (the design of #919).
func (s *Service) claude(ctx context.Context) (Release, error) {
	text, err := s.get(ctx, s.ends.Claude+"/latest", "")
	if err != nil {
		return Release{}, err
	}

	version := strings.TrimSpace(string(text))
	if !stable.MatchString(version) {
		return Release{}, fmt.Errorf("claude's latest release %q is not a stable version", version)
	}

	var manifest struct {
		Version   string `json:"version"`
		Platforms map[string]struct {
			Binary   string `json:"binary"`
			Checksum string `json:"checksum"`
			Size     int64  `json:"size"`
		} `json:"platforms"`
	}

	if err := s.getJSON(ctx, s.ends.Claude+"/"+version+"/manifest.json", &manifest); err != nil {
		return Release{}, err
	}

	if manifest.Version != version {
		return Release{}, fmt.Errorf("claude %s's manifest names %q", version, manifest.Version)
	}

	files := map[string]File{}

	// The glibc builds: every node seen runs glibc (2026-11-30).
	for system, platform := range map[string]string{
		"linux/amd64": "linux-x64", "linux/arm64": "linux-arm64", "darwin/amd64": "darwin-x64",
		"darwin/arm64": "darwin-arm64",
	} {
		build, ok := manifest.Platforms[platform]
		if !ok {
			continue
		}

		if build.Binary != "claude" || !sha256Hex.MatchString(build.Checksum) || build.Size <= 0 {
			return Release{}, fmt.Errorf("claude %s's manifest has no checksum and size for %s", version, platform)
		}

		files[system] = File{
			URL: s.ends.Claude + "/" + version + "/" + platform + "/claude", SHA256: build.Checksum,
			Binary: "claude", Size: build.Size,
		}
	}

	return Release{Version: version, Files: files}, nil
}

// codexHelpers are the files Codex's package must have beside its command, as its own installer checks (Orca's
// codexPackageExecutables); bwrap is Linux's.
func codexHelpers(os string) []string {
	out := []string{"bin/codex-code-mode-host", "codex-path/rg"}
	if os == "linux" {
		out = append(out, "codex-resources/bwrap")
	}

	return out
}

// codex looks up Codex's latest GitHub release: its whole package for each system, hashed by the release's
// SHA256SUMS (Orca's codex-managed-runtime.ts). Linux takes the static musl build.
func (s *Service) codex(ctx context.Context) (Release, error) {
	assets := map[string]string{
		"linux/amd64":  "codex-package-x86_64-unknown-linux-musl.tar.gz",
		"linux/arm64":  "codex-package-aarch64-unknown-linux-musl.tar.gz",
		"darwin/amd64": "codex-package-x86_64-apple-darwin.tar.gz",
		"darwin/arm64": "codex-package-aarch64-apple-darwin.tar.gz",
	}

	return s.github(ctx, "codex", "openai/codex", codexTag, assets,
		"codex-package_SHA256SUMS", func(system, _ string) File {
			os, _, _ := strings.Cut(system, "/")

			return File{Binary: "bin/codex", Whole: true, Requires: codexHelpers(os)}
		})
}

// omp looks up oh-my-pi's latest GitHub release: one binary for each system, hashed by its SHA256SUMS.txt (Orca's
// omp-managed-runtime.ts; agenttool.Omp, which pins the same files).
func (s *Service) omp(ctx context.Context) (Release, error) {
	assets := map[string]string{
		"linux/amd64": "omp-linux-x64", "linux/arm64": "omp-linux-arm64", "darwin/amd64": "omp-darwin-x64",
		"darwin/arm64": "omp-darwin-arm64",
	}

	return s.github(ctx, "omp", "can1357/oh-my-pi", ompTag, assets,
		"SHA256SUMS.txt", func(_, asset string) File { return File{Binary: asset} })
}

// github looks up a repository's latest release, which GitHub never answers with a draft or a prerelease, and
// names each asset with the checksum its checksum list gives; GitHub's own digest, when present, must agree
// (Orca's github-latest-release.ts).
func (s *Service) github(ctx context.Context, name, repo string, tag *regexp.Regexp, assets map[string]string,
	sums string, file func(system, asset string) File,
) (Release, error) {
	var release struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name   string `json:"name"`
			Size   int64  `json:"size"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}

	if err := s.getJSON(ctx, s.ends.GitHubAPI+"/repos/"+repo+"/releases/latest", &release); err != nil {
		return Release{}, err
	}

	m := tag.FindStringSubmatch(release.TagName)
	if m == nil || release.Draft || release.Prerelease {
		return Release{}, fmt.Errorf("%s's latest release %q is not a stable release", name, release.TagName)
	}

	version := m[1]
	sumsURL := ""

	for _, a := range release.Assets {
		if a.Name == sums {
			sumsURL = a.URL
		}
	}

	if sumsURL == "" {
		return Release{}, fmt.Errorf("%s %s publishes no %s", name, version, sums)
	}

	listed, err := s.checksums(ctx, sumsURL)
	if err != nil {
		return Release{}, fmt.Errorf("%s %s: %w", name, version, err)
	}

	files := map[string]File{}

	for system, asset := range assets {
		i := -1

		for j, a := range release.Assets {
			if a.Name == asset {
				i = j
			}
		}

		if i < 0 {
			continue // no build for that system
		}

		a := release.Assets[i]
		sum := listed[asset]
		digest, hasDigest := strings.CutPrefix(strings.ToLower(a.Digest), "sha256:")

		if !sha256Hex.MatchString(sum) || (hasDigest && digest != sum) || a.Size <= 0 {
			return Release{}, fmt.Errorf("%s %s has no matching checksum for %s", name, version, asset)
		}

		f := file(system, asset)
		f.URL, f.SHA256, f.Size = a.URL, sum, a.Size
		files[system] = f
	}

	return Release{Version: version, Files: files}, nil
}

// checksums reads a checksum list, `<sha256>  <file>` a line.
func (s *Service) checksums(ctx context.Context, url string) (map[string]string, error) {
	text, err := s.get(ctx, url, "")
	if err != nil {
		return nil, err
	}

	out := map[string]string{}

	lines := bufio.NewScanner(strings.NewReader(string(text)))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 2 {
			out[strings.TrimPrefix(fields[1], "*")] = strings.ToLower(fields[0])
		}
	}

	return out, nil
}

// opencodeTargets are opencode's npm packages by system, @opencode/cli-<target>, as its own installer picks them;
// Linux x64 takes the baseline build, which needs no AVX2 (agenttool.Opencode).
var opencodeTargets = map[string]string{
	"linux/amd64": "linux-x64-baseline", "linux/arm64": "linux-arm64", "darwin/amd64": "darwin-x64",
	"darwin/arm64": "darwin-arm64",
}

// opencode looks up opencode's latest npm release and each system's package, checked by npm's SHA-512 integrity;
// the tarball's size is what its server says (Orca's grok-managed-runtime.ts and runtime-download-size.ts).
func (s *Service) opencode(ctx context.Context) (Release, error) {
	var latest struct {
		Version string `json:"version"`
	}

	if err := s.getJSON(ctx, s.ends.NPM+"/@opencode/cli/latest", &latest); err != nil {
		return Release{}, err
	}

	if !stable.MatchString(latest.Version) {
		return Release{}, fmt.Errorf("opencode's latest release %q is not a stable version", latest.Version)
	}

	files := map[string]File{}

	for system, target := range opencodeTargets {
		var pkg struct {
			Version string `json:"version"`
			Dist    struct {
				Tarball   string `json:"tarball"`
				Integrity string `json:"integrity"`
			} `json:"dist"`
		}

		if err := s.getJSON(ctx, s.ends.NPM+"/@opencode/cli-"+target+"/"+latest.Version, &pkg); err != nil {
			return Release{}, err
		}

		sum, ok := npmSHA512(pkg.Dist.Integrity)
		if pkg.Version != latest.Version || !ok || !strings.HasPrefix(pkg.Dist.Tarball, s.ends.NPM+"/") {
			return Release{}, fmt.Errorf("opencode %s has no matching build for %s", latest.Version, target)
		}

		size, err := s.size(ctx, pkg.Dist.Tarball)
		if err != nil {
			return Release{}, err
		}

		files[system] = File{URL: pkg.Dist.Tarball, SHA512: sum, Binary: "package/bin/opencode", Size: size}
	}

	return Release{Version: latest.Version, Files: files}, nil
}

// pi looks up @earendil-works/pi-coding-agent's latest npm release with its SHA-512 integrity and tarball size
// (issue #1813; after opencode above and Orca's grok-managed-runtime.ts and runtime-download-size.ts).
// pi is a pure npm package targeting the control plane's host rather than per-platform node binaries.
func (s *Service) pi(ctx context.Context) (Release, error) {
	var pkg struct {
		Version string `json:"version"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}

	if err := s.getJSON(ctx, s.ends.NPM+"/"+coordinator.PiPackage+"/latest", &pkg); err != nil {
		return Release{}, err
	}

	if !stable.MatchString(pkg.Version) {
		return Release{}, fmt.Errorf("pi's latest release %q is not a stable version", pkg.Version)
	}

	sum, ok := npmSHA512(pkg.Dist.Integrity)
	if !ok || !strings.HasPrefix(pkg.Dist.Tarball, s.ends.NPM+"/") {
		return Release{}, fmt.Errorf("pi %s has no matching npm tarball and integrity", pkg.Version)
	}

	size, err := s.size(ctx, pkg.Dist.Tarball)
	if err != nil {
		return Release{}, err
	}

	return Release{
		Version: pkg.Version,
		Files: map[string]File{
			hostSystem: {URL: pkg.Dist.Tarball, SHA512: sum, Binary: "pi", Size: size},
		},
	}, nil
}

// npmSHA512 is npm's `sha512-<base64>` integrity as hex, as a node takes it (Orca's npmSha512Hex).
func npmSHA512(integrity string) (string, bool) {
	b64, ok := strings.CutPrefix(integrity, "sha512-")
	if !ok {
		return "", false
	}

	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != 64 {
		return "", false
	}

	return hex.EncodeToString(raw), true
}

// agyMinimum is the oldest agy that runs a chat on a home it is given (Orca's ANTIGRAVITY_HOST_ACP_MINIMUM_VERSION,
// antigravity-host-acp.ts); an older latest release is not taken.
var agyMinimum = [3]int{1, 5, 5}

// agy looks up the Antigravity CLI's latest release as its installer does (https://antigravity.google/cli/install.sh,
// read 2026-12-04): one manifest for each platform, {version, url, sha512}, the URL a .tar.gz whose `antigravity` is
// the command. Every platform must name the same version. agy's own updater stays off on the nodes
// (AGY_CLI_DISABLE_AUTO_UPDATE): the fleet names its version.
func (s *Service) agy(ctx context.Context) (Release, error) {
	var version string

	files := map[string]File{}

	for _, system := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"} {
		platform := strings.ReplaceAll(system, "/", "_")

		var manifest struct {
			Version string `json:"version"`
			URL     string `json:"url"`
			SHA512  string `json:"sha512"`
		}

		if err := s.getJSON(ctx, s.ends.Agy+"/manifests/"+platform+".json", &manifest); err != nil {
			return Release{}, err
		}

		if !stable.MatchString(manifest.Version) {
			return Release{}, fmt.Errorf("agy's latest release %q for %s is not a stable version", manifest.Version,
				platform)
		}

		if version == "" {
			version = manifest.Version
		} else if manifest.Version != version {
			return Release{}, fmt.Errorf("agy's manifests name %s and %s", version, manifest.Version)
		}

		if !sha512Hex.MatchString(manifest.SHA512) || !strings.Contains(manifest.URL, ".tar.gz") {
			return Release{}, fmt.Errorf("agy %s's manifest for %s has no .tar.gz and SHA-512", version, platform)
		}

		size, err := s.size(ctx, manifest.URL)
		if err != nil {
			return Release{}, err
		}

		files[system] = File{URL: manifest.URL, SHA512: manifest.SHA512, Binary: "antigravity", Size: size, Whole: true}
	}

	if !atLeast(version, agyMinimum) {
		return Release{}, fmt.Errorf("agy %s is older than %d.%d.%d", version, agyMinimum[0], agyMinimum[1],
			agyMinimum[2])
	}

	return Release{Version: version, Files: files}, nil
}

// atLeast says a stable version is minimum or later.
func atLeast(version string, minimum [3]int) bool {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return false
	}

	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return false
		}

		if n != minimum[i] {
			return n > minimum[i]
		}
	}

	return true
}

// size is a file's size: the length its server gives a HEAD, else the total a ranged GET of its first byte reports,
// as npm's registry answers a HEAD without a length (Orca's runtimeDownloadBytes, runtime-download-size.ts:16-35).
// A size that neither gives fails the lookup.
func (s *Service) size(ctx context.Context, url string) (int64, error) {
	head, err := s.answer(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}

	if head.status != http.StatusOK {
		return 0, fmt.Errorf("the size of %s: %s answered %d", url, http.MethodHead, head.status)
	}

	encoding := head.header.Get("Content-Encoding")
	if head.length > 0 && (encoding == "" || encoding == "identity") {
		return head.length, nil
	}

	ranged, err := s.answer(ctx, http.MethodGet, url, map[string]string{
		"Range": "bytes=0-0", "Accept-Encoding": "identity",
	})
	if err != nil {
		return 0, err
	}

	m := contentRange.FindStringSubmatch(ranged.header.Get("Content-Range"))

	var total int64
	if m != nil {
		total, _ = strconv.ParseInt(m[1], 10, 64)
	}

	if ranged.status != http.StatusPartialContent || total <= 0 {
		return 0, fmt.Errorf("the size of %s is not given (status %d)", url, ranged.status)
	}

	return total, nil
}

// heading is an answer's status and headers, its body left unread.
type heading struct {
	status int
	header http.Header
	length int64
}

// answer sends one request and keeps only its answer's status and headers.
func (s *Service) answer(ctx context.Context, method, url string, headers map[string]string) (heading, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return heading{}, err
	}

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return heading{}, err
	}

	_ = resp.Body.Close()

	return heading{status: resp.StatusCode, header: resp.Header, length: resp.ContentLength}, nil
}

func (s *Service) getJSON(ctx context.Context, url string, v any) error {
	body, err := s.get(ctx, url, "application/json")
	if err != nil {
		return err
	}

	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("reading %s: %w", url, err)
	}

	return nil
}

func (s *Service) get(ctx context.Context, url, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	if strings.HasPrefix(url, s.ends.GitHubAPI+"/") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // Read whole or failed; closing adds nothing.

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", url, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLookupBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", url, err)
	}

	if len(body) > maxLookupBytes {
		return nil, fmt.Errorf("%s answered more than %d MB", url, maxLookupBytes>>20)
	}

	return body, nil
}
