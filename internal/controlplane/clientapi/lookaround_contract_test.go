package clientapi_test

import (
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/api"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Review of PR #1882, round 1, P3: the contract bounds a Look around's focus as the domain does, so a focus the
// contract accepts is never refused for its length.
func TestTheContractBoundsTheLookFocusAsTheDomainDoes(t *testing.T) {
	t.Parallel()

	spec, err := openapi3.NewLoader().LoadFromData(api.Spec)
	require.NoError(t, err)

	focus := spec.Components.Schemas["LookAroundChange"].Value.Properties["focus"].Value
	require.NotNil(t, focus.MaxLength)
	assert.Equal(t, uint64(orchestration.LookFocusMax), *focus.MaxLength)
}
