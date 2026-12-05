package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Profiles, their versions, the role routing and the providers and models they
// name are profilestore's, reached through Profiles() (issue #1241). What stays
// here is what spans the scheduler and the setup changes: a profile the main
// Bot changes from its chat with what undoes it, whether a worker can start
// under a profile now, and what a Task's Dispatch runs with.

// Profiles returns the store of the profiles, their versions, the role
// routing and the providers and models they name, over the same connection,
// clock and ids, waking the same event readers. A profile changed from the
// main Bot's chat, which records a setup change too, stays here
// (ApplyProfileFromChat, RestoreProfileVersion).
func (s *Service) Profiles() *profilestore.Store { return s.profiles }

// RestoreProfileVersion applies one of a profile's versions again, as the profile page restores it: its own source,
// with its tool policy as stored. With a chat, the new version is the Bot coordinator's from that chat, as
// applyProfile's.
func (s *Service) RestoreProfileVersion(ctx context.Context, chat, name, versionID string,
) (profilestore.Profile, bool, error) {
	if name == "planner" {
		return profilestore.Profile{}, false, fmt.Errorf(
			"%w: profile planner was renamed to architect; use architect instead", ErrNotFound)
	}

	row, err := s.read().GetProfileVersion(ctx, versionID)
	if err != nil || row.Profile != name {
		return profilestore.Profile{}, false, fmt.Errorf("%w: version %s of profile %s", ErrNotFound, versionID,
			name)
	}

	// The version as the page shows it: its tool policy as migration 00123 re-expressed it, never the old allowlist
	// its YAML still writes, which would now widen it (EditableSource; review of PR #1000).
	source := profilestore.EditableSource(row)

	return s.applyProfile(ctx, chat, name, source)
}

// applyProfile is profilestore's ApplyProfile; with a chat, a new version is
// the Bot coordinator's from that chat and is recorded with what undoes it
// (setupchanges.go).
func (s *Service) applyProfile(ctx context.Context, chat, name, source string) (profilestore.Profile, bool, error) {
	d, err := profilestore.ParseProfile(name, source)
	if err != nil {
		return profilestore.Profile{}, false, err
	}

	var (
		out     profilestore.Profile
		created bool
	)

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := changeFromChat(ctx, q, chat); err != nil {
			return err
		}

		var (
			before string
			err    error
		)

		out, created, before, err = s.profiles.ApplyTx(ctx, q, now, d)

		switch {
		case err != nil, !created, chat == "":
			return err
		case before == "":
			return s.recordChange(ctx, q, now, chat, changeProfile, out.Name, actionMade, nil, out.VersionID)
		default:
			return s.recordChange(ctx, q, now, chat, changeProfile, out.Name, actionChanged, before, out.VersionID)
		}
	})
	if err != nil {
		return profilestore.Profile{}, false, fmt.Errorf("applying a profile: %w", err)
	}

	return out, created, nil
}

// profilePlacement says of each profile whether a worker can start under it
// now, from the scheduler's own view of the nodes and accounts (Omnigent's
// agent list carries available_on_host and unavailable_reason the same way).
type profilePlacement struct{ s *Service }

func (p profilePlacement) SetAvailability(ctx context.Context, profiles []profilestore.Profile) error {
	q := p.s.read()

	pl, err := loadPlacement(ctx, q, p.s.clock.Now().UnixMilli())
	if err != nil {
		return err
	}

	for i, pr := range profiles {
		if pr.Runtime == "" {
			continue
		}
		gateway, accounts := false, ""

		if pr.Provider != "" {
			row, err := q.GetProvider(ctx, pr.Provider)
			if err != nil {
				return notFound(err, "provider", pr.Provider)
			}

			accounts, _ = profilestore.SubscriptionRuntime(row.Kind)
			_, signsIn := profilestore.SignsInWith(pr.Runtime)
			gateway = profilestore.ThroughGateway(row.Kind) && !signsIn
		}

		a := pl.availability(pr.Runtime, gateway, accounts)
		profiles[i].Availability = &a
	}

	return nil
}

// PiModel is a chat's model as pi names it: the gateway's name under PiProvider when the gateway serves it, as it
// was otherwise. A model without its provider is refused with the form to write it in, never passed on bare.
func (s *Service) PiModel(ctx context.Context, m ChatModel) (ChatModel, error) {
	if m.Model == "" {
		return m, nil
	}

	if m.Provider == "" {
		return ChatModel{}, profilestore.BareModel(botRuntime, m.Model, nil)
	}

	row, err := s.read().GetProvider(ctx, m.Provider)
	if err != nil {
		return ChatModel{}, notFound(err, "provider", m.Provider)
	}

	if profilestore.ThroughGateway(row.Kind) {
		m.Model, m.Provider = profilestore.GatewayModelName(row.Kind, m.Provider, m.Model), profilestore.PiProvider
	}

	return m, nil
}

// checkTaskProfile checks a new Task's profile and its overrides together.
func checkTaskProfile(ctx context.Context, q *store.Queries, nt NewTask, vendor string) error {
	if nt.Profile == "planner" {
		return fmt.Errorf("task %q: %w: profile planner was renamed to architect; use architect instead",
			nt.Ref, ErrNotFound)
	}

	v, err := q.CurrentProfileVersion(ctx, nt.Profile)
	if err != nil {
		return fmt.Errorf("task %q: %w", nt.Ref, profilestore.MissingProfileTx(ctx, q, err, nt.Profile))
	}
	if v.Runtime == profilestore.RoleRuntime || vendor != "" {
		if nt.Profile == "reviewer" && nt.ReviewOf == "" {
			return fmt.Errorf("%w: reviewer Task %q needs review_of", ErrInvalid, nt.Ref)
		}
		if nt.Effort != "" && !slices.Contains(profilestore.Efforts, nt.Effort) {
			return fmt.Errorf("%w: unknown effort %q", ErrInvalid, nt.Effort)
		}
		if nt.Runtime != "" || nt.Model != "" {
			task := store.Task{Profile: nt.Profile, Kind: nt.Kind, AuthorVendor: vendor,
				Runtime: nullString(nt.Runtime), Model: nullString(nt.Model), Effort: nullString(nt.Effort)}
			chain, err := chosenRoleChain(ctx, q, task)
			if err != nil {
				return err
			}
			if len(chain) == 0 {
				return fmt.Errorf("%w: requested runtime %s is not in the Task's role chain", ErrInvalid, nt.Runtime)
			}
		}
		return nil
	}

	if nt.Runtime == "" && nt.Model == "" && nt.Effort == "" {
		return nil
	}

	runtime := or(nt.Runtime, v.Runtime)

	provider, model := v.Provider.String, nt.Model
	if nt.Model != "" || nt.Runtime != "" {
		var err error
		// A Task's model names its own provider (#1002).
		if provider, model, err = profilestore.ModelRef(nt.Model); err != nil {
			return fmt.Errorf("task %q: %w", nt.Ref, err)
		}
	}

	if _, err := profilestore.CheckModelTx(ctx, q, runtime, provider, model, nt.Effort); err != nil {
		return fmt.Errorf("task %q: %w", nt.Ref, err)
	}

	return nil
}

// resolved is what a Dispatch runs with: the Task's own values over its
// profile's current version.
type resolved struct {
	runtime, model, effort string
	// profile and versionID are the profile version the values come from.
	profile, versionID string
	// gateway says the model gateway serves the model, so no account on a
	// node is needed.
	gateway bool
	// accounts is the runtime of the control plane's accounts the gateway serves the model under, for a
	// subscription's: without an active one, nothing can serve it.
	accounts string
	// fallbackFor is the Task's own profile when these are a backup's values,
	// and fallbackUntil when that profile's accounts are free again.
	fallbackFor   string
	fallbackUntil int64
	// handoff says the backup takes over work another worker began.
	handoff bool
	// role and kind are the Task's, for the chain entries that failed lately (issue #1997); handoffFrom and
	// handoffReason say from which entry the Task moved and why, when it moved because its Dispatch failed.
	role, kind, handoffFrom, handoffReason string
	// req is what a worker of the profile version asks of a node (issue #731).
	req request
	// chain is the chain the Dispatch records it ran with, and chainIndex its entry there.
	chain      []profilestore.RoleEntry
	chainIndex int
	// routing is the chain as it is now, which a hand-off walks, and routingAt the entry's place there, -1 when the
	// routing has it no more (issue #1446). stored is the chain of the Task's last Dispatch, nil before its first;
	// fresh says the entry is not in it, moved that the entry is not the one the last Dispatch ran.
	routing      []profilestore.RoleEntry
	routingAt    int
	stored       []profilestore.RoleEntry
	fresh, moved bool
	gatewayUntil int64
	// gatewayObserved is when the rate-limited Dispatch whose reset gatewayUntil is settled (issue #1424).
	gatewayObserved int64
	gatewayRoute    string
	// rateLimitExhausted reports that this chain entry has exhausted its
	// consecutive rate_limited retries (issue #1827) so the scheduler advances
	// to the next entry before retrying this one again.
	rateLimitExhausted bool
}

func resolve(ctx context.Context, q *store.Queries, task store.Task) (resolved, error) {
	v, err := q.CurrentProfileVersion(ctx, task.Profile)
	if err != nil {
		return resolved{}, notFound(err, "profile", task.Profile)
	}

	// A Task that runs down a chain, its role's or its profile's fallbacks, keeps the entry a model answered it on
	// for the rest of its open Conversation, and takes the chain as it is now otherwise (resolveChained, issue #1446). One that ran under a backup profile, before a profile's fallbacks were models
	// (issue #1336), keeps that backup: a later Dispatch continues a session of the backup's CLI, with the backup's
	// model and instructions.
	last, err := q.LastDispatchOfTask(ctx, task.ID)

	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return resolved{}, fmt.Errorf("reading the last dispatch of task %s: %w", task.ID, err)
	case last.RoleChain != "":
		return resolveChained(ctx, q, task, last)
	case v.Runtime == profilestore.RoleRuntime && last.ProfileVersionID.Valid:
		version, err := q.GetProfileVersion(ctx, last.ProfileVersionID.String)
		if err != nil {
			return resolved{}, notFound(err, "profile version", last.ProfileVersionID.String)
		}
		return resolveVersion(ctx, q, task, version)
	case last.FallbackFor.Valid && last.ProfileVersionID.Valid:
		conv, open, err := openConversation(ctx, q, task.ID)
		if err != nil {
			return resolved{}, err
		}

		if open && conv.ID == last.ConversationID {
			b, err := q.GetProfileVersion(ctx, last.ProfileVersionID.String)
			if err != nil {
				return resolved{}, notFound(err, "profile version", last.ProfileVersionID.String)
			}

			r, err := resolveVersion(ctx, q, task, b)
			r.fallbackFor, r.fallbackUntil = last.FallbackFor.String, last.FallbackUntil.Int64

			return r, err
		}
	}
	return resolveNew(ctx, q, task, v)
}

// resolveNew is what a Task runs with that takes its profile's current version v as a new Task does: its role's
// chain from the first entry, its profile's fallbacks from its own model, or the version's values.
func resolveNew(ctx context.Context, q *store.Queries, task store.Task, v store.ProfileVersion) (resolved, error) {
	if roleRouted(v, task) {
		chain, err := chosenRoleChain(ctx, q, task)
		if err != nil {
			return resolved{}, err
		}
		if len(chain) == 0 {
			return resolved{}, fmt.Errorf("%w: no entry for %s/%s matches the Task", profilestore.ErrRoleEntry,
				task.Profile, task.Kind)
		}
		return resolveRoleEntry(ctx, q, v, task, chain, 0)
	}

	if chain := profileChain(v, task); len(chain) > 0 {
		return resolveRoleEntry(ctx, q, v, task, chain, 0)
	}

	return resolveVersion(ctx, q, task, v)
}

// profileChain is the chain a Task of a profile with fallbacks runs down (issue #1336): its own model first, then
// each fallback, on the profile's runtime, as role routing's chains are run (role_placement.go), and as OpenClaw
// tries an agent's model fallbacks after its primary (src/config/zod-schema.agent-model.ts). A Task that names its
// own runtime or model, a choice that is strict (OpenClaw, t3code), and a profile without fallbacks have none.
func profileChain(v store.ProfileVersion, task store.Task) []profilestore.RoleEntry {
	if v.Fallbacks == "" || v.Runtime == profilestore.RoleRuntime || task.Runtime.Valid || task.Model.Valid {
		return nil
	}

	chain := []profilestore.RoleEntry{{Runtime: v.Runtime, Provider: v.Provider.String, Model: v.Model.String}}
	for _, ref := range splitNames(v.Fallbacks) {
		provider, model, _ := strings.Cut(ref, "/")
		chain = append(chain, profilestore.RoleEntry{Runtime: v.Runtime, Provider: provider, Model: model})
	}

	return chain
}

// resolveVersion is the Task's own values over one profile version.
func resolveVersion(ctx context.Context, q *store.Queries, task store.Task, v store.ProfileVersion,
) (resolved, error) {
	model, provider := v.Model.String, v.Provider.String
	if task.Runtime.String != "" && task.Runtime.String != v.Runtime {
		model, provider = "", "" // the profile's model and provider belong to its runtime
	}

	runtime := or(task.Runtime.String, v.Runtime)

	// A Task's own model names its own provider, "<provider>/<model>" (issue #1002), as checkTaskProfile checked it.
	if task.Model.String != "" {
		var err error
		if provider, model, err = profilestore.ModelRef(task.Model.String); err != nil {
			return resolved{}, err
		}

		if _, err := profilestore.CheckModelTx(ctx, q, runtime, provider, model, ""); err != nil {
			return resolved{}, err
		}
	}

	gateway, accounts := false, ""

	if provider != "" {
		row, err := q.GetProvider(ctx, provider)
		if err != nil {
			return resolved{}, notFound(err, "provider", provider)
		}

		accounts, _ = profilestore.SubscriptionRuntime(row.Kind)
		gateway = profilestore.ThroughGateway(row.Kind)

		// An agy worker signs in with the subscription's account from its node (issue #1956): no gateway serves its
		// model, which it names as the vendor does.
		if _, signsIn := profilestore.SignsInWith(runtime); signsIn {
			gateway = false
		} else if model != "" {
			model = profilestore.GatewayModelName(row.Kind, provider, model)
		}
	}
	var route string
	if gateway {
		var err error
		route, err = gatewayRoute(ctx, q, runtime, model)
		if err != nil {
			return resolved{}, err
		}
	}

	return resolved{
		runtime: runtime, model: model,
		effort: or(task.Effort.String, v.Effort.String), profile: v.Profile, versionID: v.ID, gateway: gateway,
		accounts: accounts, req: requestOf(v), gatewayRoute: route,
	}, nil
}
