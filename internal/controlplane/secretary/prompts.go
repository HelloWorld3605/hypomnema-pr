// Package secretary ships the control plane's built-in secretary Routines (triage and brief) and their prompts with
// each release (issue #1814). Prompts are embedded in the binary and applied on startup while preserving owner edits
// and respecting deletion via builtin_routine_receipts (Orca bot-look-around-prompt.ts; OpenClaw heartbeat.md:55-58).
package secretary

import _ "embed"

// Built-in Routine keys for the secretary (issue #1814).
const (
	BuiltinKeyTriage = "secretary.triage"
	BuiltinKeyBrief  = "secretary.brief"
)

//go:embed prompts/triage.md
var triagePrompt string

//go:embed prompts/brief.md
var briefPrompt string

// TriagePrompt returns the release-embedded prompt for the secretary's triage Routine.
func TriagePrompt() string { return triagePrompt }

// BriefPrompt returns the release-embedded prompt for the secretary's brief Routine.
func BriefPrompt() string { return briefPrompt }
