package nodeproto

type DiskSpace struct {
	FreeBytes   *int64  `json:"free_bytes,omitempty"`
	FloorBytes  int64   `json:"floor_bytes"`
	TrimBytes   int64   `json:"trim_bytes"`
	FreeInodes  *uint64 `json:"free_inodes,omitempty"`
	FloorInodes uint64  `json:"floor_inodes,omitempty"`
	SampleAt    int64   `json:"sample_at,omitempty"`
	// Blocked says the node trimmed every cache it manages and the volume is still below its floor (issue #1017):
	// what the control plane tells the owner of. Set in a heartbeat only.
	Blocked bool `json:"blocked,omitempty"`
}

// LowInodes reports whether the volume's free inode count is measured and below FloorInodes (issue #2082).
func (d DiskSpace) LowInodes() bool {
	return d.FloorInodes > 0 && d.FreeInodes != nil && *d.FreeInodes < d.FloorInodes
}

func (d DiskSpace) AllowsWork() bool {
	return d.FreeBytes != nil && *d.FreeBytes >= d.FloorBytes && !d.LowInodes()
}

func (d DiskSpace) Valid() bool {
	return d.FloorBytes > 0 && d.TrimBytes >= d.FloorBytes && (d.FreeBytes == nil || *d.FreeBytes >= 0)
}

const CleanupBatchSize = 32

type WorktreePath struct {
	RunID  string `json:"run_id"`
	TaskID string `json:"task_id"`
	Path   string `json:"path"`
}

type CleanupCheck struct {
	ID    string         `json:"id"`
	Paths []WorktreePath `json:"paths"`
}

type CleanupWorktree struct {
	WorktreePath
	HasRepo    bool     `json:"has_repo"`
	Dispatches []string `json:"dispatches"`
	Accepted   []string `json:"accepted,omitempty"`
}

type CleanupAck struct {
	ID        string            `json:"id"`
	Worktrees []CleanupWorktree `json:"worktrees"`
	Protected *[]string         `json:"protected,omitempty"`
	Split     bool              `json:"split,omitempty"`
}
