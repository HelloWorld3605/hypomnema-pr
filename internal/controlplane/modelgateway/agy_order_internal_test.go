package modelgateway

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A node runs one agy worker an account, so a turn of an account a node already runs waits there: another node is
// tried first, even a busier one, and the node with fewer turns comes first among the rest (review of PR #1889).
func TestAgyOrderTriesANodeNotRunningTheAccountFirst(t *testing.T) {
	t.Parallel()

	a := &agyState{load: map[string]int{}, accounts: map[agyTurnOf]int{}, missing: map[string]time.Time{}}
	now := time.Now()

	a.enter("nod_a", "acc_1")
	a.enter("nod_b", "acc_2")
	a.enter("nod_b", "acc_3")

	assert.Equal(t, []string{"nod_b", "nod_a"}, a.order([]string{"nod_a", "nod_b"}, "acc_1", now))
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order([]string{"nod_a", "nod_b"}, "acc_4", now))

	a.leave("nod_a", "acc_1")
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order([]string{"nod_a", "nod_b"}, "acc_1", now))
	assert.NotContains(t, a.accounts, agyTurnOf{"nod_a", "acc_1"}, "a node's account is forgotten once its turns end")
}
