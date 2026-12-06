package channels

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

func TestChoiceOf(t *testing.T) {
	t.Parallel()

	textOptions := []orchestration.Option{{Label: "Postgres"}, {Label: "SQLite"}}
	yearOptions := []orchestration.Option{{Label: "2027"}, {Label: "2028"}}
	zeroAndHundred := []orchestration.Option{{Label: "0"}, {Label: "100"}}

	for _, tc := range []struct {
		name    string
		text    string
		options []orchestration.Option
		want    int
		wantOK  bool
	}{
		{"one-based number", "2", textOptions, 1, true},
		{"one-based number with whitespace", " 1 ", textOptions, 0, true},
		{"number past choices with non-numeric labels", "3", textOptions, 0, false},
		{"zero with non-numeric labels", "0", textOptions, 0, false},
		{"label match ignores case", "sqlite", textOptions, 1, true},
		{"all-digit label matched when out of range", "2028", yearOptions, 1, true},
		{"all-digit label matched with whitespace", " 2027 ", yearOptions, 0, true},
		{"one-based position still works with all-digit labels", "2", yearOptions, 1, true},
		{"out-of-range number matching no all-digit label", "2029", yearOptions, 0, false},
		{"zero label matched as fallback", "0", zeroAndHundred, 0, true},
		{"hundred label matched as fallback", "100", zeroAndHundred, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := choiceOf(tc.text, tc.options)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
