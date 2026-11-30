package listening

// WithoutTopic is withoutTopic, for the tests that compare texts as clustering does.
var WithoutTopic = withoutTopic

// SignWBI is signWBI, for the test that checks it against the reference's values.
var SignWBI = signWBI

// RestKeyed, KeyGeneration and RestOf are the keyed backends' rests, for the test of a key replaced while a call's
// failure is rested (review round 2 of PR #1385).
var (
	RestKeyed     = (*Service).restKeyed
	KeyGeneration = (*Service).keyGeneration
	RestOf        = (*Service).restOf
)

// Named says the source has a name of its own in Label, not its id capitalised.
func Named(source string) bool {
	_, ok := labels[source]

	return ok
}

// Relevance is relevance, for the tests that compare it with last30days' token_overlap_relevance.
var Relevance = relevance
