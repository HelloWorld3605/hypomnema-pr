package controlplane

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/routerbench"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

const routerBenchUsage = "gateway router-bench [--n N] [--cheap m1,m2] [--judge M] [--decision-model M] " +
	"[--history-turns N] [--seed S] [--dry-run] [--json] [--gateway-url URL] [--gateway-key KEY] " +
	"[--max-consecutive-errors N]"

// gatewayRouterBench runs the offline System One chat routing replay benchmark (issues #2008, #2214) on the control
// plane. It reads recent Bot chat user turns, Bot prompts, and bounded chat history directly from SQLite (as the other
// owner gateway commands in gateway_cmd.go do) and sends model calls only to the control plane's own gateway.
func (o *owner) gatewayRouterBench(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gateway router-bench", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	n := fs.Int("n", routerbench.DefaultN, "number of recent Bot chat user turns to sample (1..1000)")
	cheap := fs.String("cheap", strings.Join(routerbench.DefaultCheapModels, ","),
		"comma-separated cheap target models (each measured separately)")
	judge := fs.String("judge", routerbench.DefaultJudgeModel, "cross-vendor judge model")
	decisionModel := fs.String("decision-model", "",
		"optional System One decision model (empty uses Settings -> Decisions order)")
	historyTurns := fs.Int("history-turns", routerbench.DefaultHistoryTurns,
		"maximum earlier owner/coordinator messages replayed before each turn (0 disables history)")
	seed := fs.Int64("seed", 1, "deterministic seed for calibration/held-out split and judge A/B order")
	dryRun := fs.Bool("dry-run", false, "count turns and estimate gateway requests without calling any model")
	asJSON := fs.Bool("json", false, "output machine-readable JSON")
	gatewayURL := fs.String("gateway-url", localGatewayURL(o.httpAddr), "base URL of the control plane model gateway")
	gatewayKey := fs.String("gateway-key", os.Getenv("HYPOMNEMA_GATEWAY_KEY"),
		"gateway key (optional; an ephemeral key is minted and revoked on exit when empty)")
	maxConsecErr := fs.Int("max-consecutive-errors", routerbench.DefaultMaxConsecutiveErrors,
		"stop early after this many consecutive gateway errors")

	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return fmt.Errorf("%w: %s", ErrUsage, routerBenchUsage)
	}

	if *n < 1 || *n > routerbench.MaxN {
		return fmt.Errorf("%w: --n must be between 1 and %d", ErrUsage, routerbench.MaxN)
	}

	if *historyTurns < 0 {
		return fmt.Errorf("%w: --history-turns must be >= 0", ErrUsage)
	}

	cheapModels := parseCSVModels(*cheap)
	if len(cheapModels) == 0 {
		return fmt.Errorf("%w: --cheap must name at least one model", ErrUsage)
	}

	judgeModel := strings.TrimSpace(*judge)
	if judgeModel == "" {
		judgeModel = routerbench.DefaultJudgeModel
	}

	decisionModelVal := strings.TrimSpace(*decisionModel)

	key := strings.TrimSpace(*gatewayKey)
	if !*dryRun && key == "" {
		allowedModels := uniqueModels(cheapModels, judgeModel, decisionModelVal)
		name := fmt.Sprintf("router-bench-%d", time.Now().UnixNano())
		created, secret, err := o.gateway.AddBenchmarkKey(ctx, name,
			allowedModels,
			[]modelgateway.Endpoint{modelgateway.EndpointDecisions},
		)
		if err != nil {
			return fmt.Errorf("minting ephemeral gateway key for router-bench: %w", err)
		}

		defer func() {
			_ = o.gateway.RevokeKey(context.WithoutCancel(ctx), created.ID)
		}()

		key = secret
	}

	cfgHistoryTurns := *historyTurns
	if cfgHistoryTurns == 0 {
		cfgHistoryTurns = -1
	}

	rep, err := routerbench.Run(ctx, routerbench.Config{
		Turns: func(qctx context.Context, limit int) ([]routerbench.Turn, error) {
			return o.loadRouterBenchTurns(qctx, limit, *historyTurns)
		},
		GatewayURL:           strings.TrimSpace(*gatewayURL),
		GatewayKey:           key,
		N:                    *n,
		CheapModels:          cheapModels,
		JudgeModel:           judgeModel,
		DecisionModel:        decisionModelVal,
		Seed:                 *seed,
		DryRun:               *dryRun,
		MaxConsecutiveErrors: *maxConsecErr,
		HistoryTurns:         cfgHistoryTurns,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(o.out)
		enc.SetIndent("", "  ")

		return enc.Encode(rep)
	}

	return routerbench.FormatReport(o.out, rep)
}

func (o *owner) loadRouterBenchTurns(ctx context.Context, limit, historyTurns int) ([]routerbench.Turn, error) {
	rows, err := o.svc.RecentBotChatTurns(ctx, limit, historyTurns)
	if err != nil {
		return nil, err
	}

	agentsMDBytes, err := coordinator.Files.ReadFile("AGENTS.md")
	if err != nil {
		return nil, fmt.Errorf("reading embedded coordinator AGENTS.md: %w", err)
	}

	agentsMD := strings.TrimSpace(string(agentsMDBytes))

	botsList, err := o.svc.ListBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing bots for router-bench prompts: %w", err)
	}

	botsByID := make(map[string]orchestration.Bot, len(botsList))
	for _, b := range botsList {
		botsByID[b.ID] = b
	}

	ownerMem, err := o.svc.Memories().OwnerMemory(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading owner memory for router-bench prompts: %w", err)
	}

	notesCache := make(map[string][]memorystore.Note, len(botsList))
	notesFor := func(botID string) ([]memorystore.Note, error) {
		if cached, ok := notesCache[botID]; ok {
			return cached, nil
		}

		notes, nerr := o.svc.Memories().Notes(ctx, memorystore.BotDir(botID))
		if nerr != nil {
			return nil, fmt.Errorf("listing memory notes for bot %s: %w", botID, nerr)
		}

		notesCache[botID] = notes

		return notes, nil
	}

	promptFor := func(botID string, group bool, asOf time.Time) (string, error) {
		b, ok := botsByID[botID]
		if !ok {
			return agentsMD, nil
		}

		var (
			botMemText, ownerMemText       string
			botMemEntries, ownerMemEntries []string
			memNotes                       []clientcli.BotMemoryNote
		)
		if !group {
			botMemText, botMemEntries = filterDatedEntriesAt(b.MemoryEntries, asOf)
			ownerMemText, ownerMemEntries = filterDatedEntriesAt(ownerMem.Entries, asOf)

			notes, nerr := notesFor(b.ID)
			if nerr != nil {
				return "", nerr
			}

			memNotes = make([]clientcli.BotMemoryNote, 0, len(notes))
			for _, n := range notes {
				if !asOf.IsZero() && !n.UpdatedAt.IsZero() && n.UpdatedAt.After(asOf) {
					continue
				}

				memNotes = append(memNotes, clientcli.BotMemoryNote{
					Path:      n.Path,
					Bytes:     n.Bytes,
					UpdatedAt: n.UpdatedAt,
				})
			}
		}

		botPart := clientcli.FormatBotPrompt(clientcli.BotPromptInput{
			ID:                 b.ID,
			Name:               b.Name,
			Main:               b.ID == orchestration.DefaultBotID,
			Group:              group,
			Instructions:       b.Instructions,
			Memory:             botMemText,
			MemoryEntries:      botMemEntries,
			MemoryLimit:        orchestration.MaxMemory,
			WorkersLimited:     b.Workers.Limited,
			WorkersNames:       b.Workers.Names,
			OwnerMemory:        ownerMemText,
			OwnerMemoryEntries: ownerMemEntries,
			OwnerMemoryLimit:   memorystore.MaxOwnerMemory,
			Notes:              memNotes,
		})

		full := agentsMD
		if botPart = strings.TrimSpace(botPart); botPart != "" {
			if full != "" {
				full += "\n\n"
			}

			full += botPart
		}

		return full, nil
	}

	out := make([]routerbench.Turn, 0, len(rows))
	for _, r := range rows {
		var sysPrompt string
		if !r.UsedTools {
			var perr error
			sysPrompt, perr = promptFor(r.BotID, r.ChannelGroup, r.CreatedAt)
			if perr != nil {
				return nil, perr
			}
		}

		var history []routerbench.HistoryMessage
		if len(r.History) > 0 {
			history = make([]routerbench.HistoryMessage, 0, len(r.History))
			for _, h := range r.History {
				role := "user"
				if h.Role == orchestration.ChatCoordinator {
					role = "assistant"
				}

				history = append(history, routerbench.HistoryMessage{
					Role:    role,
					Content: h.Text,
				})
			}
		}

		out = append(out, routerbench.Turn{
			ChatID:       r.ChatID,
			UserSeq:      r.UserSeq,
			ReplySeq:     r.ReplySeq,
			UserText:     r.UserText,
			ReplyText:    r.ReplyText,
			Model:        r.Model,
			CreatedAt:    r.CreatedAt,
			SystemPrompt: sysPrompt,
			History:      history,
			UsedTools:    r.UsedTools,
		})
	}

	return out, nil
}

// filterDatedEntriesAt returns the memory text and dated prompt lines for entries written at or before asOf
// (or undated legacy entries), matching `hypomnema bots prompt`'s agenttool.MemoryEntry formatting.
func filterDatedEntriesAt(entries []memorystore.Entry, asOf time.Time) (string, []string) {
	keptText := make([]string, 0, len(entries))
	keptDated := make([]string, 0, len(entries))
	for _, e := range entries {
		if !asOf.IsZero() && !e.UpdatedAt.IsZero() && e.UpdatedAt.After(asOf) {
			continue
		}

		keptText = append(keptText, e.Text)
		keptDated = append(keptDated, agenttool.MemoryEntry(e.Text, e.UpdatedAt))
	}

	return strings.Join(keptText, "\n"), keptDated
}

func parseCSVModels(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if m := strings.TrimSpace(part); m != "" {
			out = append(out, m)
		}
	}

	return out
}

func uniqueModels(cheap []string, extra ...string) []string {
	seen := make(map[string]struct{}, len(cheap)+len(extra))
	out := make([]string, 0, len(cheap)+len(extra))

	for _, m := range cheap {
		if m == "" {
			continue
		}

		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			out = append(out, m)
		}
	}

	for _, m := range extra {
		if m == "" {
			continue
		}

		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			out = append(out, m)
		}
	}

	return out
}

func localGatewayURL(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		addr = "127.0.0.1:8080"
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}

	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	return "http://" + net.JoinHostPort(host, port)
}
