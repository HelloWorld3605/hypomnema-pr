package qoder

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// The quota, as 9router-go reads it (internal/handlers/dashboard/usage_providers.go fetchQoderUsageAt): GET
// openapi's /api/v2/quota/usage with a bearer token, whose answer has the user's credits (userQuota), the
// organization's (orgResourcePackage) and the add-on's (addOnQuota), each a total, used and remaining, and when they
// end (expiresAt, in milliseconds). A PAT's account calls it with its job token, as OmniRoute reads Qoder's openapi
// with one (open-sse/services/usage/qoder.ts getQoderUsage).

// QuotaWindow is one of the account's credit pools: the part used, from 0 to 100, and when it starts again.
type QuotaWindow struct {
	Name        string
	UsedPercent float64
	ResetsAt    time.Time
}

// The pools' names, as the Models page shows them.
const (
	QuotaCredits      = "credits"
	QuotaOrganization = "organization credits"
	QuotaAddOn        = "add-on credits"
)

// Quota reads an account's credits now.
func (c *Client) Quota(ctx context.Context, creds Creds) ([]QuotaWindow, error) {
	answer, err := c.call(ctx, http.MethodGet, c.endpoints.OpenAPI+quotaPath, map[string]string{
		"Authorization": "Bearer " + creds.AuthToken, "Accept": "application/json", "User-Agent": userAgent,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("qoder: reading the quota: %w", err)
	}

	return ReadQuota(answer)
}

// pool is one credit pool of the quota's answer.
type pool struct {
	Total     *float64 `json:"total"`
	Used      *float64 `json:"used"`
	Remaining *float64 `json:"remaining"`
}

// ReadQuota reads the quota's answer: a pool with a total is a window, used out of its total; the user's and the
// organization's end at expiresAt, the add-on's names no end (usage_providers.go). An answer that says the quota is
// exceeded marks the user's credits used up.
func ReadQuota(answer []byte) ([]QuotaWindow, error) {
	var body struct {
		ExpiresAt       *float64 `json:"expiresAt"`
		IsQuotaExceeded bool     `json:"isQuotaExceeded"`
		User            pool     `json:"userQuota"`
		Organization    pool     `json:"orgResourcePackage"`
		AddOn           pool     `json:"addOnQuota"`
	}

	if err := json.Unmarshal(answer, &body); err != nil {
		return nil, fmt.Errorf("qoder: the quota is not JSON: %w", err)
	}

	var resets time.Time
	if body.ExpiresAt != nil && *body.ExpiresAt > 0 {
		resets = time.UnixMilli(int64(*body.ExpiresAt)).UTC()
	}

	var windows []QuotaWindow

	for _, p := range []struct {
		name   string
		pool   pool
		resets time.Time
	}{
		{QuotaCredits, body.User, resets}, {QuotaOrganization, body.Organization, resets},
		{QuotaAddOn, body.AddOn, time.Time{}},
	} {
		used, ok := p.pool.usedPercent()
		if !ok {
			continue
		}

		if p.name == QuotaCredits && body.IsQuotaExceeded {
			used = 100
		}

		windows = append(windows, QuotaWindow{Name: p.name, UsedPercent: used, ResetsAt: p.resets})
	}

	if len(windows) == 0 {
		return nil, fmt.Errorf("qoder: the quota named no credits")
	}

	return windows, nil
}

// usedPercent is the part of a pool used, from 0 to 100; false for a pool with no total.
func (p pool) usedPercent() (float64, bool) {
	if p.Total == nil || *p.Total <= 0 {
		return 0, false
	}

	used := 0.0

	switch {
	case p.Used != nil:
		used = *p.Used
	case p.Remaining != nil:
		used = *p.Total - *p.Remaining
	}

	return min(100, max(0, used / *p.Total * 100)), true
}
