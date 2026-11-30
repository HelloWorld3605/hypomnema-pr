//go:build !linux

package daemon

// processesUsing cannot tell without /proc, so nothing of a Conversation is removed there.
func processesUsing(string) (inUse, known bool) { return false, false }
