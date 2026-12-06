package clientapi

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

var (
	// Pure LLM-only background command wakes (orchestration/background.go).
	backgroundCommandWakeRe = regexp.MustCompile(`^Background command bg_[A-Za-z0-9_]+ `)

	// Run custody notices (orchestration/run_custody.go and migration 00173).
	movedToMainRe = regexp.MustCompile(
		`^Runs? (run_[A-Za-z0-9_]+(?:, run_[A-Za-z0-9_]+)*) moved to chat cht_[A-Za-z0-9_]+, the Bot's main chat now;`,
	)
	movedFromMainRe = regexp.MustCompile(
		`^Runs? (run_[A-Za-z0-9_]+(?:, run_[A-Za-z0-9_]+)*) moved here from chat cht_[A-Za-z0-9_]+`,
	)
	routedSenderRe = regexp.MustCompile(`^Run run_[A-Za-z0-9_]+ went to chat cht_[A-Za-z0-9_]+ of ([^,;]+),`)
	routedOwnerRe  = regexp.MustCompile(`^(.+?) created run run_[A-Za-z0-9_]+ on (\S+) from its chat cht_[A-Za-z0-9_]+;`)
	assignedRunRe  = regexp.MustCompile(`^The owner assigned run run_[A-Za-z0-9_]+ to this chat\.`)

	// Connection request decision wakes (orchestration/connectionrequests.go).
	connGrantedRe    = regexp.MustCompile(`^Connection granted: the owner gave you ([^,]+), always for this Bot\.`)
	connDeclinedRe   = regexp.MustCompile(`^Connection declined: the owner did not give you ([^.]+)\.`)
	connNotGrantedRe = regexp.MustCompile(`^Connection not granted: (\S+) was not given, since ([^.]+)\.`)
)

// shownChatMessage prepares a stored chat message for human-facing clients (ListChatMessages and StreamChat).
// Stored DB rows stay untouched so coordinator LLM context keeps its full instructions; human timelines never
// receive raw internal IDs, CLI instructions, second-person LLM prompts, or internal runtime names.
func shownChatMessage(d orchestration.ToolDisplay, m orchestration.ChatMessage) (orchestration.ChatMessage, bool) {
	shown, ok := coordinator.ShownMessage(d, m)
	if !ok {
		return shown, false
	}

	if shown.Role != orchestration.ChatSystem {
		return shown, true
	}

	if shown.Kind == orchestration.ChatFailed {
		shown.Text = humanizeFailedNotice(shown.Text)

		return shown, true
	}

	if shown.Kind == orchestration.ChatWake && shown.EventSeq == 0 && shown.Wake == nil {
		if backgroundCommandWakeRe.MatchString(shown.Text) {
			return shown, false
		}

		if shown.DisplayText != "" {
			shown.Text = shown.DisplayText
		} else {
			shown.Text = humanizeSystemWakeNotice(shown.Text)
		}
	}

	return shown, true
}

func humanizeFailedNotice(text string) string {
	if rest, ok := strings.CutPrefix(text, "pi's model call failed: "); ok {
		return "Model call failed: " + rest
	}

	if rest, ok := strings.CutPrefix(text, "pi's compaction failed: "); ok {
		return "Context compaction failed: " + rest
	}

	return text
}

func humanizeSystemWakeNotice(text string) string {
	if m := movedToMainRe.FindStringSubmatch(text); m != nil {
		n := strings.Count(m[1], ",") + 1
		if n == 1 {
			return "1 run moved to this bot's main chat"
		}

		return fmt.Sprintf("%d runs moved to this bot's main chat", n)
	}

	if m := movedFromMainRe.FindStringSubmatch(text); m != nil {
		n := strings.Count(m[1], ",") + 1
		if n == 1 {
			return "1 run moved here from the previous main chat"
		}

		return fmt.Sprintf("%d runs moved here from the previous main chat", n)
	}

	if m := routedSenderRe.FindStringSubmatch(text); m != nil {
		return fmt.Sprintf("Run routed to %s's chat", strings.TrimSpace(m[1]))
	}

	if m := routedOwnerRe.FindStringSubmatch(text); m != nil {
		return fmt.Sprintf("%s routed a run on %s to this chat", strings.TrimSpace(m[1]), m[2])
	}

	if assignedRunRe.MatchString(text) {
		return "Run assigned to this chat"
	}

	if m := connGrantedRe.FindStringSubmatch(text); m != nil {
		return "Connection granted: " + strings.TrimSpace(m[1])
	}

	if m := connDeclinedRe.FindStringSubmatch(text); m != nil {
		return "Connection declined: " + strings.TrimSpace(m[1])
	}

	if m := connNotGrantedRe.FindStringSubmatch(text); m != nil {
		return fmt.Sprintf("Connection not granted: %s (%s)", strings.TrimSpace(m[1]), strings.TrimSpace(m[2]))
	}

	return text
}
