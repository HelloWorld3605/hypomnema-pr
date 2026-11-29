package listening

// WithoutTopic is withoutTopic, for the tests that compare texts as clustering does.
var WithoutTopic = withoutTopic

// SignWBI is signWBI, for the test that checks it against the reference's values.
var SignWBI = signWBI

// Named says the source has a name of its own in Label, not its id capitalised.
func Named(source string) bool {
	_, ok := labels[source]

	return ok
}
