package clientcli

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Profiles, providers and models (issue #42): every token lists them; only
// the owner applies them and deletes a profile (issue #485).

func profilesList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListProfilesWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing profiles: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing profiles", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, p := range resp.JSON200.Data {
			e.printf("%s\tv%d\t%s\t%s%s%s%s\n  %s\n", p.Name, p.Version, p.Runtime, modelOf(p), fallbacksOf(p),
				skillsOf(p), cannotRun(p), p.Description)
		}
	})
}

// fallbacksOf names a profile's backups for a line of the list.
func fallbacksOf(p openapi.Profile) string {
	if len(p.Fallbacks) == 0 {
		return ""
	}

	return "\tfallbacks: " + strings.Join(p.Fallbacks, ", ")
}

// skillsOf names the skills a profile adds and turns off, and the tools it keeps and turns off, for a line of the
// list.
func skillsOf(p openapi.Profile) string {
	out := ""
	if len(p.Skills) > 0 {
		out += "	skills: " + strings.Join(p.Skills, ", ")
	}

	if len(p.SkillsOff) > 0 {
		out += "	skills off: " + strings.Join(p.SkillsOff, ", ")
	}

	out += "	tool preset: " + string(p.Preset)
	if len(p.Tools) > 0 {
		out += "	tools added: " + strings.Join(p.Tools, ", ")
	}

	if len(p.ToolsOff) > 0 {
		out += "	tools off: " + strings.Join(p.ToolsOff, ", ")
	}

	return out
}

// cannotRun is why no worker can start under a profile now, for a line of
// the list; empty when one can, or when the API does not say.
func cannotRun(p openapi.Profile) string {
	if p.Available == nil || *p.Available || p.UnavailableReason == nil {
		return ""
	}

	out := "\tcannot run now: " + string(*p.UnavailableReason)
	if p.AvailableAt != nil {
		out += " until " + p.AvailableAt.UTC().Format(time.RFC3339)
	}

	return out
}

func modelOf(p openapi.Profile) string {
	m := val(p.Model)
	if m == "" {
		m = "(runtime default)"
	}

	if val(p.Provider) != "" {
		m = val(p.Provider) + "/" + m
	}

	if val(p.Effort) != "" {
		m += " " + val(p.Effort)
	}

	return m
}

func profilesShow(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.GetProfileWithResponse(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("reading profile %s: %w", fs.Arg(0), err)
	}

	if resp.JSON200 == nil {
		return apiError("reading profile "+fs.Arg(0), resp.StatusCode(), resp.JSONDefault)
	}

	p := resp.JSON200

	return e.print(fs, p, func() { e.printf("# %s v%d (%s)\n%s", p.Name, p.Version, p.VersionId, p.Source) })
}

func profilesVersions(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListProfileVersionsWithResponse(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("listing the versions of %s: %w", fs.Arg(0), err)
	}

	if resp.JSON200 == nil {
		return apiError("listing the versions of "+fs.Arg(0), resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, p := range resp.JSON200.Data {
			e.printf("v%d\t%s\t%s\t%s\n", p.Version, p.VersionId, p.CreatedAt.Local().Format("2006-01-02 15:04"),
				modelOf(p))
		}
	})
}

// nameIn reads the name a YAML document gives itself, for the request path.
func nameIn(source string) (string, error) {
	var doc struct {
		Name string `yaml:"name"`
	}

	if err := yaml.Unmarshal([]byte(source), &doc); err != nil || doc.Name == "" {
		return "", fmt.Errorf("%w: the file is not YAML with a name", ErrUsage)
	}

	return doc.Name, nil
}

func profilesApply(ctx context.Context, e *env, fs *flag.FlagSet) error {
	source, err := e.read(fs.Arg(0))
	if err != nil {
		return err
	}

	name, err := nameIn(source)
	if err != nil {
		return err
	}

	resp, err := e.api.ApplyProfileWithResponse(ctx, name, openapi.Source{Source: source})
	if err != nil {
		return fmt.Errorf("applying profile %s: %w", name, err)
	}

	p, verb := resp.JSON201, "new version"
	if p == nil {
		p, verb = resp.JSON200, "unchanged, still"
	}

	if p == nil {
		return apiError("applying profile "+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, p, func() { e.printf("profile %s: %s v%d (%s)\n", p.Name, verb, p.Version, p.VersionId) })
}

func profilesRouting(ctx context.Context, e *env, fs *flag.FlagSet) error {
	if boolean(fs, "chains") {
		resp, err := e.api.GetRoleRoutingChainsWithResponse(ctx)
		if err != nil {
			return err
		}
		if resp.JSON200 == nil {
			return apiError("reading role routing chains", resp.StatusCode(), resp.JSONDefault)
		}
		return e.print(fs, resp.JSON200, func() {
			for _, role := range resp.JSON200.Roles {
				for _, chain := range role.Chains {
					for i, entry := range chain.Entries {
						name := entry.Model
						if entry.DisplayName != nil {
							name = *entry.DisplayName
						}
						effort := val(entry.Effort)
						if effort == "" {
							effort = "-"
						}
						e.printf("%s/%s\t#%d\t%s\t%s/%s\t%s\t%s\n", role.Role, chain.Kind, i+1,
							entry.Runtime, entry.Provider, name, effort, entry.State)
					}
				}
			}
		})
	}
	resp, err := e.api.GetRoleRoutingWithResponse(ctx)
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError("reading role routing", resp.StatusCode(), resp.JSONDefault)
	}
	return e.print(fs, resp.JSON200, func() { e.printf("%s", resp.JSON200.Source) })
}

func profilesRoutingApply(ctx context.Context, e *env, fs *flag.FlagSet) error {
	source, err := e.read(fs.Arg(0))
	if err != nil {
		return err
	}
	resp, err := e.api.PutRoleRoutingWithResponse(ctx, openapi.Source{Source: source})
	if err != nil {
		return err
	}
	if resp.StatusCode() != 204 {
		return apiError("applying role routing", resp.StatusCode(), resp.JSONDefault)
	}
	e.printf("Role routing updated.\n")
	return nil
}

func profilesMetrics(ctx context.Context, e *env, fs *flag.FlagSet) error {
	var params openapi.GetRoleMetricsParams
	if since := str(fs, "since"); since != "" {
		start, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return fmt.Errorf("%w: --since must be RFC3339: %w", ErrUsage, err)
		}
		params.Since = &start
	}
	resp, err := e.api.GetRoleMetricsWithResponse(ctx, &params)
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError("reading role metrics", resp.StatusCode(), resp.JSONDefault)
	}
	return e.print(fs, resp.JSON200, func() {
		for _, row := range *resp.JSON200 {
			entry := "legacy"
			if row.ChainEntry != nil {
				entry = fmt.Sprint(*row.ChainEntry)
			}
			e.printf("%s/%s #%s %s %s: %d succeeded, %d failed, %d settled; %d microUSD (%d unpriced)\n",
				row.Role, row.Kind, entry, row.Runtime, row.Model, row.Succeeded, row.Failed, row.Attempts,
				row.CostMicros, row.Unpriced)
		}
	})
}

func profilesRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	resp, err := e.api.DeleteProfileWithResponse(ctx, name)
	if err != nil {
		return fmt.Errorf("deleting profile %s: %w", name, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("deleting profile "+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]bool{"deleted": true}, func() { e.printf("profile %s is deleted\n", name) })
}

func providersRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	resp, err := e.api.DeleteProviderWithResponse(ctx, name)
	if err != nil {
		return fmt.Errorf("removing provider %s: %w", name, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("removing provider "+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]bool{"removed": true}, func() { e.printf("provider %s removed\n", name) })
}

func providersList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListProvidersWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing providers: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing providers", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, p := range resp.JSON200.Data {
			e.printf("%s\t%s\t%s\t%v\n", p.Name, p.Kind, val(p.BaseUrl), p.Models)
		}
	})
}

func providersApply(ctx context.Context, e *env, fs *flag.FlagSet) error {
	source, err := e.read(fs.Arg(0))
	if err != nil {
		return err
	}

	name, err := nameIn(source)
	if err != nil {
		return err
	}

	resp, err := e.api.ApplyProviderWithResponse(ctx, name, openapi.Source{Source: source})
	if err != nil {
		return fmt.Errorf("applying provider %s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("applying provider "+name, resp.StatusCode(), resp.JSONDefault)
	}

	p := resp.JSON200

	return e.print(fs, p, func() { e.printf("provider %s (%s): %v\n", p.Name, p.Kind, p.Models) })
}

func modelsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListModelsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing models: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing models", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, m := range resp.JSON200.Data {
			e.printf("%s\t%s\t%s\n", m.Name, m.Provider, m.Kind)
		}
	})
}

func profilesCommands() []command {
	return []command{
		{
			name: "roles routing", aliases: []string{"profiles routing"},
			summary: "show the effective role and Task-kind mapping as YAML (or --chains with live provider states)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("chains", false, "show parsed chains with each entry's live provider state")
				jsonFlag(fs)
			},
			run: profilesRouting,
		},
		{
			name: "roles routing-apply", aliases: []string{"profiles routing-apply"}, args: "<file>", min: 1, max: 1,
			summary: "validate and replace the role routing YAML (owner)", run: profilesRoutingApply,
		},
		{
			name: "roles metrics", aliases: []string{"profiles metrics"},
			summary: "settled attempts and cost by role, kind and chain entry (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("since", "", "start of the period in RFC3339 (default: 14 days ago)")
				jsonFlag(fs)
			},
			run: profilesMetrics,
		},
		{
			name: "profiles list", summary: "the profiles Tasks can name, at their current versions",
			flags: jsonFlag, run: profilesList,
		},
		{
			name: "profiles show", args: "<profile>", min: 1, max: 1, summary: "a profile's current version and source",
			flags: jsonFlag, run: profilesShow,
		},
		{
			name: "profiles versions", args: "<profile>", min: 1, max: 1, summary: "a profile's versions, newest first",
			flags: jsonFlag, run: profilesVersions,
		},
		{
			name: "profiles apply", args: "<file>", min: 1, max: 1,
			summary: "store a profile's YAML (owner, or the bot coordinator); a changed source makes a new version",
			flags:   jsonFlag, run: profilesApply,
		},
		{
			name: "profiles rm", args: "<profile>", min: 1, max: 1,
			summary: "delete a profile no unfinished task or bot's workers list names; one used before is " +
				"hidden and kept for its runs, and applying it again brings it back (owner)",
			flags: jsonFlag, run: profilesRemove,
		},
		{
			name: "providers list", summary: "the sources of models, with the models each offers",
			flags: jsonFlag, run: providersList,
		},
		{
			name: "providers apply", args: "<file>", min: 1, max: 1,
			summary: "store a provider's YAML and its models (owner)", flags: jsonFlag, run: providersApply,
		},
		{
			name: "providers rm", args: "<name>", min: 1, max: 1,
			summary: "remove a provider and its models, when nothing names it (owner)", flags: jsonFlag, run: providersRemove,
		},
		{
			name: "models list", summary: "every model, with its provider", flags: jsonFlag, run: modelsList,
		},
	}
}
