//go:build !linux

package daemon

// ProcessesUsing cannot tell without /proc, so nothing of a Conversation, and no agent CLI's old version, is removed
// there.
func ProcessesUsing(string) (inUse, known bool) { return false, false }
