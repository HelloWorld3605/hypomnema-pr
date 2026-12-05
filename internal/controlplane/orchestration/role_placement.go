package orchestration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

func (p *placement) roleCoolingUntil(r resolved) int64 {
	until := p.accountsCoolingUntil(r)
	if failed := p.failedEntryUntil(r); failed != 0 {
		return max(until, failed)
	}
	return until
}

func (p *placement) accountsCoolingUntil(r resolved) int64 {
	if r.gateway {
		return p.gatewayCoolingUntil(r)
	}
	accounts, _ := accountsOf(r.runtime)
	var earliest int64
	for _, account := range p.accounts {
		if !workerAccount(r.runtime, account) {
			continue
		}
		until := p.cooling[[2]string{accounts, account.ID}]
		if until == 0 {
			return 0
		}
		if earliest == 0 || until < earliest {
			earliest = until
		}
	}
	return earliest
}

// full reports whether a worker of the runtime, one that signs in itself, finds no account only because each one it
// may run under that does not cool already runs agyWorkersPerAccount workers (issue #2067): it is busy, which ends
// when one of those workers ends, at no time known. Being full is not a cooldown: nothing of it is recorded, as
// 9router-go marks its own refusal of a full Antigravity queue Local
// (internal/handlers/chat/antigravity_connlimit.go:108-112) and does not lock the account for it
// (internal/handlers/chat/fallback.go:441-449).
func (p *placement) full(runtime string) bool {
	accounts, kept := accountsOf(runtime)
	if !kept {
		return false
	}
	busy := false
	for _, a := range p.accounts {
		if !workerAccount(runtime, a) {
			continue
		}
		if _, ok := p.cooling[[2]string{accounts, a.ID}]; ok {
			continue
		}
		if p.held[a.ID] < agyWorkersPerAccount {
			return false
		}
		busy = true
	}
	return busy
}

// fullTooLong reports whether a Task has waited EntryFullWait since it began to wait (waitingSince) on an entry that is
// full: it then goes down its chain as a rate-limited entry does (issue #2067).
func (p *placement) fullTooLong(task store.Task, r resolved) bool {
	return !r.gateway && p.full(r.runtime) && p.now-waitingSince(task) >= EntryFullWait.Milliseconds()
}

// fullReason is why a Task waits on an entry that is full, true of each account it names: "<entry>: 3 of 3 busy on
// each account", or "<entry>: 3 of 3 busy on 1 account, 1 cooling" when some cool, named as the chain's other lines
// name their entries (entryName), or by its model off a chain (issue #2067).
func (p *placement) fullReason(r resolved) string {
	name := r.model
	if r.chainIndex < len(r.chain) {
		name = entryName(r.chain[r.chainIndex])
	}
	kind, _ := accountsOf(r.runtime)
	busy, cooling := 0, 0
	for _, a := range p.accounts {
		if !workerAccount(r.runtime, a) {
			continue
		}
		if _, ok := p.cooling[[2]string{kind, a.ID}]; ok {
			cooling++
		} else {
			busy++
		}
	}
	slots := fmt.Sprintf("%s: %d of %d busy on ", name, agyWorkersPerAccount, agyWorkersPerAccount)
	if cooling == 0 {
		return slots + "each account"
	}
	return fmt.Sprintf("%s%s, %d cooling", slots, plural(busy, "account"), cooling)
}

// plural is n and the noun, with an s unless n is 1.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// asksAlone reports whether a Task moved to an entry its chain did not have must wait for the Task that asks the
// entry's model first (issue #1446): while a gateway Dispatch of the model has no answer, the others wait, as a stale
// wait lets one Task ask at a time (#1424, gatewayCoolingUntil, litellm's half-open breaker). The first answer, or the
// gateway's 429 that writes a wait for the model, ends it.
func (p *placement) asksAlone(r resolved) bool {
	return r.fresh && r.gateway && !p.mayAsk(r.model, 0)
}

func placeRoleBackup(ctx context.Context, q *store.Queries, p *placement, task store.Task, current resolved, host where,
	recentExpiries map[string]bool, reason string, tried *[]string,
) (*DispatchSpec, resolved, string, error) {
	if task.Runtime.Valid || task.Model.Valid || current.routingAt+1 >= len(current.routing) {
		return nil, current, reason, nil
	}
	conv, open, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return nil, current, reason, err
	}
	started := conv.ID != ""
	until := p.roleCoolingUntil(current)
	if until == 0 && task.NotBefore.Int64 > p.now {
		until = task.NotBefore.Int64 // a rate limit's not_before holds it on its entry (issue #1446)
	}
	// An entry that is only full waits EntryFullWait for a slot, then is left as a rate-limited one is (issue #2067).
	// A Task resuming a session bound to its own account waits on that account instead (issue #2092).
	fullTooLong := !boundToOwnAccount(conv, open, current) && p.fullTooLong(task, current)
	if until == 0 && !(open && reason == ReasonNoAccount) && !current.rateLimitExhausted && !fullTooLong {
		return nil, current, reason, nil
	}
	if started {
		if !open {
			return nil, current, reason, nil
		}
		may, err := mayHandOff(ctx, q, task)
		if err != nil || !may {
			return nil, current, reason, err
		}
	}
	version, err := q.GetProfileVersion(ctx, current.versionID)
	if err != nil {
		return nil, current, reason, err
	}
	worked, err := answeredModels(ctx, q, task.ID)
	if err != nil {
		return nil, current, reason, err
	}
	refused, err := refusedVendorsOfTask(ctx, q, task.ID)
	if err != nil {
		return nil, current, reason, err
	}
	// The entries after its own in the routing as it is now (issue #1446), each model that answered the Task left out,
	// as omp moves to each fallback once, and any vendor that already refused this Task skipped (issue #1917).
	for index := current.routingAt + 1; index < len(current.routing); index++ {
		entry := current.routing[index]
		name := entryName(entry)
		if vendor := profilestore.ModelVendor(entry.Runtime, entry.Model); vendor != "" && refused[vendor] {
			*tried = append(*tried, name+": skipped, its vendor refused this Task")
			continue
		}
		backup, err := resolveRoleEntry(ctx, q, version, task, current.routing, index)
		if errors.Is(err, profilestore.ErrRoleEntry) {
			reason = err.Error()
			*tried = append(*tried, err.Error())
			continue
		}
		if err != nil {
			return nil, current, reason, err
		}
		if worked[[2]string{backup.runtime, backup.model}] {
			*tried = append(*tried, name+": skipped, it already answered this Task")
			continue
		}
		if backup.runtime == current.runtime && backup.model == current.model {
			continue
		}
		backup.stored = current.stored
		// The Task moved off a failed entry keeps saying so when the next entry rests and a later one runs.
		backup.handoffFrom, backup.handoffReason = current.handoffFrom, current.handoffReason
		backup.fresh = len(current.stored) > 0 && entryIndex(current.stored, current.routing[index]) < 0
		if rests := p.roleCoolingUntil(backup); rests != 0 {
			*tried = append(*tried, restingLine(name, rests))
			continue
		}
		var spec *DispatchSpec
		if started {
			var wait string
			spec, wait = placeHandoff(p, conv, backup, host.asking(backup))
			if wait != "" {
				*tried = append(*tried, p.unplacedLine(name, backup, wait))
				return nil, current, wait, nil
			}
			if spec == nil {
				reason = "role handoff unavailable: " + backup.runtime + "/" + backup.model
				*tried = append(*tried, p.unplacedLine(name, backup, ""))
				continue
			}
		} else {
			var wait string
			spec, wait = placeNew(p, task, backup, host.asking(backup), recentExpiries)
			if spec == nil {
				reason = wait
				*tried = append(*tried, p.unplacedLine(name, backup, wait))
				continue
			}
		}
		backup.fallbackFor, backup.fallbackUntil, backup.handoff = task.Profile, max(until, task.UpdatedAt), started
		return spec, backup, "", nil
	}
	return nil, current, reason, nil
}

// A Task that waits after its chain was tried says why each entry cannot run now (issue #1424): its first line is the
// one it has always had, the entry it is on, so a reader of that line still works; each other entry follows on a line
// of its own, as placement found it in that pass: resting until when (a gateway model wait or an account cooling),
// skipped because it already answered the Task or is of the author's vendor (the reviewer rule), or no node or account
// fits. Asked for by the owner (owner, 2026-11-29 and 2026-12-03): no reference was found that says why each fallback
// cannot run. Nothing but the text is kept, and which entry is placed does not change.

// entryName names a chain entry as gatewayCoolingReason names a model: <provider>/<model>.
func entryName(entry profilestore.RoleEntry) string {
	switch {
	case entry.Model == "":
		return entry.Runtime
	case entry.Provider == "":
		return entry.Runtime + " " + entry.Model
	default:
		return entry.Provider + "/" + entry.Model
	}
}

func restingLine(name string, until int64) string {
	return fmt.Sprintf("%s: no account free until %s", name, millis(until).Format(time.RFC3339))
}

// withOwnLine is the other entries' lines with, at its place in the chain, one for the Task's own entry when its first
// line is the generic accounts_cooling: when the scheduler tries that entry again, as this pass found it, the later of
// its model's or accounts' rest (roleCoolingUntil, with its last rate-limited Dispatch's reset) and its not_before when
// that still holds it (holds: heldByRateLimit found it held and not stale). A not_before set on an entry the routing
// moved it from is not the new entry's time.
func (p *placement) withOwnLine(task store.Task, r resolved, holds bool, first string, tried []string, at int,
) []string {
	if (first != ReasonAccountsCooling && first != ReasonUsageLimit) || len(r.chain) == 0 || r.chainIndex >= len(r.chain) {
		return tried
	}
	until := p.roleCoolingUntil(r)
	if holds && task.NotBefore.Int64 > p.now {
		until = max(until, task.NotBefore.Int64)
	}
	if until == 0 {
		return tried
	}
	line := fmt.Sprintf("%s: tried again at %s", entryName(r.chain[r.chainIndex]), millis(until).Format(time.RFC3339))
	at = min(at, len(tried))
	return slices.Concat(tried[:at:at], []string{line}, tried[at:])
}

// unplacedLine is an entry that is not resting and still found no place: its model waits for another Task's first
// request to be answered (asksAlone), or no node or account fits, with the scheduler's reason when it has one.
func (p *placement) unplacedLine(name string, r resolved, wait string) string {
	switch {
	case wait == "" && p.asksAlone(r):
		return name + ": waits for the first answer to another Task's request"
	case wait == "":
		return name + ": no node or account fits"
	default:
		return name + ": no node or account fits (" + wait + ")"
	}
}

// authorVendorSkips are the entries of a review's role chain the reviewer rule left out, the author's vendor's, as
// chosenRoleChain leaves them out, and the role's whole chain, by which the lines are put in the chain's order.
func authorVendorSkips(ctx context.Context, q *store.Queries, task store.Task) ([]string, []string, error) {
	if task.Profile != "reviewer" || task.AuthorVendor == "" || task.Model.Valid {
		return nil, nil, nil
	}
	chain, err := profilestore.RoleChainTx(ctx, q, task.Profile, task.Kind)
	if err != nil {
		return nil, nil, err
	}
	var lines, names []string
	for _, entry := range chain {
		names = append(names, entryName(entry))
		if profilestore.ModelVendor(entry.Runtime, entry.Model) == task.AuthorVendor &&
			(!task.Runtime.Valid || entry.Runtime == task.Runtime.String) {
			lines = append(lines, entryName(entry)+": skipped, the same vendor as the author ("+task.AuthorVendor+")")
		}
	}
	return lines, names, nil
}

// chainWait is the waiting reason of a Task whose chain was tried: first, the line shown before, then a line for each
// other entry, each once, in the chain's order.
func chainWait(ctx context.Context, q *store.Queries, task store.Task, first string, tried []string) (string, error) {
	skips, names, err := authorVendorSkips(ctx, q, task)
	if err != nil {
		return "", err
	}
	var rest []string
	for _, line := range append(tried, skips...) {
		if line != first && !slices.Contains(rest, line) {
			rest = append(rest, line)
		}
	}
	at := func(line string) int {
		return slices.IndexFunc(names, func(name string) bool { return strings.Contains(line, name+":") })
	}
	if len(skips) > 0 {
		slices.SortStableFunc(rest, func(a, b string) int { return at(a) - at(b) })
	}
	return strings.Join(append([]string{first}, rest...), "\n"), nil
}
