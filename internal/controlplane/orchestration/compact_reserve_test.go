package orchestration_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #1930): CompactReserve keeps max(15% of window, 16,384) for
// smaller windows and caps the effective compaction trigger (window - reserve)
// at 200,000 tokens for larger windows (From: Hermes compression.threshold_tokens
// and omp DEFAULT_THRESHOLD_CEILING_TOKENS).
func TestCompactReserveCapsTriggerAt200kWithoutChangingSmallerWindows(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		window      int64
		wantReserve int64
		wantTrigger int64
	}{
		{name: "32k hits 16384 floor", window: 32_768, wantReserve: 16_384, wantTrigger: 16_384},
		{name: "64k hits 16384 floor", window: 64_000, wantReserve: 16_384, wantTrigger: 47_616},
		{name: "128k uses 15 percent", window: 128_000, wantReserve: 19_200, wantTrigger: 108_800},
		{name: "200k uses 15 percent", window: 200_000, wantReserve: 30_000, wantTrigger: 170_000},
		{name: "272k caps trigger at 200k", window: 272_000, wantReserve: 72_000, wantTrigger: 200_000},
		{name: "400k caps trigger at 200k", window: 400_000, wantReserve: 200_000, wantTrigger: 200_000},
		{name: "1M caps trigger at 200k", window: 1_000_000, wantReserve: 800_000, wantTrigger: 200_000},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := orchestration.CompactReserve(tc.window)
			assert.Equal(t, tc.wantReserve, got)
			assert.Equal(t, tc.wantTrigger, tc.window-got)
		})
	}
}
