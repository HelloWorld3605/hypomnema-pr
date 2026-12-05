// Package nodeproto is the wire protocol between a node and the control plane
// (issue #32), shared by both binaries. It follows Omnara's daemon protocol
// (internal/daemonprotocol/protocol.go at 0ef1711): the node registers over
// HTTP, then holds one WebSocket on which every message is one JSON envelope
// {type, payload} of at most MaxMessageBytes. The node's reports carry a
// report id, are acknowledged one by one, and are resent until they are; the
// control plane's receipts make a resent report harmless.
package nodeproto

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
	"github.com/kl3inIT/hypomnema/internal/shared/workspacefs"
)

// Paths, relative to the control plane's URL.
const (
	PathHello  = "/node/v1/hello"
	PathSocket = "/node/v1/socket"
	// PathSkills is where a node fetches a skill's archive, by digest: only one
	// an offer it holds names.
	PathSkills = "/node/v1/skills/"
	// PathTerminal is the WebSocket a node opens for one terminal connection,
	// with the stream it was given as ?stream= (issue #116).
	PathTerminal = "/node/v1/terminal"
	// PathFiles is where a node posts the answer to a files_request, with the
	// request's id as ?request= (issue #255).
	PathFiles = "/node/v1/files"
	// PathCheckpoint is where a node posts the answer to a checkpoint_request, with
	// the request's id as ?request= (issue #1980).
	PathCheckpoint = "/node/v1/checkpoint"
	// PathWorktreeDiff is where a node posts the answer to a worktree_diff_request, with
	// the request's id as ?request= (issue #1981).
	PathWorktreeDiff = "/node/v1/worktree-diff"
	// PathDevice is where a node posts the answer to a device_call, with the
	// call's id as ?request= (issue #417), and the WebSocket it opens for a view
	// of its phone, with the stream it was given as ?stream= (step 3).
	PathDevice = "/node/v1/device"
	// PathExec is where a node posts the answer to an exec, with the request's
	// id as ?request= (issue #543).
	PathExec = "/node/v1/exec"
	// PathTakes is where a node uploads a take's files (issue #817): a PUT to
	// PathTakes + "{take}/files/{name}", the file's length in Content-Length
	// and its SHA-256 in TakeSumHeader.
	PathTakes = "/node/v1/takes/"
	// PathEgress is the WebSocket a node opens for one egress tunnel (issue #1825), with the stream it was given as
	// ?stream=: the control plane's model requests leave through it to the address the message names.
	PathEgress = "/node/v1/egress"
	// PathAgy is the WebSocket a node opens for one turn of the official Antigravity CLI (issue #1867), with the
	// stream it was given as ?stream=: the control plane sends one AgyRequest and reads AgyEvents until the last.
	PathAgy = "/node/v1/agy"
)

// TakeSumHeader carries an uploaded file's SHA-256, in hex.
const TakeSumHeader = "X-Hypomnema-Sha256"

// TakeHeld is a take the node holds, as it says at hello: filmed, being
// finished, or waiting to be uploaded.
type TakeHeld struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// TakeEnd asks the node at hello to end a take it still films: the control
// plane restarted, or the take's end did not reach the node.
type TakeEnd struct {
	ID      string `json:"id"`
	EndedBy string `json:"ended_by"`
}

// TakeUpload is a finished take a node is to upload: its segments, then its
// take.json, files of its folder.
type TakeUpload struct {
	ID    string
	Dir   string
	Files []string
}

// DeviceAnswerWithin is how long the control plane waits for a node's answer
// to a device_call: a phone that is stopped boots first (5 minutes at most,
// internal/node/device.BootWithin), then the tool runs (2 minutes at most).
const DeviceAnswerWithin = 8 * time.Minute

// MaxDeviceAnswerBytes bounds a node's answer to a device_call: a screenshot
// as base64 is the largest.
const MaxDeviceAnswerBytes = 16 << 20

// FilesAnswerWithin is how long the control plane waits for a node's answer
// about a worktree: git's own limit, and a little more.
const FilesAnswerWithin = workspacefs.GitTimeout + 5*time.Second

// MaxFilesAnswerBytes bounds a node's answer: a file read whole, as JSON.
const MaxFilesAnswerBytes = 4*workspacefs.MaxRead + 1<<20

// CheckpointAnswerWithin is how long the control plane waits for a node's answer
// to a checkpoint diff or restore RPC (issue #1980).
const CheckpointAnswerWithin = 35 * time.Second

// MaxCheckpointAnswerBytes bounds a node's answer to a checkpoint RPC: a capped diff patch as JSON.
const MaxCheckpointAnswerBytes = 2 << 20

// WorktreeDiffAnswerWithin is how long the control plane waits for a node's answer
// to a worktree diff RPC (issue #1981).
const WorktreeDiffAnswerWithin = 35 * time.Second

// MaxWorktreeDiffAnswerBytes bounds a node's answer to a worktree diff RPC: a capped diff patch and file list as JSON.
const MaxWorktreeDiffAnswerBytes = 2 << 20

// An agent's command on a node (issue #543): how long one may run, and how
// long a background process's output is waited for at most (Nezha's
// server.exec: 30 s by default, 300 s at most).
const (
	ExecTimeoutDefault = 60 * time.Second
	ExecTimeoutMax     = 300 * time.Second
	ExecWaitMax        = 300 * time.Second
)

// ExecAnswerSlack is how much longer than a command's own time the control
// plane waits for the node's answer: the kill, and the post.
const ExecAnswerSlack = 30 * time.Second

// MaxExecAnswerBytes bounds a node's answer to an exec: an output of
// ExecOutputBytes as JSON, which may escape every byte.
const MaxExecAnswerBytes = 1 << 20

// ExecOutputBytes is how much of a command's output an answer holds: the
// first and the last half of it, as Coder's head-and-tail buffer keeps the
// start and the end (agent/agentproc/headtail.go), at Nezha's 64 KB.
const ExecOutputBytes = 64 << 10

// TerminalMeetWithin is how long the two ends of a terminal connection have
// to meet at the control plane (Nezha io_stream.go: 10 s).
const TerminalMeetWithin = 10 * time.Second

// Limits and intervals (Omnara client_socket.go, daemon_socket_hub.go).
const (
	MaxMessageBytes = 1 << 20
	// HeartbeatEvery is how often the node sends a heartbeat; the control
	// plane may set another interval in its heartbeat_ack.
	HeartbeatEvery = 10 * time.Second
	// PingEvery and PingTimeout bound the WebSocket ping.
	PingEvery   = 20 * time.Second
	PingTimeout = 10 * time.Second
	// ReadTimeout drops a connection that has been silent this long.
	ReadTimeout = 70 * time.Second
	// DrainEvery: the control plane looks for work to offer at least this often.
	DrainEvery = 30 * time.Second
)

// Type names a message.
type Type string

// Messages from the node.
const (
	TypeHeartbeat    Type = "heartbeat"
	TypeReport       Type = "report"
	TypeItems        Type = "transcript_items"
	TypeCleanupCheck Type = "cleanup_check"
)

// Messages from the control plane.
const (
	TypeHeartbeatAck Type = "heartbeat_ack"
	TypeReportAck    Type = "report_ack"
	TypeOffer        Type = "dispatch_offer"
	TypeStop         Type = "stop"
	TypeAnswer       Type = "answer"
	TypeSteer        Type = "steer"
	TypeItemsAck     Type = "transcript_items_ack"
	TypeCleanupAck   Type = "cleanup_ack"
	TypeError        Type = "error"
	// TypeTerminalOpen asks the node to open a terminal connection.
	TypeTerminalOpen Type = "terminal_open"
	// TypeFilesRequest asks the node about a worktree; it answers on PathFiles.
	TypeFilesRequest Type = "files_request"
	// TypeCheckpointRequest asks the node to diff or restore hidden Git checkpoints in a worktree (issue #1980);
	// it answers on PathCheckpoint, as it answers a files_request.
	TypeCheckpointRequest Type = "checkpoint_request"
	// TypeWorktreeDiffRequest asks the node for the changed file list and bounded unified patch of a worktree
	// (issue #1981); it answers on PathWorktreeDiff, as it answers a checkpoint_request.
	TypeWorktreeDiffRequest Type = "worktree_diff_request"
	// TypeDeviceStart and TypeDeviceStop ask the node to start or stop the
	// phone it holds (issue #417). They carry nothing and are not answered:
	// the node says the phone's state at hello and in its heartbeats, at once
	// when it changes.
	TypeDeviceStart Type = "device_start"
	TypeDeviceStop  Type = "device_stop"
	// TypeDeviceCall runs one of an agent's phone tools on the node that holds
	// the phone (issue #417, step 2); the node answers on PathDevice, as it
	// answers a files_request.
	TypeDeviceCall Type = "device_call"
	// TypeDeviceView asks the node to present a view of its phone's screen for
	// the owner (issue #417, step 3); the node opens a connection to PathDevice,
	// as it does to PathTerminal for a terminal.
	TypeDeviceView Type = "device_view"
	// TypeExec runs a command on the node for an agent, or asks about or ends
	// one it runs in the background (issue #543); the node answers on
	// PathExec, as it answers a device_call.
	TypeExec Type = "exec"
	// TypeEgressOpen asks the node to open an egress tunnel to an address (issue #1825); the node opens a
	// connection to PathEgress, as it does to PathTerminal for a terminal, and forwards bytes both ways.
	TypeEgressOpen Type = "egress_open"
	// TypeAgyOpen asks the node to serve one Antigravity turn or quota reading with its `agy` (issue #1867); the
	// node opens a connection to PathAgy, as it does to PathEgress for a tunnel.
	TypeAgyOpen Type = "agy_open"
)

// Message is one envelope.
type Message struct {
	Type    Type            `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Encode wraps a payload in an envelope.
func Encode(t Type, payload any) (Message, error) {
	if payload == nil {
		return Message{Type: t}, nil
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return Message{}, err
	}

	return Message{Type: t, Payload: raw}, nil
}

// RuntimeInfo is one CLI the node found on its PATH.
type RuntimeInfo struct {
	Runtime string `json:"runtime"`
	Path    string `json:"path"`
	Version string `json:"version"`
	// Managed says the CLI is a copy the node installed and keeps (issue
	// #919), not one a person installed.
	Managed bool `json:"managed,omitempty"`
}

// SystemInfo is the machine the node runs on. A zero field was not found.
type SystemInfo struct {
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	CPUs        int    `json:"cpus"`
	MemoryBytes int64  `json:"memory_bytes"`
	// DiskBytes is the size of the volume that holds the worktree root.
	DiskBytes int64 `json:"disk_bytes"`
}

// SystemStats is what the node measured for one heartbeat.
type SystemStats struct {
	// CPUPercent is the share of all CPUs in use since the heartbeat before, 0 to 100.
	CPUPercent      float64 `json:"cpu_percent"`
	MemoryUsedBytes int64   `json:"memory_used_bytes"`
	// DiskUsedBytes is of the volume that holds the worktree root.
	DiskUsedBytes int64 `json:"disk_used_bytes"`
	// Load1 is the one-minute load average; zero where the system has none.
	Load1 float64 `json:"load1"`
	// GPUs are the machine's GPUs, by index; none for a machine without one.
	GPUs []GPUStats `json:"gpus,omitempty"`
}

// GPUStats is what one GPU measured, after Beszel's GPUData.
type GPUStats struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	// UsagePercent is how busy the GPU is, 0 to 100.
	UsagePercent     float64 `json:"usage_percent"`
	MemoryUsedBytes  int64   `json:"memory_used_bytes"`
	MemoryTotalBytes int64   `json:"memory_total_bytes"`
	// TemperatureCelsius and PowerWatts are nil when the GPU does not say.
	TemperatureCelsius *float64 `json:"temperature_celsius,omitempty"`
	PowerWatts         *float64 `json:"power_watts,omitempty"`
}

// Heartbeat is the node's heartbeat. A node that measures nothing sends none.
type Heartbeat struct {
	Stats *SystemStats `json:"stats,omitempty"`
	Disk  *DiskSpace   `json:"disk,omitempty"`
	// Reaches lists the git hosts the node reached when it last tried, of
	// those the control plane named. Nil is a node that has not tried yet.
	Reaches *[]string `json:"reaches,omitempty"`
	// Tools lists the tools the control plane named, each with the version
	// the node has or why it could not install it. Nil is a node that has
	// not tried yet.
	Tools *[]ToolState `json:"tools,omitempty"`
	// Runtimes are the agent CLIs the node has now, when they changed since it
	// said hello: a runtime the control plane had it install is found once
	// installed (issue #107). Nil: unchanged.
	Runtimes *[]RuntimeInfo `json:"runtimes,omitempty"`
	// Device is the state of the phone the node holds (issue #417); nil for a
	// node that holds none.
	Device *DeviceState `json:"device,omitempty"`
}

// Tool is a command-line tool the control plane tells a node to have, for
// this node's system: one release file, pinned by its checksum (issue #103).
// The node installs it itself, under its own home; a worker never installs
// one.
type Tool struct {
	// Name is the command: gws.
	Name    string `json:"name"`
	Version string `json:"version"`
	// URL is the release file, a .tar.gz, fetched over HTTPS.
	URL string `json:"url"`
	// SHA256 is the checksum of that file, in hex. A file that does not match
	// is not unpacked.
	SHA256 string `json:"sha256"`
	// SHA512 is the file's SHA-512 in hex, given in place of SHA256 for a
	// release whose publisher gives only that: npm's dist.integrity (issue
	// #919; Orca's archiveSha512). Only a node that says ManagedCLIs knows it.
	SHA512 string `json:"sha512,omitempty"`
	// Binary is the path of the command inside the file.
	Binary string `json:"binary"`
	// Size is the release file's size in bytes, when its publisher gives it:
	// a download is bounded by it, and the node starts one only with room
	// for it above its disk floor (issue #919, Orca's archiveBytes).
	Size int64 `json:"size,omitempty"`
	// Whole says the .tar.gz is unpacked whole as the version's folder, with
	// Binary the command's path in it and Requires the other files that must
	// be there: Codex's package, whose command finds its helpers beside it
	// (issue #919; Orca's codex-managed-runtime.ts). Only a node that says
	// ManagedCLIs knows it.
	Whole    bool     `json:"whole,omitempty"`
	Requires []string `json:"requires,omitempty"`
	// Retry is raised when a person asks to try an agent CLI's release again:
	// a node that gave up on the release tries it anew (issue #919).
	Retry int `json:"retry,omitempty"`
}

// ToolState is what a node has of one Tool.
type ToolState struct {
	Name string `json:"name"`
	// Version is the version installed; empty when the install failed. For an
	// agent CLI the node keeps a copy of (issue #919) it is the version new
	// Dispatches use, which an install that failed leaves as it was.
	Version string `json:"version,omitempty"`
	// Error says why the install failed.
	Error string `json:"error,omitempty"`
	// Wanted is the agent CLI's version the control plane named when the node
	// uses another, with Error saying why (issue #919).
	Wanted string `json:"wanted,omitempty"`
	// Tries is how often the node tried to install Wanted, at most three;
	// RetryAt is when it tries again, zero when it will not by itself.
	Tries   int       `json:"tries,omitempty"`
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// Claim is a Dispatch the node still holds when it connects.
type Claim struct {
	DispatchID string `json:"dispatch_id"`
	Epoch      int    `json:"epoch"`
}

// HelloRequest is the node's registration, sent at every connect.
type HelloRequest struct {
	TaskBranches bool `json:"task_branches,omitempty"`
	DiskPolicy   bool `json:"disk_policy,omitempty"`
	// ManagedCLIs says the node keeps its own copies of the agent CLIs (issue
	// #919): it installs Claude Code and Codex too, a Tool's SHA512, Whole and
	// Retry, and keeps the version that works when an install fails. An older
	// node is not told to install them.
	ManagedCLIs   bool          `json:"managed_clis,omitempty"`
	InstanceID    string        `json:"instance_id"`
	DaemonVersion string        `json:"daemon_version"`
	WorktreeRoot  string        `json:"worktree_root"`
	Runtimes      []RuntimeInfo `json:"runtimes"`
	System        SystemInfo    `json:"system"`
	Claims        []Claim       `json:"claims"`
	// Terminal says the node opens a terminal when asked: its build can, and
	// its own configuration has not turned it off.
	Terminal bool `json:"terminal,omitempty"`
	// Device is the device the node holds, as its own configuration says:
	// DeviceAndroid, or empty for none (issue #417).
	Device string `json:"device,omitempty"`
	// KVM says /dev/kvm can be read and written by the node's user, which an
	// Android emulator needs (issue #417).
	KVM bool `json:"kvm,omitempty"`
	// DeviceState is the state of the phone the node holds; nil for none.
	DeviceState *DeviceState `json:"device_state,omitempty"`
	// Held lists every Dispatch the node holds, when ListsHeld is set: the
	// ones in Claims, and the ones whose accept or final report is still
	// queued (Omnara's daemon claims its preparing and terminal processes too,
	// daemonprotocol/protocol.go:559-562). The control plane then ends as lost
	// a Dispatch of the node's that may still run and is in neither list
	// (issue #590). A hello that only checks an install does not set
	// ListsHeld, and nothing is ended.
	Held      []string `json:"held,omitempty"`
	ListsHeld bool     `json:"lists_held,omitempty"`
	// Takes are the takes the node holds when ListsTakes is set (issue #817): the control plane ends one it
	// films that holds no lease of the phone any more, and has the node drop one the owner deleted.
	Takes      []TakeHeld `json:"takes,omitempty"`
	ListsTakes bool       `json:"lists_takes,omitempty"`
	// TempIsolation says whether the node's workers get their Dispatch's temp
	// directory as /tmp and /var/tmp (issue #895); nil: a node of an earlier
	// release, which does not say.
	TempIsolation *TempIsolation `json:"temp_isolation,omitempty"`
	// QuestionParts says the node tells its worker every decision of a
	// question and each one's answer (issue #1219). A node of an earlier
	// release does not say it, and is sent a question of several decisions
	// folded into one, its text and its answer's text holding them all.
	QuestionParts bool `json:"question_parts,omitempty"`
	// GitHubApp says the node gives a worker whose offer has GitHubApp set a fresh token of the owner's GitHub App
	// at each gh and git call, and its `hypomnema ci wait` (issue #1262). A node of an earlier release does not
	// say it, and keeps the token an offer carries for the Dispatch's whole life: it is then given the owner's
	// token, as before, since an App's token ends after an hour.
	GitHubApp bool `json:"github_app,omitempty"`
	// ConfirmsExits says the node reports a worker's end only from an exit record that proves it, and keeps the
	// worker until one does (N1, N2 and N3 of the joint design for issues #1546 and #1548): its exited report during a
	// stop the control plane could not confirm then confirms that stop. A node of an earlier release does not say it,
	// and its exited report is refused there, as before. A node says it only while no exited report an earlier
	// release queued waits in its outbox (one whose payload is not Exited with Confirmed), so the hello never vouches
	// for an exit the node could not confirm (review round 1 of PR #1709).
	ConfirmsExits bool `json:"confirms_exits,omitempty"`

	// MemoryLimit says whether the node runs its workers in its systemd user slice WorkerSlice, under the memory
	// ceiling the control plane sends as WorkerMemoryMax (issue #1313); nil: a node of an earlier release, which
	// does not say.
	MemoryLimit *MemoryLimit `json:"memory_limit,omitempty"`
	// BootID is the machine's boot ID, /proc/sys/kernel/random/boot_id, as the kubelet's NodeSystemInfo.BootID (issue
	// #1608). A connecting node says it; a hello that only checks an install, a node of an earlier release and a
	// system without one, or whose read failed, leave it out. The control plane records that the machine rebooted
	// when it differs from the one it saved; it decides nothing about Dispatches.
	BootID string `json:"boot_id,omitempty"`
}

// WorkerSlice is the systemd user slice every worker of a node runs in, each in a scope of its own, so that one
// memory ceiling covers them all and the node daemon stays outside it (issue #1313, as Buildkite's Elastic CI Stack
// runs its agent's jobs in buildkite-agent.slice).
const WorkerSlice = "hypomnema-workers.slice"

// MemoryLimit is whether a node's workers run under a memory ceiling (issue #1313), and why not when they do not.
type MemoryLimit struct {
	On bool `json:"on"`
	// Reason says why it is off: the machine is not Linux, has no systemd, or its user manager does not delegate
	// the memory controller.
	Reason string `json:"reason,omitempty"`
}

// TempIsolation is whether a node runs its workers with their Dispatch's
// temp directory bound over /tmp and /var/tmp (issue #895).
type TempIsolation struct {
	On bool `json:"on"`
	// Reason says why it is off: no bubblewrap could make the namespace, or
	// the machine is not Linux.
	Reason string `json:"reason,omitempty"`
}

// DeviceAndroid is a node that holds an Android emulator (issue #417).
const DeviceAndroid = "android"

// The states of a node's phone (issue #417).
const (
	// DeviceAbsent: not installed yet; it is at the first start.
	DeviceAbsent     = "absent"
	DeviceInstalling = "installing"
	DeviceStopped    = "stopped"
	DeviceStarting   = "starting"
	DeviceRunning    = "running"
	// DeviceFailed: the last start failed, or the emulator ended by itself; Reason says why.
	DeviceFailed = "failed"
)

// DeviceState is the state of a node's phone, with the version of each
// component the node installed.
type DeviceState struct {
	State     string            `json:"state"`
	Reason    string            `json:"reason,omitempty"`
	Installed []DeviceComponent `json:"installed,omitempty"`
}

// DeviceComponent is one installed part of the phone: the emulator, the
// phone image, adb's platform-tools, Android CLI or scrcpy-server.
type DeviceComponent struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ValidTerminalSize says whether a terminal may have this size (Nezha
// terminal_session.go: 2 to 1000 columns, 2 to 500 rows).
func ValidTerminalSize(rows, cols int) bool {
	return rows >= 2 && rows <= 500 && cols >= 2 && cols <= 1000
}

// TerminalResize is the text message that changes a terminal's size, in
// Coder's field names. The browser sends it to the control plane and the
// control plane to the node.
type TerminalResize struct {
	Height int `json:"height"`
	Width  int `json:"width"`
}

// TerminalOpen asks the node to connect a terminal session. SessionID names
// the shell, which stays across connections; StreamID names this one
// connection, which the node presents when it dials PathTerminal.
type TerminalOpen struct {
	StreamID  string `json:"stream_id"`
	SessionID string `json:"session_id"`
	Rows      int    `json:"rows"`
	Cols      int    `json:"cols"`
}

// EgressOpen asks a node to dial one address and forward bytes between it and the tunnel (issue #1825). Addr is a
// host:port, as net.Dial takes it; the node never opens a listener and never reads the bytes (TLS is end to end at
// the control plane).
type EgressOpen struct {
	StreamID string `json:"stream_id"`
	Addr     string `json:"addr"`
}

// AgyOpen asks a node to open an agy stream (issue #1867).
type AgyOpen struct {
	StreamID string `json:"stream_id"`
}

// The kinds of an AgyRequest.
const (
	// AgyTurn runs one chat turn on `agy acp`.
	AgyTurn = "turn"
	// AgyUsage reads the account's quota with `agy -p /usage`.
	AgyUsage = "usage"
)

// MaxAgyRequestBytes bounds the one message of a request on an agy stream: a whole conversation as OpenAI's chat
// body.
const MaxAgyRequestBytes = 32 << 20

// AgyRequest is the first and only message the control plane sends on an agy stream. The control plane owns the
// account's tokens and their refresh; the node writes the snapshot into the account's own home for agy to read and
// sends nothing of it back.
type AgyRequest struct {
	Kind        string          `json:"kind"`
	AccountID   string          `json:"account_id"`
	Credentials AgyCredentials  `json:"credentials"`
	Model       string          `json:"model,omitempty"`
	Body        json.RawMessage `json:"body,omitempty"`
}

// AgyCredentials is an Antigravity account's OAuth pair, as agy's file token store keeps it.
type AgyCredentials struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry"`
}

// The kinds of an AgyEvent.
const (
	AgyText     = "text"
	AgyThinking = "thinking"
	// AgyToolCall ends the turn with a call of one of the client's tools.
	AgyToolCall = "tool_call"
	// AgyDone ends a turn that answered.
	AgyDone = "done"
	// AgyFailed ends a turn or a reading that failed; Error says why.
	AgyFailed = "error"
	// AgyUsageRead carries `agy -p /usage`'s output and ends the reading.
	AgyUsageRead = "usage"
)

// The kinds of an AgyError, from 9router-go's agy errors (internal/acp/agy/turn.go).
const (
	// AgyErrAuth: agy needs a new sign-in, or Google refused the token.
	AgyErrAuth = "auth"
	// AgyErrQuota: the account's quota or rate limit; the message keeps agy's words, with its "Resets in".
	AgyErrQuota = "quota"
	// AgyErrPolicy: the account is disabled or banned, or has no license.
	AgyErrPolicy = "policy"
	// AgyErrVerification: Google wants the account verified; agy prints "⚠ Verification Required" (issue #2009).
	AgyErrVerification = "verification"
	// AgyErrRefusal: the model refused the request (stop reason refusal); nothing of the account is at fault.
	AgyErrRefusal = "refusal"
	// AgyErrStall: agy only ever said it checks something in the background.
	AgyErrStall = "stall"
	// AgyErrNoModel: the account does not offer the model.
	AgyErrNoModel = "no_model"
	// AgyErrBusy: every agy worker of the node is taken and the wait ran out; nothing of the account is at fault.
	AgyErrBusy = "busy"
	// AgyErrUnavailable: the node has no agy it can run, or one too old.
	AgyErrUnavailable = "unavailable"
	// AgyErrFailed: any other failure.
	AgyErrFailed = "failed"
)

// AgyEvent is one message the node sends on an agy stream.
type AgyEvent struct {
	Kind     string           `json:"kind"`
	Text     string           `json:"text,omitempty"`
	ToolCall *AgyToolCallPart `json:"tool_call,omitempty"`
	Error    *AgyError        `json:"error,omitempty"`
	// Usage is agy's print envelope of /usage, as it wrote it.
	Usage json.RawMessage `json:"usage,omitempty"`
	// Tokens is what an agy turn consumed across agy's own model calls, summed, on the AgyDone event; nil when agy
	// reported none (an older agy, issue #1996).
	Tokens *Usage `json:"tokens,omitempty"`
}

// AgyToolCallPart is a call agy made to one of the client's tools, as OpenAI's tool_calls name it.
type AgyToolCallPart struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// AgyError is why an agy turn or reading failed.
type AgyError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// FilesRequest asks a node about a file or folder of one of its worktrees
// (issue #255). The answer is a workspacefs.Result, which the node posts to
// PathFiles rather than sending on the socket, whose messages are smaller
// than a file may be: as Omnigent's runner streams a response's body.
type FilesRequest struct {
	RequestID string              `json:"request_id"`
	Worktree  string              `json:"worktree"`
	Request   workspacefs.Request `json:"request"`
}

// Checkpoint is hidden Git snapshot metadata captured on a node for a Dispatch turn (issue #1980).
type Checkpoint struct {
	Phase     string `json:"phase"`
	Ref       string `json:"ref"`
	CommitOID string `json:"commit_oid"`
	HeadOID   string `json:"head_oid,omitempty"`
}

// Actions for CheckpointRequest.
const (
	CheckpointActionDiff    = "diff"
	CheckpointActionRestore = "restore"
)

// Error codes returned in CheckpointResult.Error.
const (
	CheckpointErrNotFound    = "not_found"
	CheckpointErrInvalidPath = "invalid_path"
	CheckpointErrGone        = "gone"
	CheckpointErrFailed      = "failed"
)

// CheckpointFile summarizes one changed path in a checkpoint diff.
type CheckpointFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
}

// CheckpointRequest asks a node to diff two hidden checkpoint refs or restore a worktree to one (issue #1980).
// The answer is a CheckpointResult, posted to PathCheckpoint.
type CheckpointRequest struct {
	RequestID    string `json:"request_id"`
	Worktree     string `json:"worktree"`
	Action       string `json:"action"`
	FromRef      string `json:"from_ref,omitempty"`
	ToRef        string `json:"to_ref,omitempty"`
	MaxBytes     int    `json:"max_bytes,omitempty"`
	TargetRef    string `json:"target_ref,omitempty"`
	PreRewindRef string `json:"pre_rewind_ref,omitempty"`
}

// CheckpointError describes why a CheckpointRequest failed on the node.
type CheckpointError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CheckpointResult is the node's answer to a CheckpointRequest, posted to PathCheckpoint.
type CheckpointResult struct {
	Patch           string           `json:"patch,omitempty"`
	Truncated       bool             `json:"truncated,omitempty"`
	Files           []CheckpointFile `json:"files,omitempty"`
	TargetCommitOID string           `json:"target_commit_oid,omitempty"`
	PreRewindRef    string           `json:"pre_rewind_ref,omitempty"`
	PreRewindOID    string           `json:"pre_rewind_oid,omitempty"`
	Error           *CheckpointError `json:"error,omitempty"`
}

// Scopes for WorktreeDiffRequest (issue #1981).
const (
	WorktreeDiffScopeBranch      = "branch"
	WorktreeDiffScopeWorkingTree = "working_tree"
)

// Error codes returned in WorktreeDiffResult.Error.
const (
	WorktreeDiffErrInvalidPath = "invalid_path"
	WorktreeDiffErrGone        = "gone"
	WorktreeDiffErrFailed      = "failed"
)

// WorktreeDiffFile summarizes one changed path in a worktree diff.
type WorktreeDiffFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	ChangeType   string `json:"change_type"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Binary       bool   `json:"binary,omitempty"`
}

// WorktreeDiffRequest asks a node to diff a worktree against its base branch or HEAD (issue #1981).
// The answer is a WorktreeDiffResult, posted to PathWorktreeDiff.
type WorktreeDiffRequest struct {
	RequestID    string `json:"request_id"`
	Worktree     string `json:"worktree"`
	BaseRef      string `json:"base_ref,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Path         string `json:"path,omitempty"`
	MetadataOnly bool   `json:"metadata_only,omitempty"`
	MaxBytes     int    `json:"max_bytes,omitempty"`
}

// WorktreeDiffError describes why a WorktreeDiffRequest failed on the node.
type WorktreeDiffError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WorktreeDiffResult is the node's answer to a WorktreeDiffRequest, posted to PathWorktreeDiff.
type WorktreeDiffResult struct {
	BaseRef    string             `json:"base_ref,omitempty"`
	HeadRef    string             `json:"head_ref,omitempty"`
	MergeBase  string             `json:"merge_base,omitempty"`
	Patch      string             `json:"patch,omitempty"`
	Truncated  bool               `json:"truncated,omitempty"`
	Incomplete bool               `json:"incomplete,omitempty"`
	Files      []WorktreeDiffFile `json:"files,omitempty"`
	Error      *WorktreeDiffError `json:"error,omitempty"`
}

// DeviceCall is one call of a phone tool (internal/shared/devicetool) for an
// agent. Agent names the agent as the control plane knows it ("d-<dispatch>"),
// so that the node keeps each agent's last screen apart; it is no credential.
type DeviceCall struct {
	RequestID string          `json:"request_id"`
	Agent     string          `json:"agent"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// The actions of an Exec.
const (
	// ExecRun runs the command and answers when it ends, or when its time
	// is up and it was killed.
	ExecRun = "run"
	// ExecStart starts the command in the background and answers at once
	// with its ProcessID.
	ExecStart = "start"
	// ExecOutput answers about a background process: once it has ended, or
	// after WaitSeconds while it runs.
	ExecOutput = "output"
	// ExecKill kills a background process and what it started.
	ExecKill = "kill"
	// ExecList answers with the agent's processes the node keeps, running first, then the newest (issue #1060).
	ExecList = "list"
)

// ExecListMost is how many processes ExecList answers with at most, as Coder's process list
// (agent/agentproc/api.go handleListProcesses, maxListProcesses).
const ExecListMost = 10

// ExecProcess is one process ExecList answers with.
type ExecProcess struct {
	ProcessID string `json:"process_id"`
	Command   string `json:"command"`
	Running   bool   `json:"running,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	// StartedAt is when it started, in Unix milliseconds.
	StartedAt int64 `json:"started_at"`
}

// Exec is one agent's command on a node (issue #543), or a question about
// one it started in the background. SudoPassword is the node's sudo
// password from the owner's vault, given to sudo through its askpass
// helper; it is never logged or answered. ProcessID, on a run or a start,
// is the id the caller chose for it (IsProcessID), so that its result can
// be asked for with ExecOutput when the answer is lost on the way, as when
// the control plane restarts (issue #1060); the node makes one when empty.
type Exec struct {
	RequestID string `json:"request_id"`
	// Agent names the agent as the control plane knows it ("b-<chat>", "d-<dispatch>"), as a DeviceCall's does: a
	// process is that agent's, read and killed by it alone (issue #1060), as Coder keys a process by its chat
	// (agent/agentproc/process.go get). It is no credential; a control plane from before it names none.
	Agent          string `json:"agent,omitempty"`
	Action         string `json:"action"`
	Command        string `json:"command,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	ProcessID      string `json:"process_id,omitempty"`
	WaitSeconds    int    `json:"wait_seconds,omitempty"`
	SudoPassword   string `json:"sudo_password,omitempty"`
}

// ExecAnswer is what came of an Exec. Output is stdout and stderr together,
// as a terminal shows them; CutBytes is how much of its middle was left out.
// A command that could not be started, or a process not known, is Error.
type ExecAnswer struct {
	ProcessID string `json:"process_id,omitempty"`
	Running   bool   `json:"running,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Output    string `json:"output,omitempty"`
	CutBytes  int64  `json:"cut_bytes,omitempty"`
	Error     string `json:"error,omitempty"`
	// Processes are ExecList's answer.
	Processes []ExecProcess `json:"processes,omitempty"`
}

// DeviceAnswer is a phone tool's result as MCP has it: what the tool says,
// text or an image, and whether it failed. A phone that could not be started
// is a result that failed, with the reason.
type DeviceAnswer struct {
	Content []DeviceContent `json:"content"`
	IsError bool            `json:"isError"`
	// Take is a video tool's take as the node holds it (issue #817), for the control plane, which keeps it and
	// gives the agent the text only.
	Take *devicetool.Take `json:"take,omitempty"`
}

// DeviceContent is one part of a DeviceAnswer: text, or a PNG as base64.
type DeviceContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// DeviceView asks the node to present a view of its phone's screen (issue
// #417, step 3) on a connection of its own to PathDevice, with StreamID as
// ?stream=, as a TerminalOpen asks for a terminal's: both ends meet within
// TerminalMeetWithin.
//
// On that connection the node sends the screen as binary messages, one H.264
// access unit each in Annex-B with serve-emu's 16-byte SEMU header before it
// (DeviceFrameHeader), a key frame with the stream's SPS and PPS before it, and
// a DeviceViewMessage of type "state" or "screen" as text. The control plane
// sends DeviceViewMessages of the input types as text: the owner's, while the
// owner holds the phone.
type DeviceView struct {
	StreamID string `json:"stream_id"`
}

// The types of a DeviceViewMessage. From the node: the phone's state, and the
// screen's size in pixels. To it: serve-emu's input messages (LLP 0008, and
// T3 Code's Android client): a touch at a point from 0 to 1 of the screen, an
// Android key code, a text, the four buttons, and a fresh key frame asked for.
const (
	DeviceViewState   = "state"
	DeviceViewScreen  = "screen"
	DeviceViewTouch   = "touch"
	DeviceViewKey     = "key"
	DeviceViewText    = "text"
	DeviceViewBack    = "back"
	DeviceViewHome    = "home"
	DeviceViewRecents = "recents"
	DeviceViewPower   = "power"
	DeviceViewReset   = "reset-video"
)

// DeviceViewMessage is one text message of a phone's view.
type DeviceViewMessage struct {
	Type string `json:"type"`
	// State and Reason are the phone's, for "state".
	State  string `json:"state,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Width and Height are the screen's, for "screen".
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// Action is down, move or up, and X and Y the point from 0 to 1, for "touch".
	Action string  `json:"action,omitempty"`
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
	// Keycode is Android's KEYCODE_*, for "key".
	Keycode int `json:"keycode,omitempty"`
	// Text is what is typed, for "text".
	Text string `json:"text,omitempty"`
}

// DeviceFrameHeader is the size of serve-emu's SEMU header (version 1): the
// magic "SEMU", the version 1, a flags byte whose bit 0 marks a key frame, two
// bytes of zero, and the frame's time in microseconds as a big-endian uint64.
const DeviceFrameHeader = 16

// MaxDeviceFrameBytes bounds one message of a phone's view: a frame, as
// serve-emu bounds a frame's payload (16 MiB), with its header and SPS/PPS.
const MaxDeviceFrameBytes = 16<<20 + 4096

// Disposition kinds: what the node does with a claimed Dispatch.
const (
	DispositionRetain   = "retain"
	DispositionReattach = "reattach"
	DispositionRelease  = "release"
)

// Disposition answers one Claim.
type Disposition struct {
	DispatchID string `json:"dispatch_id"`
	Kind       string `json:"kind"`
}

// HelloResponse answers the registration.
type HelloResponse struct {
	NodeID           string        `json:"node_id"`
	Dispositions     []Disposition `json:"dispositions"`
	HeartbeatAfterMs int64         `json:"heartbeat_after_ms"`
	// GitHosts are the git hosts the control plane knows; the node tries each
	// and says in its heartbeat which it reaches.
	GitHosts []string `json:"git_hosts,omitempty"`
	// Tools are the tools the node should have; it installs a missing one and
	// says in its heartbeat what it has.
	Tools []Tool `json:"tools,omitempty"`
	// ReleaseURL is where the node's releases are: the manifests and binaries
	// the install script downloads. A node that updates itself looks there.
	ReleaseURL string `json:"release_url,omitempty"`
	// ControlPlaneVersion is the control plane's own version. It updates itself
	// to each release within minutes, so a node older than it looks for its
	// release at once (issue #783, after Tailscale's ClientVersion).
	ControlPlaneVersion string `json:"control_plane_version,omitempty"`
	// EndTakes are takes the node is to end, and DropTakes ones it is to remove, of those it said it holds.
	EndTakes  []TakeEnd `json:"end_takes,omitempty"`
	DropTakes []string  `json:"drop_takes,omitempty"`
	// QuestionParts says this control plane keeps a question's several
	// decisions (issue #1219), as its offers do. The node folds a question it
	// sends on a connection whose hello did not say it into one
	// (Ask.OneQuestion): a Dispatch offered by a later control plane may
	// report to an earlier one after a reconnect.
	QuestionParts bool `json:"question_parts,omitempty"`
	// AsksAcrossEpochs says this control plane answers a question asked again at a later epoch, under its first
	// report id, with the question it kept at an earlier one (issue #1553). A node moves a question still queued or
	// unanswered to the epoch a reattach gave only when it is said; a control plane of an earlier release does not
	// say it, and the node keeps its earlier replay.
	AsksAcrossEpochs bool `json:"asks_across_epochs,omitempty"`
	// WorkerMemoryMax is the memory, in bytes, that all the node's workers may use together: its allocatable
	// memory as the control plane computes it (issue #1313). The node makes it WorkerSlice's MemoryMax. Zero (a
	// node that never said its memory, or whose owner reserved all of it) and nil (not said, by a control plane of
	// an earlier release or one that could not read it): the node keeps the ceiling it applied last, never none.
	WorkerMemoryMax *int64 `json:"worker_memory_max,omitempty"`
}

// HeartbeatAck answers a heartbeat with the interval to the next one.
type HeartbeatAck struct {
	HeartbeatAfterMs int64 `json:"heartbeat_after_ms"`
	// GitHosts are the git hosts the control plane knows now.
	GitHosts []string `json:"git_hosts,omitempty"`
	// Tools are the tools the node should have now.
	Tools []Tool `json:"tools,omitempty"`
	// WorkerMemoryMax is HelloResponse's, as it is now: the owner's reserve may have changed since.
	WorkerMemoryMax *int64 `json:"worker_memory_max,omitempty"`
}

// Offer is a queued Dispatch for the node, with what it needs to prepare it.
// The node accepts it with a report of kind accept.
type Offer struct {
	DispatchID string `json:"dispatch_id"`
	TaskID     string `json:"task_id"`
	RunID      string `json:"run_id"`
	Profile    string `json:"profile"`
	RoleRouted bool   `json:"role_routed,omitempty"`
	// Instruction is the profile's, added to the worker's built-in instructions.
	Instruction string `json:"instruction,omitempty"`
	// Memory is what the agent keeps across its workers, and OwnerMemory what
	// every worker and Bot is told about the owner (issue #21): entries one per
	// line, as they were when the offer was made.
	Memory      string `json:"memory,omitempty"`
	OwnerMemory string `json:"owner_memory,omitempty"`
	// MemoryNotes lists the notes of the agent's memory (issue #589), each its
	// path and size, which the worker reads with the memory's tool when needed.
	MemoryNotes []string `json:"memory_notes,omitempty"`
	Spec        string   `json:"spec"`
	Repo        string   `json:"repo,omitempty"`
	// RepoHost and RepoKind say where Repo is and how that host is used
	// (internal/shared/githost).
	RepoHost string `json:"repo_host,omitempty"`
	RepoKind string `json:"repo_kind,omitempty"`
	// RepoToken is the host's token for this Dispatch, when the owner gave the
	// host one: git, gh and glab of this worker use it, and nothing else. The
	// node keeps it with the offer until the Dispatch ends; there is no proxy
	// on the node (docs/decisions/2026-11-13-worker-credentials-in-the-environment.md).
	RepoToken string `json:"repo_token,omitempty"`
	// GitName and GitEmail name the commit author. With a personal token they also name the committer.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// GitCommitterName and GitCommitterEmail name the App's bot for an App-backed offer (issue #1312).
	GitCommitterName  string `json:"git_committer_name,omitempty"`
	GitCommitterEmail string `json:"git_committer_email,omitempty"`
	// GitCoAuthor is the fallback Co-authored-by trailer when the App's bot authors a commit.
	GitCoAuthor string `json:"git_co_author,omitempty"`
	// RepoSSHURL is where the node clones and fetches Repo from over SSH,
	// when the owner registered it with one (issue #625). Git then runs
	// `hypomnema-node gitssh` as its ssh, which asks the agent API for the
	// control plane's key with AgentKey on each call; the node keeps no key.
	RepoSSHURL string `json:"repo_ssh_url,omitempty"`
	// ModelKey is the model gateway's key for this Dispatch, when AccountRef
	// is "gateway": the worker's CLI calls <control plane URL>/v1 with it (a
	// Claude Code worker its /v1/messages), for the offer's Model only. It is made as the offer is sent and revoked when
	// the Dispatch settles; the node keeps it with the offer until then.
	ModelKey string `json:"model_key,omitempty"`
	// ModelAPI is the wire a worker that can choose one speaks to the gateway for the model: "anthropic-messages"
	// for a Claude subscription's, "openai-responses" for a Codex subscription's, empty for chat (issue #549).
	ModelAPI string `json:"model_api,omitempty"`
	// ModelContextWindow and ModelMaxOutput are the gateway's sizes of the offer's model, in tokens, when it knows
	// them (issue #1019): the worker's CLI is told them, so it compacts before the window is full rather than at a
	// size it guesses. Zero when unknown.
	ModelContextWindow int64 `json:"model_context_window,omitempty"`
	ModelMaxOutput     int64 `json:"model_max_output,omitempty"`
	// AgyCredentials is the token pair of the Antigravity account an agy worker runs under (AccountRef), for the
	// Dispatch's runtime agy only (issue #1956): agy signs in with it from the node itself, with no gateway between.
	// The node writes it into the Conversation's own home for agy, which refreshes it there for the worker's life; the
	// control plane keeps its own pair and wants nothing back. The node keeps it with the offer until the Dispatch ends.
	AgyCredentials *AgyCredentials `json:"agy_credentials,omitempty"`
	// Uses are the Connections the Run's workers may use ("google:work");
	// AgentKey is this Dispatch's own key to the control plane's agent API,
	// with which the tool launcher asks for a token of one of them. It is
	// revoked when the Dispatch settles.
	Uses     []string `json:"uses,omitempty"`
	AgentKey string   `json:"agent_key,omitempty"`
	// Device is the device the control plane gives every worker, DeviceAndroid
	// while a node holds a phone (issue #417), as it gives the shared browser;
	// the worker is then told of the phone's tools and their guide.
	Device string `json:"device,omitempty"`
	Base   string `json:"base,omitempty"`
	// PushBranch is the branch publish_branch pushes the Task's commits to, when it is not the Task's own hyp/<id>:
	// the branch of the Task it continues. StartFrom is the branch its worktree starts from and PRBase the base of
	// the pull request it opens, when they are not Base (issue #690).
	PushBranch     string `json:"push_branch,omitempty"`
	StartFrom      string `json:"start_from,omitempty"`
	PRBase         string `json:"pr_base,omitempty"`
	ConversationID string `json:"conversation_id"`
	Worktree       string `json:"worktree"`
	Runtime        string `json:"runtime"`
	AccountRef     string `json:"account_ref"`
	CLISessionRef  string `json:"cli_session_ref,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	// Skills are the skills the worker is given (issue #21). The node fetches
	// each revision it does not have from PathSkills/<digest> and puts it
	// where the worker's CLI reads skills.
	Skills []Skill `json:"skills,omitempty"`
	// Tools are the names of Hypomnema's tools the worker gets, after its
	// profile's switches, and the commands it reaches an account with
	// through the service proxy (issue #723, decision 2.3; issue #789): the
	// node writes the "Tools" block of its rules from them
	// (agenttool.ToolGuide).
	Tools []string `json:"tools,omitempty"`
	// QuestionParts says the control plane keeps a question's several
	// decisions, their headers and their options' descriptions (issue #1219):
	// the node then lets the worker ask them. A control plane of an earlier
	// release does not say it, and its workers ask one question as before.
	QuestionParts bool `json:"question_parts,omitempty"`
	// GitHubApp says the owner's GitHub App is installed on Repo (issue #1262): the offer carries no RepoToken, and
	// the node asks the agent API (agenttool.PathGitHubToken) with AgentKey for a token of the App's, good for an
	// hour and for Repo alone, at each use: its own clone and push, and the worker's gh and git. The worker waits
	// for its pull request's CI with `hypomnema ci wait`, which the App's events end. Sent only to a node that said
	// GitHubApp at hello.
	GitHubApp bool `json:"github_app,omitempty"`
	// MemoryLimit is the worker's own memory ceiling, in bytes, from its profile's limits.memory (issue #1313): the
	// node makes it the MemoryMax of the worker's scope. Zero: none of its own, only the node's WorkerSlice.
	MemoryLimit int64 `json:"memory_limit,omitempty"`
}

// Skill is one skill a worker is given, at one revision; its digest names
// its files (internal/shared/skillpack).
type Skill struct {
	Name     string `json:"name"`
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
	// Requires is what the agent had to have to be given it
	// ("integration:superset", issue #536): an Integration's guide is one.
	Requires []string `json:"requires,omitempty"`
}

// Stop asks the node to stop a Dispatch's worker.
type Stop struct {
	DispatchID string `json:"dispatch_id"`
	Epoch      int    `json:"epoch"`
}

// Report kinds: the node calls of the orchestration core (issue #19).
const (
	ReportAccept        = "accept"
	ReportLowDisk       = "low_disk"
	ReportStarted       = "started"
	ReportHeartbeat     = "heartbeat"
	ReportEffect        = "effect"
	ReportPublishedHead = "published_head"
	ReportQuestion      = "question"
	ReportAnswerAck     = "answer_ack"
	ReportMessageAck    = "message_ack"
	ReportFinished      = "finished"
	ReportExited        = "exited"
	ReportStopped       = "stopped"
	ReportReattach      = "reattach"
	// ReportTurnUsage is one turn's usage of a worker that calls its model from the node (issue #2118), sent when
	// the turn ends.
	ReportTurnUsage = "turn_usage"
)

// PublishedHead reports a branch update performed by the node for this Dispatch.
type PublishedHead struct {
	Branch string `json:"branch"`
	SHA    string `json:"sha"`
}

// Report is one node call about a Dispatch. ReportID is its request id: a
// report sent again with the same id and payload gets the same answer.
type Report struct {
	ReportID   string          `json:"report_id"`
	Kind       string          `json:"kind"`
	DispatchID string          `json:"dispatch_id"`
	Epoch      int             `json:"epoch"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// Acknowledgement statuses (Omnara).
const (
	// AckCommitted: the report was applied, now or before; Response is its answer.
	AckCommitted = "committed"
	// AckRejected: the report can never apply (a stale epoch, a settled
	// Dispatch, an invalid payload); do not resend it.
	AckRejected = "permanent_reject"
	// AckTransient: it failed for a reason that may pass; resend it.
	AckTransient = "transient_error"
)

// ReportAck answers one report.
type ReportAck struct {
	ReportID string          `json:"report_id"`
	Status   string          `json:"status"`
	Response json.RawMessage `json:"response,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// Error is sent before the control plane closes the socket.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes.
const (
	// ErrorReplaced: another connection of the same node took over.
	ErrorReplaced = "presence_replaced"
	ErrorInvalid  = "invalid_message"
)

// Exited is the payload of an exited report. Confirmed says the node queued it from an exit record that proves
// the worker ended (the joint design for issues #1546 and #1548, N3): set by every node that says ConfirmsExits,
// absent from a report an earlier release queued. The control plane takes a confirmed exit as the confirmation of a
// stop that was not confirmed in time, whatever the node's hello said, and hashes no payload into its receipt, so a
// repeat with or without it is the same call; a control plane that does not read it ignores it.
type Exited struct {
	Confirmed  bool        `json:"confirmed,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
}

// Stopped is the optional payload of a stopped report (earlier nodes send none).
type Stopped struct {
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
}

// DispatchHeartbeat is the optional payload of a ReportHeartbeat report (issue #2057; earlier nodes send none).
// BackgroundWork reports that the worker's turn is actively waiting on an in-turn non-daemon backgrounded command
// (agy 1.5.10+ keeps session/prompt open while a run_command runs in the background; Orca
// antigravity-dialect.ts:253-254) so the control plane refreshes progress_at instead of escalating StallAfter during
// a silent command. Omitted when false so older control planes receive the exact empty heartbeat payload; a control
// plane that does not read it ignores it.
type DispatchHeartbeat struct {
	BackgroundWork bool `json:"background_work,omitempty"`
}

// Started is the payload of a started report.
type Started struct {
	ProcessRef    string      `json:"process_ref"`
	CLISessionRef string      `json:"cli_session_ref"`
	Checkpoint    *Checkpoint `json:"checkpoint,omitempty"`
}

// Effect is the payload of an effect report.
type Effect struct {
	Seq     int    `json:"seq"`
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Phase   string `json:"phase"`
	Payload string `json:"payload,omitempty"`
}

// The bounds of a question the control plane keeps, counted in characters
// (runes) of the trimmed text, declared here once for the control plane that
// enforces them and the worker's tools that check them before asking (issue
// #1518), as Omnara's ask_question tool checks its input with the
// interactionform package its store parses with (internal/harness/tools/
// interaction_tools.go:26-28 at 2ef7f95). MaxQuestionText bounds a decision's
// text and each option's description; MaxMoreQuestions the decisions after
// the first; MaxQuestionHeader a decision's header; MaxOptions a decision's
// options, "Other" included.
const (
	MaxQuestionText   = 4000
	MaxMoreQuestions  = 2
	MaxQuestionHeader = 30
	MaxOptions        = 10
)

// Option is one choice of a question. Description, one sentence on what
// choosing it changes, came with issue #1219; a node or a control plane
// before it leaves it out.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	AllowsText  bool   `json:"allows_text,omitempty"`
}

// Part is one decision a question asks after its first (issue #1219).
type Part struct {
	Header  string   `json:"header,omitempty"`
	Text    string   `json:"text"`
	Options []Option `json:"options,omitempty"`
}

// Ask is the payload of a question report, and a Gate in a finished one.
// Text and Options are its first decision, as before issue #1219, so a
// control plane before it reads that one; Header and More came with it.
type Ask struct {
	Header  string   `json:"header,omitempty"`
	Text    string   `json:"text"`
	Options []Option `json:"options,omitempty"`
	More    []Part   `json:"more,omitempty"`
	// To is "coordinator" or "owner".
	To string `json:"to"`
}

// OneQuestion is the question as a control plane before issue #1219 keeps
// it, which stores one question's text and options' labels only: the header
// before the text and each option's description after it. A question of
// several decisions becomes one free-text question that lists each with its
// options, to be answered in turn, since that control plane would keep only
// the first decision and its choice; nothing is lost either way.
func (a Ask) OneQuestion() Ask {
	if len(a.More) == 0 {
		var b strings.Builder

		b.WriteString(titled(a.Header, a.Text))

		options := make([]Option, len(a.Options))
		for i, o := range a.Options {
			if o.Description != "" {
				b.WriteString("\n" + strconv.Itoa(i+1) + ". " + o.Label + ": " + o.Description)
			}

			options[i] = Option{Label: o.Label, AllowsText: o.AllowsText}
		}

		if len(a.Options) == 0 {
			options = nil
		}

		return Ask{Text: b.String(), Options: options, To: a.To}
	}

	var b strings.Builder

	b.WriteString("Answer each decision in turn:")

	for i, p := range append([]Part{{Header: a.Header, Text: a.Text, Options: a.Options}}, a.More...) {
		b.WriteString("\n" + strconv.Itoa(i+1) + ". " + titled(p.Header, p.Text))

		for _, o := range p.Options {
			b.WriteString("\n   - " + o.Label)

			if o.Description != "" {
				b.WriteString(": " + o.Description)
			}
		}
	}

	return Ask{Text: b.String(), To: a.To}
}

func titled(header, text string) string {
	if header == "" {
		return text
	}

	return header + ": " + text
}

// AnswerAck is the payload of an answer_ack report.
type AnswerAck struct {
	QuestionID string `json:"question_id"`
}

// SteerMessage is a live message sent to a running Dispatch (issue #688).
// The node delivers messages to a worker in FIFO order by Seq and acknowledges
// each with a ReportMessageAck report.
type SteerMessage struct {
	ID         string `json:"id"`
	Seq        int64  `json:"seq"`
	DispatchID string `json:"dispatch_id"`
	SenderKind string `json:"sender_kind"`
	SenderID   string `json:"sender_id,omitempty"`
	Body       string `json:"body"`
}

// MessageAck is the payload of a message_ack report (issue #688).
// Fallback says the runtime could not inject the message mid-turn (e.g. an ACP
// CLI without _session/steering), so the control plane should fall back to
// steered restart or follow-up.
type MessageAck struct {
	MessageID string `json:"message_id"`
	Fallback  bool   `json:"fallback,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Evidence is one piece of proof in a result, such as a pull request.
type Evidence struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// Exit is how the worker process ended.
type Exit struct {
	Kind   string `json:"kind"`
	Code   *int   `json:"code,omitempty"`
	Signal string `json:"signal,omitempty"`
	// Reason is ExitOOMKilled when the kernel killed a process of the worker for memory (issue #1313); empty
	// otherwise.
	Reason string `json:"reason,omitempty"`
}

// ExitOOMKilled is the Exit reason of a worker one of whose processes the kernel killed for memory, from its scope's
// memory.events oom_kill count (issue #1313), as Kubernetes says OOMKilled for a container's (containerd
// internal/cri/server/helpers.go oomExitReason).
const ExitOOMKilled = "oom_killed"

// Usage is what the worker spent.
type Usage struct {
	Input      int64 `json:"input,omitempty"`
	Output     int64 `json:"output,omitempty"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
	// Reasoning is the thought tokens, a part of Output where the agent says (issue #1996).
	Reasoning int64 `json:"reasoning,omitempty"`
}

// TurnUsage is the payload of a turn_usage report: one turn of a worker that calls its model from the node, with no
// gateway between (agy; issue #2118), sent when the turn ends. It is what one session/prompt consumed, summed over
// agy's own model calls (never the context's size), as agy reports it once at the turn's end (omp
// step-writer.ts:92-108). Turn counts the Dispatch's turns from 1, so a report sent again names the same turn; At is
// when the turn ended and DurationMs how long it took from its prompt.
type TurnUsage struct {
	Turn       int       `json:"turn"`
	At         time.Time `json:"at"`
	DurationMs int64     `json:"duration_ms,omitempty"`
	Usage      Usage     `json:"usage"`
}

// Finished is the payload of a finished report. Class is empty for success,
// else a failure class (start_failed, needs_auth, rate_limited, worker_error, policy_refusal).
type Finished struct {
	Class    string     `json:"class,omitempty"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	Summary  string     `json:"summary"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Exit     Exit       `json:"exit"`
	// Usage is what the worker spent, over all its turns (issue #2118).
	Usage *Usage `json:"usage,omitempty"`
	Gate  *Ask   `json:"gate,omitempty"`
	// ContextOverflow says a worker_error was the CLI's session outgrowing the model's context window (issue #1052),
	// as Codex tells its ContextWindowExceeded apart (codex-rs/protocol/src/error.rs:146-149): resuming the session
	// fails again, so the next Dispatch starts a new one.
	ContextOverflow bool `json:"context_overflow,omitempty"`
	// ResumeFailed says a resumed Dispatch failed before completing a turn, so
	// the control plane closes the Conversation and falls back to hand-off (issue #688).
	ResumeFailed bool `json:"resume_failed,omitempty"`
	// CoolingCode is why a rate_limited worker's account cools, when the worker knows better than a rate limit
	// (issue #1956): an agy worker whose account's quota is used up says usage_limit, one Google suspended for its
	// terms of service says auth, as the gateway parks the account for the same words (#1867, #1862). Empty is
	// rate_limit.
	CoolingCode string `json:"cooling_code,omitempty"`
	// Checkpoint is the post-turn hidden Git snapshot captured after the worker settled (issue #1980).
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
}

// Reattach is the payload of a reattach report.
type Reattach struct {
	ProcessRef string `json:"process_ref"`
}

// Answer is the owner's or the coordinator's answer: an option, a text, or both.
type Answer struct {
	Option *int   `json:"option,omitempty"`
	Text   string `json:"text,omitempty"`
	// More answers the question's more decisions, in their order (issue #1219).
	More []Choice `json:"more,omitempty"`
}

// Choice is the answer to one of a question's more decisions.
type Choice struct {
	Option *int   `json:"option,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Question is the payload of an answer message: an answered question a
// worker waits for. The node passes it on, then acknowledges it with an
// answer_ack report.
type Question struct {
	ID          string   `json:"id"`
	DispatchID  string   `json:"dispatch_id"`
	Mode        string   `json:"mode"`
	AddressedTo string   `json:"addressed_to"`
	Header      string   `json:"header,omitempty"`
	Text        string   `json:"text"`
	Options     []Option `json:"options"`
	More        []Part   `json:"more,omitempty"`
	Status      string   `json:"status"`
	Answer      *Answer  `json:"answer,omitempty"`
	AnsweredBy  string   `json:"answered_by,omitempty"`
}

// Accepted is the response to an accept or reattach report.
type Accepted struct {
	Epoch          int       `json:"epoch"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	Recovery       bool      `json:"recovery"`
	CLISessionRef  string    `json:"cli_session_ref,omitempty"`
	// Gate is the answered decision the Dispatch resumes from.
	Gate *Question `json:"gate,omitempty"`
	// FollowUp is more work the coordinator or the owner asked of a Task that
	// had succeeded (issue #666); the worker continues with it.
	FollowUp string `json:"follow_up,omitempty"`
}

// Beat is the response to a heartbeat report.
type Beat struct {
	LeaseExpiresAt time.Time      `json:"lease_expires_at"`
	StopRequested  bool           `json:"stop_requested"`
	Answers        []Question     `json:"answers"`
	Messages       []SteerMessage `json:"messages,omitempty"`
}

// Asked is the response to a question report.
type Asked struct {
	QuestionID string `json:"question_id"`
}

// A worker's transcript (issue #43): what it said and did, as items the node
// sends in order while the worker runs and after. The node reads them from the
// worker's journal with a cursor that moves when the control plane
// acknowledges a batch, as Omnigent's forwarder
// (omnigent/harnesses/claude_native/forwarder.py,
// runner/transports/ws_tunnel/event_delivery.py at cf1021e).

// Item kinds, the same for every runtime.
const (
	// ItemMessage is the worker's text.
	ItemMessage = "message"
	// ItemReasoning is its thinking, when the runtime gives it.
	ItemReasoning = "reasoning"
	// ItemToolCall is a tool it called: CallID, Tool and Input.
	ItemToolCall = "tool_call"
	// ItemToolResult is what the call answered: CallID, Text and Failed.
	ItemToolResult = "tool_result"
	// ItemNotice is something of the runtime, such as a rate limit.
	ItemNotice = "notice"
)

// Bounds of a transcript batch. One batch is at most MaxBatchItems items and
// MaxBatchBytes (Omnigent: 32 events, 256 KiB); the node cuts an item to
// MaxItemBytes (inferred; Omnara keeps 50 KiB of a tool result inline).
const (
	MaxItemBytes  = 64 << 10
	MaxBatchItems = 32
	MaxBatchBytes = 256 << 10
)

// Item is one entry of a worker's transcript.
type Item struct {
	// Seq numbers a Dispatch's items from 1.
	Seq    int64           `json:"seq"`
	Kind   string          `json:"kind"`
	Text   string          `json:"text,omitempty"`
	CallID string          `json:"call_id,omitempty"`
	Tool   string          `json:"tool,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Failed bool            `json:"failed,omitempty"`
}

// Items is the payload of a transcript_items message: the next items of one
// Dispatch, in order.
type Items struct {
	DispatchID string `json:"dispatch_id"`
	Items      []Item `json:"items"`
}

// ItemsAck answers a transcript_items message. Seq is the newest item the
// control plane holds for the Dispatch; Status is an acknowledgement status.
type ItemsAck struct {
	DispatchID string `json:"dispatch_id"`
	Seq        int64  `json:"seq"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
}

// A process's id on a node (issue #1060): "proc_" and lowercase hex. The node
// makes one for a command, or takes the one its caller chose, as Coder's
// agent names a process after the tool call that started it
// (agent/agentproc/api.go:92-98 handleStartProcess); one chosen must have the
// shape the node makes and not be taken, as a chat's id a client chooses
// (orchestration/chats.go:458-461,504-511, after t3code's
// apps/web/src/hooks/useHandleNewThread.ts:404-405).
const (
	processIDPrefix  = "proc_"
	processIDMinHex  = 12
	processIDMaxHex  = 32
	processIDNewHex  = 24
	processIDHexBase = "0123456789abcdef"
)

// NewProcessID is a new process id, chosen by a caller before it asks.
func NewProcessID() string {
	raw := make([]byte, processIDNewHex/2)
	_, _ = rand.Read(raw)

	return processIDPrefix + hex.EncodeToString(raw)
}

// IsProcessID says whether id has the shape of a process's id.
func IsProcessID(id string) bool {
	digits, ok := strings.CutPrefix(id, processIDPrefix)
	if !ok || len(digits) < processIDMinHex || len(digits) > processIDMaxHex {
		return false
	}

	return strings.Trim(digits, processIDHexBase) == ""
}
