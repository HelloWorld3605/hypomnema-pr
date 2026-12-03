// Package alerting is the detection layer in code (issue #1757): sources look at the owner's systems and report
// what is wrong as Findings, a state machine decides when a finding fires, recovers and resolves and whether the owner
// is told, and destinations tell him. No model takes part in any of it: what a card says is a template over what a
// source found.
//
// The layout is Grafana's ngalert (pkg/services/ngalert: schedule, state, store), with its rows kept by
// orchestration/alertingstore. A source is Versus's SignalSource (pkg/core/agent_signal.go:45, registered as in
// pkg/signalsources/registry.go:65), a finding Robusta's Finding (core/reporting/base.py:248) and Keep's AlertDto, the
// states Grafana's (state/state.go) and the notices Grafana's NeedsSending (state/state.go:621) with Versus's notified
// severity (pkg/storage/detection_episode.go), a destination Robusta's SinkBase with its match
// (core/sinks/sink_base.py:185).
package alerting

import (
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// Fingerprint names one condition: the source that found it, what it is about and which rule it broke.
type Fingerprint = alertingstore.Fingerprint

// Severity is how bad a finding is.
type Severity = alertingstore.Severity

// The severities, from the least (Versus's three).
const (
	SeverityInfo     = alertingstore.SeverityInfo
	SeverityWarning  = alertingstore.SeverityWarning
	SeverityCritical = alertingstore.SeverityCritical
)

// Block is one part of a finding's body: text, a table, a link or a file.
type Block = alertingstore.Block

// The kinds of a block, after Robusta's MarkdownBlock, TableBlock, LinksBlock and FileBlock.
const (
	BlockText  = alertingstore.BlockText
	BlockTable = alertingstore.BlockTable
	BlockLink  = alertingstore.BlockLink
	BlockFile  = alertingstore.BlockFile
)

// Status says whether a finding's condition holds: Robusta's FindingStatus (core/reporting/base.py:70), Keep's
// AlertDto status.
type Status string

// The statuses.
const (
	StatusFiring   Status = "firing"
	StatusResolved Status = "resolved"
)

// Finding is a condition a source found, and how it stands. A source sets the fingerprint's Subject and Rule, the
// title, severity, labels and blocks; its Source is the source's name whatever the source sets, and a Status left
// empty is firing. StartsAt and EndsAt are the episode's, set from the store when the finding is told: when it was
// first seen, and when it was resolved (zero while it is open).
type Finding struct {
	Fingerprint
	Title    string
	Severity Severity
	Labels   map[string]string
	Blocks   []Block
	Status   Status
	StartsAt time.Time
	EndsAt   time.Time
}

// findingOf is a stored finding as it is told.
func findingOf(f alertingstore.Finding) Finding {
	out := Finding{
		Fingerprint: f.Fingerprint, Title: f.Title, Severity: f.Severity, Labels: f.Labels, Blocks: f.Blocks,
		Status: StatusFiring, StartsAt: f.StartsAt,
	}

	if f.State == alertingstore.StateResolved {
		out.Status = StatusResolved

		if f.EndsAt != nil {
			out.EndsAt = *f.EndsAt
		}
	}

	return out
}

// rank orders the severities; a finding never told has none, below every severity.
func rank(s Severity) int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarning:
		return 2
	case SeverityCritical:
		return 3
	default:
		return 0
	}
}

// highest is the higher of two severities.
func highest(a, b Severity) Severity {
	if rank(b) > rank(a) {
		return b
	}

	return a
}
