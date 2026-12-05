package diskguard

import (
	"context"
	"io/fs"
	"time"
)

// CacheAges is what Go's and golangci-lint's build caches hold, by the age of their entries' last use: what the
// record of a blocked node says, so the case of a volume full of young entries can be judged (issue #1472,
// section 6). The cuts are mtimeInterval and youngCacheAge, the ages the trim uses, and goCacheAge.
type CacheAges struct {
	UnderHourBytes        int64 `json:"under_1h_bytes"`
	HourToThreeBytes      int64 `json:"1h_to_3h_bytes"`
	ThreeHoursToFiveBytes int64 `json:"3h_to_5d_bytes"`
	OverFiveDaysBytes     int64 `json:"over_5d_bytes"`
	Entries               int64 `json:"entries"`
	UnconfirmedCaches     int   `json:"unconfirmed_caches,omitempty"`
}

// Ages measures the Go and golangci-lint build caches, through the same pinned handles and README check as Trim, removing nothing.
func (c Caches) Ages(ctx context.Context) *CacheAges {
	locations, _, err := c.goCaches(ctx)
	if err != nil {
		return nil
	}
	now := time.Now()
	ages := &CacheAges{}
	for _, root := range c.defaultCaches(ctx, locations) {
		if ctx.Err() != nil {
			return nil
		}
		if !RealDir(root.path) {
			continue
		}
		if err := measureCache(ctx, root, now, ages); err != nil {
			ages.UnconfirmedCaches++
		}
	}
	return ages
}

func measureCache(ctx context.Context, root cacheRoot, now time.Time, ages *CacheAges) error {
	cache, err := OpenRealDir(root.path)
	if err != nil {
		return err
	}
	defer cache.Close() //nolint:errcheck // directory handle
	mount, err := volumeAt(cache, ".")
	if err != nil {
		return err
	}
	if err := confirmedCache(cache, root.readme); err != nil {
		return err
	}
	buckets, err := fs.ReadDir(cache.FS(), ".")
	if err != nil {
		return err
	}
	var entries []cacheEntry
	for _, bucket := range buckets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bucket.IsDir() && isHex(bucket.Name(), 2) && checkMountAt(cache, bucket.Name(), mount) == nil {
			entries, _ = scanGoBucket(cache, mount, bucket.Name(), nil, entries)
		}
	}
	for _, entry := range entries {
		size := allocated(entry.info)
		if entry.executable != nil {
			size += allocated(entry.executable)
		}
		ages.Entries++
		switch age := now.Sub(entry.info.ModTime()); {
		case age < mtimeInterval:
			ages.UnderHourBytes += size
		case age < youngCacheAge:
			ages.HourToThreeBytes += size
		case age < goCacheAge:
			ages.ThreeHoursToFiveBytes += size
		default:
			ages.OverFiveDaysBytes += size
		}
	}
	return nil
}
