//go:build !linux

package daemon

// ProcessesUsing cannot tell without /proc, so nothing of a Conversation, and no agent CLI's old version, is removed
// there.
func ProcessesUsing(string) (inUse, known bool) { return false, false }

// ProcessesUsingAny cannot tell either.
func ProcessesUsingAny([]string) (inUse map[string]bool, known bool) { return nil, false }
