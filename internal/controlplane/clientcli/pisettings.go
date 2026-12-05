package clientcli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The settings every Bot's pi starts with (issue #395, part 1 of #366;
// docs/research/2026-11-14-pi-defaults.md). What is not named keeps pi's
// default, which matches most references: 20,000 recent tokens kept, the
// thinking level, the tool output limits and the retries. The compaction
// reserve is orchestration.CompactReserve, which the context meter shows too.

// piDefaultTools are pi's read-only search tools, built in and off, turned on
// beside read, bash, edit and write, as omp, opencode, OpenClaw and Hermes
// give them by default.
var piDefaultTools = []string{"+grep", "+find", "+ls"}

// piDefaultModel is the model of a Bot that names none (owner, 2026-11-15): Claude Opus 5.5 under the Claude
// subscription, given to pi as its default (pi docs/settings.md, defaultProvider and defaultModel). Where the
// gateway does not serve it, pi takes the first model it is given (model-resolver.ts findInitialModel).
const piDefaultModel = "claude-subscription/claude-opus-5-5"

// piSettingsFile is the part of pi's settings.json written here (pi
// docs/settings.md).
type piSettingsFile struct {
	DefaultProvider string            `json:"defaultProvider,omitempty"`
	DefaultModel    string            `json:"defaultModel,omitempty"`
	DefaultTools    []string          `json:"defaultTools"`
	Compaction      piCompactionGroup `json:"compaction"`
}

type piCompactionGroup struct {
	// ModelOverrides is keyed "<provider>/<model>"; pi reads the one of the
	// model in use at each check, so a model changed during a chat needs
	// nothing more (settings-manager.ts getCompactionTokenSetting).
	ModelOverrides map[string]piCompactionOverride `json:"modelOverrides,omitempty"`
}

type piCompactionOverride struct {
	ReserveTokens int64 `json:"reserveTokens"`
}

// piSettings prints the settings.json a chat's pi starts with, from the
// models.json the launcher wrote for it just before (pi-models): each model
// with a window gets a reserve that scales with it; a model without one
// keeps pi's.
func piSettings(_ context.Context, e *env, fs *flag.FlagSet) error {
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return fmt.Errorf("reading pi's models: %w", err)
	}

	var models piModelsFile
	if err := json.Unmarshal(data, &models); err != nil {
		return fmt.Errorf("reading pi's models: %w", err)
	}

	out, err := json.MarshalIndent(piSettingsOf(models), "", "  ")
	if err != nil {
		return fmt.Errorf("encoding pi's settings: %w", err)
	}

	e.printf("%s\n", out)

	return nil
}

func piSettingsOf(models piModelsFile) piSettingsFile {
	settings := piSettingsFile{DefaultTools: piDefaultTools}

	for provider, p := range models.Providers {
		for _, m := range p.Models {
			if provider == piProviderID && m.ID == piDefaultModel {
				settings.DefaultProvider, settings.DefaultModel = provider, m.ID
			}

			if m.ContextWindow <= 0 {
				continue
			}

			if settings.Compaction.ModelOverrides == nil {
				settings.Compaction.ModelOverrides = map[string]piCompactionOverride{}
			}

			settings.Compaction.ModelOverrides[provider+"/"+m.ID] = piCompactionOverride{
				ReserveTokens: orchestration.CompactReserve(m.ContextWindow),
			}
		}
	}

	return settings
}

func piSettingsCommands() []command {
	return []command{
		{
			name: "pi-settings", args: "<models.json>", min: 1, max: 1, offline: true,
			summary: "pi's settings.json for the models of a models.json: compaction scaled to each window, grep, " +
				"find and ls on; the launcher writes it",
			run: piSettings,
		},
	}
}
