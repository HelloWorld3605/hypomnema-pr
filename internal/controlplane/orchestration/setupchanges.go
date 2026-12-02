package orchestration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Setup changes (issue #169, part 3): the Bot coordinator alone makes,
// changes and removes Bots and worker profiles besides the owner, from its
// chat, with the operations the owner uses. A change applies at once and
// leaves a receipt in the chat with Undo, after OpenMausBot
// (docs/approval-levels.md L111-114: a team setup change applies at once and
// leaves a one-line receipt with Undo; server/chief-of-staff.ts L21: the
// Chief adds a bot without asking and says so). An undo is refused once what
// it would undo was changed or used since (server/team-setup-requests.ts
// L393-425). Who may make a change is the client API's to decide, from the
// caller's token; this package checks that the chat talks with the Bot
// coordinator and records the change.

// Kinds of what a setup change is about, and what was done.
const (
	changeBot     = "bot"
	changeProfile = "profile"

	actionMade    = "made"
	actionChanged = "changed"
	actionRemoved = "removed"
)

// SetupChange is a change of a Bot or a profile the Bot coordinator made from
// a chat.
type SetupChange struct {
	ID     string
	ChatID string
	// Kind is bot or profile; Action made, changed or removed.
	Kind   string
	Name   string
	Action string
	// CanUndo says an undo would be taken now; Problem says why not.
	CanUndo   bool
	Problem   string
	CreatedAt time.Time
	UndoneAt  *time.Time
}

// botSettings is what a Bot was before a change: everything a change sets.
// Its memory is not: a change keeps it, and a Bot with a memory is not
// removed.
type botSettings struct {
	// Name is what the Bot was called; it is not part of its revision, so a revision from before a Bot could be
	// renamed stays the same (issue #466).
	Name      string   `json:"name,omitempty"`
	Provider  string   `json:"provider,omitempty"`
	Model     string   `json:"model,omitempty"`
	Fallbacks []string `json:"fallbacks,omitempty"`
	Effort    string   `json:"effort,omitempty"`
	// Instructions keep the key they were recorded under while they were the Bot's persona (until 2026-11-28,
	// issue #1336), as GuaranteedDispatches keeps max_dispatches: an undo compares a hash of these settings, which
	// another key would make stale.
	Instructions string    `json:"persona,omitempty"`
	Skills       []string  `json:"skills,omitempty"`
	SkillsOff    []string  `json:"skills_off,omitempty"`
	Preset       string    `json:"preset,omitempty"`
	Tools        []string  `json:"tools,omitempty"`
	ToolsOff     []string  `json:"tools_off,omitempty"`
	Connections  AllowList `json:"connections"`
	Workers      AllowList `json:"workers"`
	// ToolDisplay is empty for ToolsOn, so a Bot's revision from before it was a setting stays the same.
	ToolDisplay ToolDisplay `json:"tool_display,omitempty"`
	// Scopes are left out when there are none, so a Bot's revision from before they were a setting stays the same.
	Scopes map[string]ConnectionScope `json:"scopes,omitempty"`
	// GuaranteedDispatches is left out for the default, so a Bot's revision from before it was a setting stays the
	// same. It keeps the key it was recorded under while it was the Bot's limit (until 2026-11-17, issue #731).
	GuaranteedDispatches int `json:"max_dispatches,omitempty"`
	// OwnerAccounts is kept only when the Bot reads the owner's accounts only (issue #1023): an undo puts that
	// back, and a Bot that uses them keeps the revision it had before it was a setting.
	OwnerAccounts string `json:"owner_accounts,omitempty"`
}

func settingsOfBot(b Bot) botSettings {
	display := b.ToolDisplay
	if display == ToolsOn {
		display = ""
	}

	return botSettings{
		Name: b.Name, Provider: b.Provider, Model: b.Model, Effort: b.Effort, Instructions: b.Instructions,
		Skills:    b.Skills,
		Fallbacks: b.Fallbacks,
		SkillsOff: b.SkillsOff, Preset: b.Preset, Tools: b.Tools, ToolsOff: b.ToolsOff,
		Connections: b.Connections, Workers: b.Workers,
		ToolDisplay: display, Scopes: b.Scopes, GuaranteedDispatches: b.GuaranteedDispatches,
		OwnerAccounts: ownerAccountsKept(b.OwnerAccounts),
	}
}

func ownerAccountsKept(o string) string {
	if o == OwnerAccountsRead {
		return o
	}

	return ""
}

// bot is the Bot of id with these settings. A record made before a Bot's settings kept its name gives it its id
// as its name, which no other Bot has.
func (b botSettings) bot(id string) Bot {
	name := b.Name
	if name == "" {
		name = id
	}

	return Bot{
		ID: id, Name: name,
		AgentSpec: AgentSpec{
			Provider: b.Provider, Model: b.Model, Effort: b.Effort, Instructions: b.Instructions, Skills: b.Skills,
			Fallbacks: b.Fallbacks, SkillsOff: b.SkillsOff, Preset: b.Preset, Tools: b.Tools, ToolsOff: b.ToolsOff,
		},
		Connections: b.Connections, Workers: b.Workers,
		ToolDisplay: b.ToolDisplay, Scopes: b.Scopes, GuaranteedDispatches: b.GuaranteedDispatches,
		OwnerAccounts: b.OwnerAccounts,
	}
}

// botRevision names a Bot's settings, as OpenMausBot's teamSetupRevision: a
// change of any of them since makes an undo stale; its memory does not.
func botRevision(b Bot) string {
	settings := settingsOfBot(b)
	settings.Name = ""

	raw, err := json.Marshal(settings)
	if err != nil {
		panic(fmt.Sprintf("encoding a bot's settings: %v", err))
	}

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// changeFromChat checks the chat a setup change is made from: it exists and
// talks with the main Bot. No chat is the owner's change.
func changeFromChat(ctx context.Context, q *store.Queries, chat string) error {
	if chat == "" {
		return nil
	}

	row, err := q.GetChat(ctx, chat)
	if err != nil {
		return notFound(err, "chat", chat)
	}

	if row.BotID != DefaultBotID {
		return fmt.Errorf("%w: only the main bot makes and changes bots and profiles, and chat %s talks with bot %s",
			ErrForbidden, chat, row.BotID)
	}

	return nil
}

func (s *Service) recordChange(ctx context.Context, q *store.Queries, now int64, chat, kind, name, action string,
	before any, after string,
) error {
	var stored sql.NullString

	if before != nil {
		raw, err := json.Marshal(before)
		if err != nil {
			return fmt.Errorf("recording what undoes the change: %w", err)
		}

		stored = sql.NullString{String: string(raw), Valid: true}
	}

	return q.InsertSetupChange(ctx, store.InsertSetupChangeParams{
		ID: s.newID("chg"), ChatID: chat, Kind: kind, Name: name, Action: action, Before: stored, After: after,
		Now: now,
	})
}

// PutBotFromChat is PutBot by the Bot coordinator from its chat.
func (s *Service) PutBotFromChat(ctx context.Context, chat string, b Bot) (Bot, error) {
	if chat == "" {
		return Bot{}, fmt.Errorf("%w: a bot's change is made from a chat", ErrInvalid)
	}

	return s.putBot(ctx, chat, b)
}

// DeleteBotFromChat is DeleteBot by the Bot coordinator from its chat.
func (s *Service) DeleteBotFromChat(ctx context.Context, chat, name string) error {
	if chat == "" {
		return fmt.Errorf("%w: a bot's change is made from a chat", ErrInvalid)
	}

	return s.deleteBot(ctx, chat, name)
}

// ApplyProfileFromChat is ApplyProfile by the Bot coordinator from its chat.
func (s *Service) ApplyProfileFromChat(ctx context.Context, chat, name, source string,
) (profilestore.Profile, bool, error) {
	if chat == "" {
		return profilestore.Profile{}, false, fmt.Errorf("%w: a bot's change is made from a chat", ErrInvalid)
	}

	return s.applyProfile(ctx, chat, name, source)
}

// ListSetupChanges returns the changes made from a chat, the oldest first,
// each saying whether it can be undone now.
func (s *Service) ListSetupChanges(ctx context.Context, chat string) ([]SetupChange, error) {
	q := s.read()

	rows, err := q.ListSetupChangesOfChat(ctx, chat)
	if err != nil {
		return nil, fmt.Errorf("listing the setup changes of chat %s: %w", chat, err)
	}

	out := make([]SetupChange, 0, len(rows))

	for _, r := range rows {
		c, err := setupChange(ctx, q, r)
		if err != nil {
			return nil, err
		}

		out = append(out, c)
	}

	return out, nil
}

// GetSetupChange returns one change.
func (s *Service) GetSetupChange(ctx context.Context, id string) (SetupChange, error) {
	q := s.read()

	row, err := q.GetSetupChange(ctx, id)
	if err != nil {
		return SetupChange{}, notFound(err, "setup change", id)
	}

	return setupChange(ctx, q, row)
}

func setupChange(ctx context.Context, q *store.Queries, r store.SetupChange) (SetupChange, error) {
	c := SetupChange{
		ID: r.ID, ChatID: r.ChatID, Kind: r.Kind, Name: r.Name, Action: r.Action, CreatedAt: millis(r.CreatedAt),
		UndoneAt: optionalTime(r.UndoneAt),
	}

	err := undoProblem(ctx, q, r)

	switch {
	case err == nil:
		c.CanUndo = true
	case errors.Is(err, ErrConflict):
		c.Problem = strings.TrimPrefix(err.Error(), ErrConflict.Error()+": ")
	default:
		return SetupChange{}, err
	}

	return c, nil
}

// undoStale is OpenMausBot's UNDO_STALE, in this repository's words.
const undoStale = "was changed or used since; change it by hand"

// undoProblem says why a change cannot be undone now, as a conflict, or nil
// when it can.
func undoProblem(ctx context.Context, q *store.Queries, r store.SetupChange) error {
	if r.UndoneAt.Valid {
		return fmt.Errorf("%w: this change was undone", ErrConflict)
	}

	last, err := q.LastSetupChangeOf(ctx, store.LastSetupChangeOfParams{Kind: r.Kind, Name: r.Name})
	if err != nil {
		return fmt.Errorf("reading the last change of %s %s: %w", r.Kind, r.Name, err)
	}

	if last.ID != r.ID {
		return fmt.Errorf("%w: %s %s %s", ErrConflict, r.Kind, r.Name, undoStale)
	}

	if r.Kind == changeBot {
		return botUndoProblem(ctx, q, r)
	}

	return profileUndoProblem(ctx, q, r)
}

func botUndoProblem(ctx context.Context, q *store.Queries, r store.SetupChange) error {
	row, err := q.GetBot(ctx, r.Name)

	switch {
	case errors.Is(err, sql.ErrNoRows) && r.Action == actionRemoved:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: bot %s was removed since", ErrConflict, r.Name)
	case err != nil:
		return notFound(err, "bot", r.Name)
	case r.Action == actionRemoved:
		return fmt.Errorf("%w: a bot named %s was made again since", ErrConflict, r.Name)
	case botRevision(botFromRow(row)) != r.After:
		return fmt.Errorf("%w: bot %s %s", ErrConflict, r.Name, undoStale)
	}

	// Used: it answered in a chat since, other than the one the change was made in, where the Bot coordinator
	// goes on in the same turn (OpenMausBot: a created bot whose thread a person wrote in).
	used, err := q.CountRepliesOfBotSince(ctx, store.CountRepliesOfBotSinceParams{
		Bot: r.Name, Since: r.CreatedAt, ChatID: r.ChatID,
	})
	if err != nil {
		return fmt.Errorf("reading the use of bot %s: %w", r.Name, err)
	}

	if used > 0 {
		return fmt.Errorf("%w: bot %s %s", ErrConflict, r.Name, undoStale)
	}

	return nil
}

func profileUndoProblem(ctx context.Context, q *store.Queries, r store.SetupChange) error {
	row, err := q.GetProfile(ctx, r.Name)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: profile %s was removed since", ErrConflict, r.Name)
	case err != nil:
		return notFound(err, "profile", r.Name)
	case row.CurrentVersionID != r.After:
		return fmt.Errorf("%w: profile %s %s", ErrConflict, r.Name, undoStale)
	}

	// Used: a Task was given to it since, or a worker ran the version the change made, also for a Task given
	// before the change or as a backup.
	tasks, err := q.CountTasksOfProfileSince(ctx, store.CountTasksOfProfileSinceParams{
		Profile: r.Name, Since: r.CreatedAt,
	})
	if err != nil {
		return fmt.Errorf("reading the use of profile %s: %w", r.Name, err)
	}

	ran, err := q.CountDispatchesOfProfileVersion(ctx, nullString(r.After))
	if err != nil {
		return fmt.Errorf("reading the use of profile %s: %w", r.Name, err)
	}

	if tasks > 0 || ran > 0 {
		return fmt.Errorf("%w: profile %s %s", ErrConflict, r.Name, undoStale)
	}

	return nil
}

// UndoSetupChange undoes a change of the Bot coordinator: a Bot or profile it
// made is removed, one it changed is what it was before, a Bot it removed is
// back. A change whose thing was changed or used since is not undone.
func (s *Service) UndoSetupChange(ctx context.Context, id string) (SetupChange, error) {
	err := s.write(ctx, func(q *store.Queries, now int64) error {
		r, err := q.GetSetupChange(ctx, id)
		if err != nil {
			return notFound(err, "setup change", id)
		}

		if err := undoProblem(ctx, q, r); err != nil {
			return err
		}

		if r.Kind == changeBot {
			err = s.undoBot(ctx, q, now, r)
		} else {
			err = s.undoProfile(ctx, q, now, r)
		}

		if err != nil {
			return err
		}

		return q.MarkSetupChangeUndone(ctx, store.MarkSetupChangeUndoneParams{
			ID: id, Now: sql.NullInt64{Int64: now, Valid: true},
		})
	})
	if err != nil {
		return SetupChange{}, fmt.Errorf("undoing setup change %s: %w", id, err)
	}

	return s.GetSetupChange(ctx, id)
}

func (s *Service) undoBot(ctx context.Context, q *store.Queries, now int64, r store.SetupChange) error {
	if r.Action == actionMade {
		row, err := q.GetBot(ctx, r.Name)
		if err != nil {
			return notFound(err, "bot", r.Name)
		}

		if err := botRemovable(ctx, q, row); err != nil {
			return err
		}

		// Its Inbox items not closed become the main Bot's, as in removeBotRow (issue #1124).
		if err := s.inbox.TakeOverTx(ctx, q, now, row.ID, row.Name, DefaultBotID); err != nil {
			return err
		}

		return deleteBotRow(ctx, q, row)
	}

	var before botSettings
	if err := json.Unmarshal([]byte(r.Before.String), &before); err != nil {
		return fmt.Errorf("reading what bot %s was before: %w", r.Name, err)
	}

	b := before.bot(r.Name)

	// What it was may no longer be served or exist: say so rather than put back a Bot that cannot run.
	provider, err := profilestore.CheckModelTx(ctx, q, botRuntime, b.Provider, b.Model, b.Effort)
	if err != nil {
		return err
	}

	b.Provider = provider

	// Its fallbacks too, as a save checks them (checkBotFallbacks): one whose provider is gone, as OpenCode Zen's
	// went (issue #1707), would be put back and refuse the Bot's next save (review of PR #1712, round 2).
	if err := checkBotFallbacks(ctx, q, &b); err != nil {
		return err
	}

	if err := profilestore.CheckSkillsTx(ctx, q, b.Skills, b.SkillsOff); err != nil {
		return err
	}

	if err := profilestore.CheckTools(b.Preset, b.Tools, b.ToolsOff); err != nil {
		return err
	}

	var had *Bot

	if r.Action != actionRemoved {
		row, err := q.GetBot(ctx, b.ID)
		if err != nil {
			return notFound(err, "bot", b.ID)
		}

		current := botFromRow(row)
		had = &current
	}

	if err := restoreBot(ctx, q, now, b, r.Action == actionRemoved); err != nil {
		return err
	}

	// The undo is a save of the Bot's settings by the owner, kept as a version (issue #1336).
	row, err := q.GetBot(ctx, b.ID)
	if err != nil {
		return notFound(err, "bot", b.ID)
	}

	return s.keepBotVersion(ctx, q, now, "", had, botFromRow(row), botSave{source: BotVersionUndo})
}

func (s *Service) undoProfile(ctx context.Context, q *store.Queries, now int64, r store.SetupChange) error {
	if r.Action == actionMade {
		return profilestore.RemoveTx(ctx, q, r.Name)
	}

	var beforeID string
	if err := json.Unmarshal([]byte(r.Before.String), &beforeID); err != nil {
		return fmt.Errorf("reading what profile %s was before: %w", r.Name, err)
	}

	return s.profiles.RestoreVersionTx(ctx, q, now, r.Name, beforeID)
}
