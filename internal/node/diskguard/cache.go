package diskguard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const (
	// mtimeInterval is how stale an entry's mtime may be: Go refreshes it on use at most once an hour
	// (cmd/go/internal/cache/cache.go:335-370 at go1.27.4; golangci-lint's copy, internal/go/cache/cache.go:355).
	mtimeInterval = time.Hour
	// goCacheAge is Go's own cut: entries unused for 5 days, plus mtimeInterval (cmd/go/internal/cache/cache.go:426-429;
	// golangci-lint's copy, internal/go/cache/cache.go:434).
	goCacheAge = 5*24*time.Hour + mtimeInterval
	// youngCacheAge is the second pass's floor, taken only while the volume is still below its trim threshold
	// (issue #1017): an entry used in the last 2 hours is kept, with the same mtimeInterval of slack Go's trim adds,
	// so a build in progress keeps what it uses.
	youngCacheAge = 2*time.Hour + mtimeInterval
	// goCacheBatch is how many Go cache entries are unlinked between free-space checks.
	goCacheBatch = 128
)

// regenerableSharedCaches are the node-shared caches under <nodeHome>/cache that do not have a
// specialized trimmer (unlike go-build, golangci-lint, and pnpm-store) and are safe to evict
// oldest-first by mtime under disk pressure while skipping files modified within the last hour
// (ccache src/ccache/storage/local/localstorage.cpp:351-416; act_runner act/artifactcache/handler.go:1265-1341).
// go-mod is intentionally excluded and kept protected.
var regenerableSharedCaches = []string{
	"uv",
	"pip",
	"npm",
	"ccache",
	"xdg",
	"corepack",
	"cargo",
	"rustup",
	"uv-python",
	"ms-playwright",
}

// The first line of the README Go and golangci-lint write in a cache they use (cmd/go/internal/cache/default.go:28,
// 47-50 at go1.27.4; golangci-lint's internal/go/cache/default.go:26,45-48 at v2.15.0). A directory is trimmed only
// when its README starts with its kind's: one that merely has the cache's shape, named by a mistaken GOCACHE or
// GOLANGCI_LINT_CACHE, is left whole (issue #1017).
const (
	goCacheReadme   = "This directory holds cached build artifacts from the Go build system.\n"
	lintCacheReadme = "This directory holds cached build artifacts from golangci-lint.\n"
)

var errNotACache = errors.New("no README of Go's or golangci-lint's cache")

// unconfirmedCaches are the directories already logged as not trimmed for want of a cache's README, so each is
// said once.
var unconfirmedCaches sync.Map

// cacheRoot is a cache of Go's layout and the README that confirms it.
type cacheRoot struct {
	path    string
	readme  string
	managed bool
}

// SharedCacheRoot is the node's shared build-cache root under nodeHome (<nodeHome>/cache), on the same filesystem as
// default worktrees (<nodeHome>/worktrees) so pnpm hardlinks/reflinks stay zero-copy (OpenClaw crabbox-hydrate.yml).
func SharedCacheRoot(nodeHome string) string {
	if nodeHome == "" {
		return ""
	}

	return filepath.Join(filepath.Clean(nodeHome), "cache")
}

// SharedCacheDir is one named cache directory under the node's shared cache root, or "" when nodeHome is empty.
func SharedCacheDir(nodeHome, name string) string {
	root := SharedCacheRoot(nodeHome)
	if root == "" {
		return ""
	}

	return filepath.Join(root, name)
}

type Caches struct {
	Policy       Policy
	WorktreeRoot string
	NodeHome     string
	UserHome     string
	WorkerPath   func() string
	Logger       *slog.Logger

	// measure stands for Policy.Measure of the worktree root when set: a test's free space, which a real volume
	// cannot be made to show.
	measure func(ctx context.Context) (nodeproto.DiskSpace, int64)
}

func (c Caches) space(ctx context.Context) (nodeproto.DiskSpace, int64) {
	if c.measure != nil {
		return c.measure(ctx)
	}
	return c.Policy.Measure(ctx, c.WorktreeRoot)
}

func (c Caches) worktreeVolume() string {
	path, _ := filepath.EvalSymlinks(ExistingDir(c.WorktreeRoot))
	return path
}

// Trim frees room on the worktree volume when free bytes are below the trim threshold or free inodes are below
// floor_inodes, from the caches it manages only: Go's and golangci-lint's build caches (entries unused for
// goCacheAge, oldest first); then the pnpm store's unreferenced packages while idle; then, if still below the
// byte threshold or inode floor, the build caches down to youngCacheAge; then regenerableSharedCaches if still
// needed (issues #1017, #2082, #2119). It reports whether the volume still cannot take work after all of it.
func (c Caches) Trim(ctx context.Context, whileIdle func(func())) (blocked bool) {
	if ctx.Err() != nil {
		return false
	}

	space, _ := c.space(ctx)
	if (space.FreeBytes == nil || *space.FreeBytes >= space.TrimBytes) && !space.LowInodes() {
		return false
	}
	volume := c.worktreeVolume()
	needsRoom := func() bool {
		if !RealDir(volume) || ctx.Err() != nil {
			return false
		}
		space, target := c.space(ctx)
		below := (space.FreeBytes != nil && *space.FreeBytes < target) || space.LowInodes()
		return below && SameVolume(volume, c.worktreeVolume())
	}

	// Without Go's own answer the module cache, which is never trimmed, is not known for sure, so neither cache of
	// Go's layout is trimmed.
	locations, module, err := c.goCaches(ctx)
	if err != nil {
		c.Logger.WarnContext(ctx, "could not locate the Go build cache", slog.Any("error", err))
		locations = nil
	}
	var roots []cacheRoot
	if err == nil {
		roots = c.defaultCaches(ctx, locations)
	}
	var protected []string
	if module != "" {
		protected = append(protected, module)
	}
	if sharedMod := SharedCacheDir(c.NodeHome, "go-mod"); sharedMod != "" {
		protected = append(protected, sharedMod)
	}
	guarded := WithProtection(ctx, protected...)
	trim := func(age time.Duration) {
		for _, root := range roots {
			c.trimGoCache(guarded, root, volume, age, needsRoom)
		}
	}
	trim(goCacheAge)
	if RealDir(c.UserHome) || RealDir(c.NodeHome) {
		attrs := []any{
			slog.String("event", "node.disk_pressure"),
			slog.Int64("floor_bytes", space.FloorBytes),
			slog.Int64("trim_bytes", space.TrimBytes),
		}
		if space.FreeBytes != nil {
			attrs = append(attrs, slog.Int64("free_bytes", *space.FreeBytes))
		}
		if space.FreeInodes != nil {
			attrs = append(attrs, slog.Uint64("free_inodes", *space.FreeInodes),
				slog.Uint64("floor_inodes", space.FloorInodes))
		}
		c.Logger.WarnContext(ctx, "worktree volume is below the disk trim threshold", attrs...)

		if needsRoom() {
			whileIdle(func() {
				if needsRoom() {
					if err := c.prunePnpm(ctx, volume); err != nil {
						c.Logger.WarnContext(ctx, "could not prune the pnpm store", slog.Any("error", err))
					}
				}
			})
		}
	}
	// The 2-hour pass is the low-disk trigger's own (issue #1017): it starts only while the volume is still below
	// its trim threshold, and then stops at the target as the first pass does.
	if after, _ := c.space(ctx); (after.FreeBytes != nil && *after.FreeBytes < after.TrimBytes) || after.LowInodes() {
		trim(youngCacheAge)
	}
	if needsRoom() {
		c.trimSharedCaches(guarded, volume, needsRoom)
	}

	current, _ := c.space(ctx)
	if ctx.Err() != nil || current.AllowsWork() {
		return false
	}
	c.Logger.WarnContext(ctx, "the worktree volume still takes no new work", slog.String("event", "node.disk_blocked"))
	return true
}

// defaultCaches are the caches the guard trims: Go's and golangci-lint's, at the node's shared cache root
// (<nodeHome>/cache/{go-build,golangci-lint}) and at the place each tool uses for the worker's user when nothing names
// another, os.UserCacheDir()/go-build (cmd/go/internal/cache/default.go:80-88 at go1.27.4) and
// os.UserCacheDir()/golangci-lint (golangci-lint's internal/go/cache/default.go:78-86 at v2.15.0). A cache named
// elsewhere, by GOCACHE, Go's env file or GOLANGCI_LINT_CACHE, may be a directory of the owner's that a mistaken
// setting points at, so it is left whole and said once (issue #1017).
func (c Caches) defaultCaches(ctx context.Context, named []string) []cacheRoot {
	var roots []cacheRoot
	addRoot := func(root cacheRoot) {
		root.path = filepath.Clean(root.path)
		if idx := slices.IndexFunc(roots, func(existing cacheRoot) bool { return existing.path == root.path }); idx >= 0 {
			if root.managed {
				roots[idx].managed = true
			}
			return
		}
		roots = append(roots, root)
	}

	if c.NodeHome != "" && filepath.IsAbs(c.NodeHome) {
		addRoot(cacheRoot{path: SharedCacheDir(c.NodeHome, "go-build"), readme: goCacheReadme, managed: true})
		addRoot(cacheRoot{path: SharedCacheDir(c.NodeHome, "golangci-lint"), readme: lintCacheReadme, managed: true})
	}

	base, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(base) {
		if len(roots) == 0 {
			c.Logger.WarnContext(ctx, "could not locate the worker's cache directory", slog.Any("error", err))
			return nil
		}
	} else {
		addRoot(cacheRoot{path: filepath.Join(base, "go-build"), readme: goCacheReadme})
		addRoot(cacheRoot{path: filepath.Join(base, "golangci-lint"), readme: lintCacheReadme})
	}

	if lint := os.Getenv("GOLANGCI_LINT_CACHE"); filepath.IsAbs(lint) {
		named = append(named, filepath.Clean(lint))
	}
	for _, path := range named {
		clean := filepath.Clean(path)
		if slices.ContainsFunc(roots, func(root cacheRoot) bool { return root.path == clean }) {
			continue
		}
		if _, said := unconfirmedCaches.LoadOrStore(clean, true); !said {
			c.Logger.WarnContext(ctx, "not trimming a cache outside its tool's default place",
				slog.String("event", "node.cache_not_default"), slog.String("path", clean))
		}
	}
	return roots
}

type goCacheConfig struct {
	GOCACHE    string
	GOMODCACHE string
}

func (c Caches) goCaches(ctx context.Context) ([]string, string, error) {
	if c.UserHome == "" {
		return nil, "", errors.New("the worker's home directory is unknown")
	}
	paths := []string{filepath.Join(c.UserHome, ".cache", "go-build")}
	if configured := os.Getenv("GOCACHE"); filepath.IsAbs(configured) {
		paths = append(paths, filepath.Clean(configured))
	}
	goBin, err := exec.LookPath(filepath.Join(c.UserHome, ".local", "bin", "go"))
	if err != nil {
		goBin, err = exec.LookPath("go")
		if err != nil {
			return c.fallbackGoCaches(paths, nil)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, goBin, "env", "-json", "GOCACHE", "GOMODCACHE") //nolint:gosec // node's installed Go
	cmd.Dir = c.UserHome
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	output, err := cmd.Output()
	if err != nil {
		return c.fallbackGoCaches(paths, err)
	}
	var config goCacheConfig
	if err := json.Unmarshal(output, &config); err != nil {
		return c.fallbackGoCaches(paths, err)
	}
	if filepath.IsAbs(config.GOCACHE) && !slices.Contains(paths, config.GOCACHE) {
		paths = append(paths, config.GOCACHE)
	}
	return slices.Compact(paths), config.GOMODCACHE, nil
}

func (c Caches) fallbackGoCaches(paths []string, cause error) ([]string, string, error) {
	if dir, err := os.UserCacheDir(); err == nil && filepath.IsAbs(dir) {
		paths = append(paths, filepath.Join(dir, "go-build"))
	}
	settings := make(map[string]string)
	file := os.Getenv("GOENV")
	if file == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			file = filepath.Join(dir, "go", "env")
		}
	}
	if file != "" && file != "off" {
		if !filepath.IsAbs(file) {
			file = filepath.Join(c.UserHome, file)
		}
		info, err := os.Stat(file) //nolint:gosec // the worker's Go configuration
		if err == nil && info.Mode().IsRegular() {
			data, readErr := os.ReadFile(file) //nolint:gosec // the worker's Go configuration
			if readErr == nil {
				for line := range strings.SplitSeq(string(data), "\n") {
					if key, value, ok := strings.Cut(line, "="); ok {
						settings[key] = strings.TrimRight(value, "\r")
					}
				}
			}
		}
	}
	if build := settings["GOCACHE"]; filepath.IsAbs(build) {
		paths = append(paths, filepath.Clean(build))
	}
	if module := os.Getenv("GOMODCACHE"); filepath.IsAbs(module) {
		return slices.Compact(paths), filepath.Clean(module), cause
	}
	if module := settings["GOMODCACHE"]; filepath.IsAbs(module) {
		return slices.Compact(paths), filepath.Clean(module), cause
	}
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		gopath = settings["GOPATH"]
	}
	if dirs := filepath.SplitList(gopath); len(dirs) > 0 && filepath.IsAbs(dirs[0]) {
		return slices.Compact(paths), filepath.Join(dirs[0], "pkg", "mod"), cause
	}
	return slices.Compact(paths), filepath.Join(c.UserHome, "go", "pkg", "mod"), cause
}

func (c Caches) trimGoCache(ctx context.Context, root cacheRoot, worktreeVolume string, age time.Duration,
	needsRoom func() bool,
) {
	if !RealDir(root.path) || !SameVolume(worktreeVolume, root.path) {
		return
	}
	allowed := ""
	if root.managed {
		allowed = root.path
	}
	protected, err := deletionIdentities(ctx, root.path, c.NodeHome, allowed, false)
	if err == nil {
		err = trimGo(ctx, worktreeVolume, root.path, root.readme, time.Now().Add(-age), needsRoom, protected)
	}
	if errors.Is(err, errNotACache) {
		if _, said := unconfirmedCaches.LoadOrStore(root.path, true); !said {
			c.Logger.WarnContext(ctx, "not trimming a directory that is not a confirmed cache",
				slog.String("event", "node.cache_unconfirmed"), slog.String("path", root.path), slog.Any("error", err))
		}
		return
	}
	if err != nil {
		c.Logger.WarnContext(ctx, "could not trim a Go build cache", slog.String("path", root.path), slog.Any("error", err))
	}
}

// confirmedCache checks, through the pinned handle of the cache's directory, that Go or golangci-lint wrote its
// README there: a regular file whose text starts with readme.
func confirmedCache(cache *os.Root, readme string) error {
	info, err := cache.Lstat("README")
	if err != nil || !info.Mode().IsRegular() {
		return errNotACache
	}
	file, err := cache.Open("README")
	if err != nil {
		return errNotACache
	}
	defer file.Close() //nolint:errcheck // read only
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errNotACache
	}
	head := make([]byte, len(readme))
	if _, err := io.ReadFull(file, head); err != nil || string(head) != readme {
		return errNotACache
	}
	return nil
}

type cacheEntry struct {
	bucket     string
	bucketInfo os.FileInfo
	name       string
	info       fs.FileInfo
	executable os.FileInfo
}

func trimGo(ctx context.Context, volumePath, root, readme string, olderThan time.Time, needsRoom func() bool,
	protected []os.FileInfo,
) error {
	if !RealDir(root) || !SameVolume(volumePath, root) || !needsRoom() {
		return nil
	}

	cache, err := OpenRealDir(root)
	if err != nil {
		return err
	}
	defer cache.Close() //nolint:errcheck // directory handle
	mount, err := volumeAt(cache, ".")
	if err != nil {
		return err
	}
	if measured, err := volume(volumePath); err != nil || measured != mount {
		return err
	}
	if err := confirmedCache(cache, readme); err != nil {
		return err
	}
	buckets, err := fs.ReadDir(cache.FS(), ".")
	if err != nil {
		return err
	}

	var candidates []cacheEntry
	for _, bucket := range buckets {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if !bucket.IsDir() || !isHex(bucket.Name(), 2) || checkMountAt(cache, bucket.Name(), mount) != nil {
			continue
		}
		var err error
		candidates, err = scanGoBucket(cache, mount, bucket.Name(), protected, candidates)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	slices.SortFunc(candidates, func(first, second cacheEntry) int {
		return first.info.ModTime().Compare(second.info.ModTime())
	})

	var removalErr error
	for start := 0; start < len(candidates); start += goCacheBatch {
		if !needsRoom() {
			break
		}
		for _, entry := range candidates[start:min(start+goCacheBatch, len(candidates))] {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			if !entry.info.ModTime().Before(olderThan) {
				return removalErr
			}
			err := removeGoEntry(ctx, cache, mount, entry, protected)
			if err != nil && !os.IsNotExist(err) && removalErr == nil {
				removalErr = err
			}
		}
	}

	return removalErr
}

// scanGoBucket lists what Go itself writes in one subdirectory 00..ff of a cache and trims (cmd/go/internal/cache/
// cache.go:117-119,439-467,598-620 at go1.27.4; golangci-lint's copy, internal/go/cache/cache.go:121-123,446-472 at
// v2.15.0): a regular file named <64 lowercase hex>-a or -d whose hash starts with the subdirectory's name, or a -d
// directory holding the one executable Go put there. Nothing else in a cache is ever a candidate.
func scanGoBucket(cache *os.Root, mount mountID, bucket string, protected []os.FileInfo, candidates []cacheEntry) (
	[]cacheEntry, error,
) {
	dir, err := openChild(cache, bucket)
	if err != nil {
		return candidates, err
	}
	defer dir.Close() //nolint:errcheck // directory handle
	info, err := dir.Stat(".")
	if err != nil || sameIdentity(info, protected) || checkMountAt(dir, ".", mount) != nil {
		return candidates, err
	}
	files, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return candidates, err
	}
	for _, file := range files {
		name := file.Name()
		hash, suffix, ok := strings.Cut(name, "-")
		if !ok || (suffix != "a" && suffix != "d") ||
			!strings.HasPrefix(hash, bucket) || !isHex(hash, 64) {
			continue
		}
		entry, err := file.Info()
		if err != nil {
			continue
		}
		candidate := cacheEntry{bucket: bucket, bucketInfo: info, name: name, info: entry}
		if !entry.Mode().IsRegular() {
			if suffix != "d" || !entry.IsDir() || sameIdentity(entry, protected) {
				continue
			}
			candidate.executable = goExecutable(dir, mount, name, entry)
			if candidate.executable == nil {
				continue
			}
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

func goExecutable(bucket *os.Root, mount mountID, name string, expected os.FileInfo) os.FileInfo {
	if checkMountAt(bucket, name, mount) != nil {
		return nil
	}
	dir, err := openChild(bucket, name)
	if err != nil {
		return nil
	}
	defer dir.Close() //nolint:errcheck // directory handle
	if info, err := dir.Stat("."); err != nil || !os.SameFile(info, expected) || checkMountAt(dir, ".", mount) != nil {
		return nil
	}
	files, err := fs.ReadDir(dir.FS(), ".")
	if err != nil || len(files) != 1 || checkMountAt(dir, files[0].Name(), mount) != nil {
		return nil
	}
	file, err := files[0].Info()
	if err != nil || !file.Mode().IsRegular() {
		return nil
	}
	return file
}

func removeGoEntry(ctx context.Context, cache *os.Root, mount mountID, entry cacheEntry,
	protected []os.FileInfo,
) error {
	root, err := openChild(cache, entry.bucket)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	if info, err := root.Stat("."); err != nil || !os.SameFile(info, entry.bucketInfo) {
		return err
	}
	if err := checkMountAt(root, ".", mount); err != nil {
		return err
	}
	info, err := root.Lstat(entry.name)
	if err != nil || !unchangedCacheEntry(info, entry.info) {
		return err
	}
	walk := removalWalk{mount: mount, protected: protected, guard: func(current os.FileInfo) error {
		if unchangedCacheEntry(current, entry.info) ||
			(entry.executable != nil && unchangedCacheEntry(current, entry.executable)) {
			return nil
		}
		return errors.New("cache entry changed")
	}}
	return walk.visit(ctx, root, entry.name, info)
}

func unchangedCacheEntry(current, expected os.FileInfo) bool {
	return os.SameFile(current, expected) && current.Mode().Type() == expected.Mode().Type() &&
		current.ModTime().Equal(expected.ModTime()) && current.Size() == expected.Size()
}

// isHex reports whether name is size lowercase hex digits, as Go and golangci-lint name a cache's subdirectories
// and entries (fmt "%02x" and "%x": cmd/go/internal/cache/cache.go:117-119 at go1.27.4; golangci-lint's
// internal/go/cache/cache.go:121-123 at v2.15.0). A name in upper case is none they write, so it is not deleted.
func isHex(name string, size int) bool {
	if len(name) != size {
		return false
	}

	for _, r := range name {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

type pnpmStoreTarget struct {
	path    string
	allowed string
}

func (c Caches) pnpmStores() []pnpmStoreTarget {
	var targets []pnpmStoreTarget
	if c.NodeHome != "" && filepath.IsAbs(c.NodeHome) {
		shared := SharedCacheDir(c.NodeHome, "pnpm-store")
		targets = append(targets, pnpmStoreTarget{path: shared, allowed: shared})
	}
	if c.UserHome != "" {
		userStore := filepath.Clean(pnpmStore(c.UserHome))
		if !slices.ContainsFunc(targets, func(t pnpmStoreTarget) bool { return t.path == userStore }) {
			targets = append(targets, pnpmStoreTarget{path: userStore})
		}
	}
	return targets
}

func (c Caches) prunePnpm(ctx context.Context, worktreeVolume string) error {
	exe, err := exec.LookPath(filepath.Join(c.UserHome, ".local", "bin", "pnpm"))
	if err != nil {
		exe, err = exec.LookPath("pnpm")
	}
	if err != nil {
		return nil //nolint:nilerr // pnpm is optional on a node without JS/TS repos
	}

	var errs []error
	for _, target := range c.pnpmStores() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.prunePnpmStore(ctx, exe, target.path, target.allowed, worktreeVolume); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c Caches) prunePnpmStore(ctx context.Context, exe, store, allowed, worktreeVolume string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !RealDir(store) || !SameVolume(worktreeVolume, store) {
		return nil
	}
	if err := Protect(ctx, store, c.NodeHome, allowed); err != nil {
		return err
	}

	if err := CheckCacheTree(ctx, store); err != nil {
		return err
	}
	if !ScopeAvailable() {
		return errors.New("pnpm pruning needs filesystem confinement")
	}
	root, err := OpenRealDir(store)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	mount, err := volumeAt(root, ".")
	if err != nil {
		return err
	}
	if work, err := volume(worktreeVolume); err != nil || mount != work {
		return err
	}
	handle, err := root.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close() //nolint:errcheck // directory handle
	cacheName := "." + platform.NewID("prune")
	if err := root.Mkdir(cacheName, 0o700); err != nil {
		return err
	}
	cacheInfo, err := root.Lstat(cacheName)
	if err != nil {
		return err
	}
	cache := filepath.Join(store, cacheName)
	defer func() {
		current, err := os.Lstat(store)
		opened, statErr := handle.Stat()
		if err == nil && statErr == nil && os.SameFile(current, opened) {
			if retained, err := deletionProtection(ctx, cache, c.NodeHome, allowed); err == nil {
				_ = removeAt(ctx, root, cacheName, mount, cacheInfo, retained)
			}
		}
	}()
	if !RealDir(cache) || !SameVolume(worktreeVolume, cache) {
		return errors.New("the isolated pnpm cache is not on the worktree volume")
	}
	probe, err := c.pnpm(ctx, handle, exe, store, cache, "path")
	if err != nil {
		return err
	}
	raw, err := probe.Output()
	if err != nil {
		return fmt.Errorf("pnpm store path: %w", err)
	}

	versioned := strings.TrimSpace(string(raw))
	if filepath.Dir(versioned) != store || !RealDir(versioned) || !SameVolume(worktreeVolume, versioned) {
		return nil
	}

	if err := CheckCacheTree(ctx, store); err != nil {
		return err
	}
	if err := Protect(ctx, store, c.NodeHome, allowed); err != nil {
		return err
	}
	current, err := os.Lstat(store)
	opened, statErr := handle.Stat()
	if err != nil || statErr != nil || !os.SameFile(current, opened) {
		return errors.New("the pnpm store changed")
	}

	prune, err := c.pnpm(ctx, handle, exe, store, cache, "prune")
	if err != nil {
		return err
	}
	if out, err := prune.CombinedOutput(); err != nil {
		return fmt.Errorf("pnpm store prune: %w: %s", err, out)
	}

	return nil
}

func pnpmStore(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "pnpm", "store")
	}
	return filepath.Join(home, ".local", "share", "pnpm", "store")
}

func (c Caches) pnpm(ctx context.Context, handle *os.File, exe, store, cache, action string) (*exec.Cmd, error) {
	args := []string{"--store-dir", store, "store", action}
	cmd, err := ScopedCommand(ctx, []Scope{{Dir: handle}}, exe, args...)
	if err != nil {
		return nil, err
	}
	cmd.Dir = c.UserHome
	corepack := os.Getenv("COREPACK_HOME")
	if corepack == "" {
		if shared := SharedCacheDir(c.NodeHome, "corepack"); shared != "" && RealDir(shared) {
			corepack = shared
		} else {
			corepack = filepath.Join(c.UserHome, ".cache", "node", "corepack")
		}
	}
	cmd.Env = []string{
		"HOME=" + c.UserHome, "PATH=" + c.WorkerPath(), "COREPACK_HOME=" + corepack,
		"COREPACK_ENABLE_NETWORK=0", "CI=true", "NODE_DISABLE_COMPILE_CACHE=1",
		"XDG_CACHE_HOME=" + cache, "XDG_STATE_HOME=" + cache, "XDG_RUNTIME_DIR=" + cache,
		"TMPDIR=" + cache, "TEMP=" + cache, "TMP=" + cache,
	}
	return cmd, nil
}

type sharedCacheHandle struct {
	name      string
	path      string
	root      *os.Root
	mount     mountID
	protected []os.FileInfo
	touched   bool
}

type sharedCacheEntry struct {
	cache *sharedCacheHandle
	rel   []string
	info  fs.FileInfo
}

// trimSharedCaches performs mtime-sorted LRU eviction across all regenerable shared caches under
// <nodeHome>/cache (excluding go-mod, go-build, golangci-lint, and pnpm-store) until needsRoom
// becomes false, always skipping files modified within the last hour (mtimeInterval) so active
// builds are never disrupted (ccache localstorage.cpp:351-416; act_runner artifactcache/handler.go:1265-1341).
func (c Caches) trimSharedCaches(ctx context.Context, worktreeVolume string, needsRoom func() bool) {
	if c.NodeHome == "" || !filepath.IsAbs(c.NodeHome) || !needsRoom() {
		return
	}
	expectedMount, err := volume(worktreeVolume)
	if err != nil {
		return
	}

	var handles []*sharedCacheHandle
	defer func() {
		for _, h := range handles {
			_ = h.root.Close()
		}
	}()

	var candidates []sharedCacheEntry
	for _, name := range regenerableSharedCaches {
		if ctx.Err() != nil {
			return
		}
		dir := SharedCacheDir(c.NodeHome, name)
		if dir == "" || !RealDir(dir) || !SameVolume(worktreeVolume, dir) {
			continue
		}
		protected, err := deletionIdentities(ctx, dir, c.NodeHome, dir, false)
		if err != nil {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not inspect shared cache for trimming",
					slog.String("path", dir), slog.Any("error", err))
			}
			continue
		}
		root, err := OpenRealDir(dir)
		if err != nil {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not open shared cache for trimming",
					slog.String("path", dir), slog.Any("error", err))
			}
			continue
		}
		mount, err := volumeAt(root, ".")
		if err != nil || mount != expectedMount {
			_ = root.Close()
			continue
		}
		h := &sharedCacheHandle{
			name:      name,
			path:      dir,
			root:      root,
			mount:     mount,
			protected: protected,
		}
		handles = append(handles, h)
		candidates = scanSharedCacheDir(ctx, h, root, nil, candidates)
	}

	if len(candidates) == 0 {
		return
	}

	slices.SortFunc(candidates, func(a, b sharedCacheEntry) int {
		if c := a.info.ModTime().Compare(b.info.ModTime()); c != 0 {
			return c
		}
		if c := cmp.Compare(a.cache.name, b.cache.name); c != 0 {
			return c
		}
		return cmp.Compare(strings.Join(a.rel, "/"), strings.Join(b.rel, "/"))
	})

	cutoff := time.Now().Add(-mtimeInterval)
	for _, entry := range candidates {
		if ctx.Err() != nil || !needsRoom() {
			break
		}
		if !entry.info.ModTime().Before(cutoff) {
			break
		}
		if err := removeSharedCacheEntry(ctx, entry); err != nil && !os.IsNotExist(err) {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not remove shared cache entry",
					slog.String("cache", entry.cache.name), slog.Any("error", err))
			}
		} else if err == nil {
			entry.cache.touched = true
		}
	}

	for _, h := range handles {
		if ctx.Err() != nil {
			return
		}
		if h.touched {
			pruneEmptyCacheDirs(ctx, h, h.root)
		}
	}
}

func scanSharedCacheDir(ctx context.Context, h *sharedCacheHandle, dir *os.Root, prefix []string,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	if ctx.Err() != nil {
		return candidates
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		info, err := dir.Lstat(name)
		if err != nil || sameIdentity(info, h.protected) || checkMountAt(dir, name, h.mount) != nil {
			continue
		}
		rel := append(slices.Clone(prefix), name)
		if info.IsDir() {
			child, err := openChild(dir, name)
			if err != nil {
				continue
			}
			if opened, err := child.Stat("."); err == nil && os.SameFile(info, opened) &&
				checkMountAt(child, ".", h.mount) == nil {
				candidates = scanSharedCacheDir(ctx, h, child, rel, candidates)
			}
			_ = child.Close()
			continue
		}
		if info.Mode().IsRegular() {
			candidates = append(candidates, sharedCacheEntry{cache: h, rel: rel, info: info})
		}
	}
	return candidates
}

func removeSharedCacheEntry(ctx context.Context, entry sharedCacheEntry) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(entry.rel) == 0 {
		return nil
	}
	h := entry.cache
	parent := h.root
	var opened []*os.Root
	defer func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}()
	for _, seg := range entry.rel[:len(entry.rel)-1] {
		if err := checkMountAt(parent, seg, h.mount); err != nil {
			return err
		}
		child, err := openChild(parent, seg)
		if err != nil {
			return err
		}
		opened = append(opened, child)
		if err := checkMountAt(child, ".", h.mount); err != nil {
			return err
		}
		parent = child
	}
	fileName := entry.rel[len(entry.rel)-1]
	info, err := parent.Lstat(fileName)
	if err != nil {
		return err
	}
	if !unchangedCacheEntry(info, entry.info) || sameIdentity(info, h.protected) {
		return nil
	}
	if err := checkMountAt(parent, fileName, h.mount); err != nil {
		return err
	}
	if err := parent.Remove(fileName); err != nil {
		if errors.Is(err, os.ErrPermission) {
			if pInfo, statErr := parent.Stat("."); statErr == nil && pInfo.Mode().Perm()&0o200 == 0 {
				if ownerWritable(parent, pInfo) == nil {
					return parent.Remove(fileName)
				}
			}
		}
		return err
	}
	return nil
}

// pruneEmptyCacheDirs removes empty subdirectories beneath dir bottom-up, never removing dir itself.
func pruneEmptyCacheDirs(ctx context.Context, h *sharedCacheHandle, dir *os.Root) {
	if ctx.Err() != nil {
		return
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		name := entry.Name()
		info, err := dir.Lstat(name)
		if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(dir, name, h.mount) != nil {
			continue
		}
		child, err := openChild(dir, name)
		if err != nil {
			continue
		}
		if opened, err := child.Stat("."); err == nil && os.SameFile(info, opened) &&
			checkMountAt(child, ".", h.mount) == nil {
			pruneEmptyCacheDirs(ctx, h, child)
		}
		_ = child.Close()
		// Remove succeeds only if the directory is now empty.
		_ = dir.Remove(name)
	}
}
