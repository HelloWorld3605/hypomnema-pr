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

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/routerbench"
)

const routerBenchUsage = "gateway router-bench [--n N] [--cheap m1,m2] [--judge M] [--decision-model M] " +
	"[--seed S] [--dry-run] [--json] [--gateway-url URL] [--gateway-key KEY] [--max-consecutive-errors N]"

// gatewayRouterBench runs the offline System One chat routing replay benchmark (issue #2008) on the control plane.
// It reads recent Bot chat user turns and recorded replies directly from SQLite (as the other owner gateway commands
// in gateway_cmd.go do) and sends model calls only to the control plane's own gateway.
func (o *owner) gatewayRouterBench(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gateway router-bench", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	n := fs.Int("n", routerbench.DefaultN, "number of recent Bot chat user turns to sample (1..1000)")
	cheap := fs.String("cheap", strings.Join(routerbench.DefaultCheapModels, ","),
		"comma-separated cheap target models in fallback order")
	judge := fs.String("judge", routerbench.DefaultJudgeModel, "cross-vendor judge model")
	decisionModel := fs.String("decision-model", "",
		"optional System One decision model (empty uses Settings -> Decisions order)")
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

	rep, err := routerbench.Run(ctx, routerbench.Config{
		Turns: func(qctx context.Context, limit int) ([]routerbench.Turn, error) {
			rows, qerr := o.svc.RecentBotChatTurns(qctx, limit)
			if qerr != nil {
				return nil, qerr
			}

			out := make([]routerbench.Turn, 0, len(rows))
			for _, r := range rows {
				out = append(out, routerbench.Turn{
					ChatID:    r.ChatID,
					UserSeq:   r.UserSeq,
					ReplySeq:  r.ReplySeq,
					UserText:  r.UserText,
					ReplyText: r.ReplyText,
					Model:     r.Model,
					CreatedAt: r.CreatedAt,
				})
			}

			return out, nil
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
