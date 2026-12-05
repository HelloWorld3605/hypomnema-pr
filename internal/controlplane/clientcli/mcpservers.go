package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// mcpServers is the id of the Integration of remote MCP servers (mcpServers).
const mcpServers = "mcp"

// Remote MCP servers, an Integration of kind mcp (issue #1772): each is a Connection mcp:<name>, added with its
// address, the headers it is sent with and its timeouts. The headers are read from a file or standard input, one
// "Name: value" a line, as curl's -H @file and `claude mcp add --header` take them: an argument would show the key
// in the shell's history and the process list. No value of a header is ever printed: the answer names them only.

// integrationsMCPAdd adds a server, or changes the one under the name. Without --headers-file a name that exists
// keeps its headers.
func integrationsMCPAdd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name, address := fs.Arg(0), str(fs, "url")
	if address == "" {
		return errors.New("pass --url with the server's https address, such as https://mcp.context7.com/mcp")
	}

	chats, err := chatsChoice(fs)
	if err != nil {
		return err
	}

	body := openapi.NewAccountConnection{Address: &address, Chats: chats}

	switch auth := str(fs, "auth"); auth {
	case "":
	case "none", "headers", "oauth":
		body.Auth = new(openapi.NewAccountConnectionAuth(auth))
	default:
		return errors.New("--auth is none, headers or oauth")
	}

	for flagName, to := range map[string]**int{
		"connect-timeout": &body.ConnectTimeoutSeconds, "call-timeout": &body.CallTimeoutSeconds,
	} {
		seconds, err := timeoutSeconds(fs, flagName)
		if err != nil {
			return err
		}

		*to = seconds
	}

	body.ToolsInclude, body.ToolsExclude = toolList(fs, "include"), toolList(fs, "exclude")

	switch events := str(fs, "events"); events {
	case "":
	case "on", "off":
		body.Events = new(events == "on")
	default:
		return errors.New("--events is on or off")
	}

	if body.Workers, err = workersChoice(fs); err != nil {
		return err
	}

	if file := str(fs, "headers-file"); file != "" {
		raw, err := e.read(file)
		if err != nil {
			return err
		}

		headers, err := parseHeaders(raw)
		if err != nil {
			return err
		}

		body.Headers = &headers
	}

	resp, err := e.api.PutIntegrationConnectionWithResponse(ctx, mcpServers, name, body)
	if err != nil {
		return fmt.Errorf("adding mcp:%s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("adding mcp:"+name, resp.StatusCode(), resp.JSONDefault)
	}

	c := resp.JSON200

	return e.print(fs, c, func() {
		e.printf("mcp:%s at %s %s\n", c.Label, val(c.Address), mcpState(c.Mcp))
		printChats(ctx, e, mcpServers, c.Label, c.Chats)
		printWorkers(e, c)
	})
}

// workersChoice reads --workers, the owner's switch that gives a server to every worker (issue #1772, PR 9): on, off,
// or nil when he made none, and the server keeps its own (a new one starts off).
func workersChoice(fs *flag.FlagSet) (*bool, error) {
	switch workers := str(fs, "workers"); workers {
	case "":
		return nil, nil //nolint:nilnil // No choice is an answer, not a failure.
	case "on", "off":
		return new(workers == "on"), nil
	default:
		return nil, errors.New("--workers is on or off")
	}
}

// printWorkers says whether a server is given to every worker.
func printWorkers(e *env, c *openapi.IntegrationConnection) {
	if c.Mcp == nil {
		return
	}

	if c.Mcp.Workers {
		e.printf("every worker is given mcp:%s, its tools as you set them (`integrations actions mcp:%s`)\n",
			c.Label, c.Label)
	} else {
		e.printf("a worker is given mcp:%s only when its Run names it; give it to every worker with "+
			"`hypomnema integrations mcp set %s --workers on`\n", c.Label, c.Label)
	}
}

// integrationsMCPSet changes the switches of a server already added, keeping its address and headers: whether it is
// given to every worker (--workers) and whether Bots may use it in chats (--chats), as `integrations chats` does.
func integrationsMCPSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	chats, err := chatsChoice(fs)
	if err != nil {
		return err
	}

	workers, err := workersChoice(fs)
	if err != nil {
		return err
	}

	if chats == nil && workers == nil {
		return errors.New("pass --workers on|off, --chats on|off or both")
	}

	resp, err := e.api.PatchIntegrationConnectionWithResponse(ctx, mcpServers, name,
		openapi.ConnectionUse{Chats: chats, Workers: workers})
	if err != nil {
		return fmt.Errorf("changing mcp:%s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("changing mcp:"+name, resp.StatusCode(), resp.JSONDefault)
	}

	c := resp.JSON200

	return e.print(fs, c, func() {
		if chats != nil {
			printChats(ctx, e, mcpServers, c.Label, c.Chats)
		}

		if workers != nil {
			printWorkers(e, c)
		}
	})
}

// integrationsMCPSignIn signs the owner in to a server whose auth is oauth: it prints the authorization server's
// link, which a browser signed in to Hypomnema opens, as Coder's and Onyx's pages open theirs, and waits until the
// browser came back to the control plane. Nothing is opened on this machine.
func integrationsMCPSignIn(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)
	body := openapi.NewSignIn{Label: name}

	if id := str(fs, "client-id"); id != "" {
		body.ClientId = &id
	}

	if file := str(fs, "client-secret-file"); file != "" {
		if body.ClientId == nil {
			return errors.New("--client-secret-file is the secret of the client --client-id names")
		}

		raw, err := e.read(file)
		if err != nil {
			return err
		}

		secret := strings.TrimSpace(raw)
		body.ClientSecret = &secret
	}

	begun, err := e.api.BeginIntegrationSignInWithResponse(ctx, mcpServers, body)
	if err != nil {
		return fmt.Errorf("starting the sign-in of mcp:%s: %w", name, err)
	}

	if begun.JSON200 == nil {
		return apiError("starting the sign-in of mcp:"+name, begun.StatusCode(), begun.JSONDefault)
	}

	e.printf("Open this link in a browser signed in to Hypomnema, and sign in:\n\n  %s\n\n"+
		"Waiting for it, for %d minutes...\n", begun.JSON200.Url, max(1, begun.JSON200.ExpiresInSeconds/60))

	done, err := e.api.CompleteIntegrationSignInWithResponse(ctx, mcpServers, begun.JSON200.Id,
		openapi.SignInCallback{})
	if err != nil {
		return fmt.Errorf("completing the sign-in of mcp:%s: %w", name, err)
	}

	if done.JSON200 == nil {
		return apiError("completing the sign-in of mcp:"+name, done.StatusCode(), done.JSONDefault)
	}

	c := done.JSON200

	return e.print(fs, c, func() {
		e.printf("mcp:%s at %s %s\n", c.Label, val(c.Address), mcpState(c.Mcp))
	})
}

// toolList reads a list of tools' names, comma-separated; nil when the flag was not given, and empty when it was
// given empty, which clears the list.
func toolList(fs *flag.FlagSet, name string) *[]string {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == name })

	if !given {
		return nil
	}

	names := []string{}

	for n := range strings.SplitSeq(str(fs, name), ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}

	return &names
}

// timeoutSeconds reads a timeout flag in whole seconds; nil when it was not given.
func timeoutSeconds(fs *flag.FlagSet, name string) (*int, error) {
	given := str(fs, name)
	if given == "" {
		return nil, nil //nolint:nilnil // No timeout given is an answer: the server's own, or the default.
	}

	d, err := time.ParseDuration(given)
	if err != nil || d < 0 || d%time.Second != 0 {
		return nil, fmt.Errorf("--%s is whole seconds, such as 30s or 2m", name)
	}

	seconds := int(d / time.Second)

	return &seconds, nil
}

// parseHeaders reads headers as HTTP writes them, one "Name: value" a line. Blank lines and lines starting with #
// are skipped. An error never repeats a value.
func parseHeaders(raw string) (map[string]string, error) {
	headers := map[string]string{}

	for n, line := range strings.Split(strings.TrimPrefix(raw, string(rune(0xFEFF))), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)

		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("line %d of the headers file is not \"Name: value\"", n+1)
		}

		headers[name] = value
	}

	return headers, nil
}

// integrationsMCPList lists the servers with their status.
func integrationsMCPList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	all, err := signInIntegrations(ctx, e)
	if err != nil {
		return err
	}

	servers := []openapi.IntegrationConnection{}

	for _, i := range all {
		if i.Kind == openapi.IntegrationKindMcp {
			servers = append(servers, i.Connections...)
		}
	}

	return e.print(fs, struct {
		Data []openapi.IntegrationConnection `json:"data"`
	}{servers}, func() {
		if len(servers) == 0 {
			e.printf("no MCP server; add one with `hypomnema integrations mcp add NAME --url URL`\n")

			return
		}

		for _, c := range servers {
			line := fmt.Sprintf("%s\t%s\t%s", c.Label, val(c.Address), mcpState(c.Mcp))

			if m := c.Mcp; m != nil {
				line += fmt.Sprintf("\tconnect %ds, call %ds", m.ConnectTimeoutSeconds, m.CallTimeoutSeconds)

				if len(m.Headers) > 0 {
					line += "\theaders " + strings.Join(m.Headers, ",")
				}

				if m.Auth == openapi.McpServerStatusAuthOauth {
					line += "\toauth"
					if m.Issuer != nil {
						line += " " + *m.Issuer
					}
				}

				if m.ToolsInclude != nil {
					line += "\tonly " + strings.Join(*m.ToolsInclude, ",")
				}

				if m.ToolsExclude != nil {
					line += "\tnot " + strings.Join(*m.ToolsExclude, ",")
				}

				if m.Events != nil && m.Events.On {
					line += "\tevents " + mcpEventsState(m.Events)
				}
			}

			if c.Chats {
				line += "\tchats"
			}

			if c.Mcp != nil && c.Mcp.Workers {
				line += "\tworkers"
			}

			e.printf("%s\n", line)
		}
	})
}

// mcpEventsState says a server's events in words.
func mcpEventsState(ev *openapi.McpEventsStatus) string {
	out := string(ev.State)
	if ev.State == openapi.McpEventsStatusStateSubscribed {
		out += " " + strings.Join(ev.Events, ",") + " for " + strings.Join(ev.Bots, ",")
	}

	if ev.Reason != nil {
		out += " (" + *ev.Reason + ")"
	}

	return out
}

// mcpState says a server's status in words.
func mcpState(m *openapi.McpServerStatus) string {
	if m == nil {
		return "has no status"
	}

	switch m.State {
	case openapi.McpServerStatusStateConnected:
		return fmt.Sprintf("is connected (%s), %d tools: %s", val(m.Protocol), len(m.Tools), strings.Join(m.Tools, ", "))
	case openapi.McpServerStatusStateNeedsSignIn:
		return "needs a sign-in: " + val(m.Reason)
	case openapi.McpServerStatusStateFetchingTools:
		return "is fetching its tools"
	default:
		return "could not be spoken to: " + val(m.Reason)
	}
}

// integrationsMCPRemove forgets a server and its headers.
func integrationsMCPRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	resp, err := e.api.DeleteIntegrationConnectionWithResponse(ctx, mcpServers, name)
	if err != nil {
		return fmt.Errorf("removing mcp:%s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("removing mcp:"+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("mcp:%s and its headers are forgotten\n", name) })
}

func mcpServersCommands() []command {
	return []command{
		{
			name: "integrations mcp add", args: "<name>", min: 1, max: 1,
			summary: "add a remote MCP server as mcp:<name>, or change it: its https address, the headers it is sent " +
				"with and its timeouts; it is spoken to at once and its status printed (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("url", "", "the server's https address, such as https://mcp.context7.com/mcp")
				fs.String("headers-file", "", "a file of the headers it is sent with, one \"Name: value\" a line, such "+
					"as \"Authorization: Bearer KEY\", or - for standard input; kept in the vault and never printed "+
					"(default: the ones the name has, or none)")
				fs.String("auth", "", "how it is signed in to: none (no credential; clears the headers), headers (the "+
					"headers file's), or oauth (your sign-in at its authorization server: `integrations mcp signin "+
					"<name>`) (default: the one the name has; a new server is headers when given some, else none)")
				fs.String("connect-timeout", "", "how long a connect with its tool listing may take, 1s to 20s "+
					"(default: the one the name has, or 10s)")
				fs.String("call-timeout", "", "how long one tool call may take, 1s to 5m (default: the one the name "+
					"has, or 60s)")
				fs.String("chats", "", "on or off: whether your Bots may use the server in chats, as `integrations "+
					"chats` sets it (default: a new server starts off; one added again keeps its own)")
				fs.String("include", "", "the server's tools agents are given, comma-separated, and no other; empty "+
					"gives every tool (default: the ones the name has, or every tool)")
				fs.String("exclude", "", "the server's tools agents are not given, comma-separated; empty takes none "+
					"away (default: the ones the name has, or none). Each tool given is an action of mcp:<name>, which "+
					"asks you until `integrations actions set` sets it")
				fs.String("events", "", "on or off: whether the server's events wake the Bots given it in their main "+
					"chats, at most 20 times an hour (default: a new server starts off; one added again keeps its own)")
				fs.String("workers", "", "on or off: whether every worker is given the server, beside its Run's "+
					"accounts, its tools as `integrations actions set` sets them (default: a new server starts off; "+
					"one added again keeps its own)")
				jsonFlag(fs)
			},
			run: integrationsMCPAdd,
		},
		{
			name: "integrations mcp set", args: "<name>", min: 1, max: 1,
			summary: "change a remote MCP server's switches, keeping its address and headers: --workers gives it to " +
				"every worker (from the next Dispatch), --chats lets your Bots use it in chats (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("workers", "", "on or off: whether every worker is given the server, beside its Run's "+
					"accounts, its tools as `integrations actions set` sets them")
				fs.String("chats", "", "on or off: whether your Bots may use the server in chats, as `integrations "+
					"chats` sets it")
				jsonFlag(fs)
			},
			run: integrationsMCPSet,
		},
		{
			name: "integrations mcp signin", args: "<name>", min: 1, max: 1, long: true,
			summary: "sign in to a remote MCP server whose auth is oauth: prints the link to open in a browser signed " +
				"in to Hypomnema, and waits for it, ten minutes at most; one sign-in serves every server of the same " +
				"authorization server (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("client-id", "", "the id of a client you registered at the authorization server, for one "+
					"that takes no Client ID Metadata Document; its redirect URI is the one the sign-in says, the control "+
					"plane's /api/v1/integrations/mcp/oauth/callback, with the server's own id after it when the "+
					"authorization server does not send its issuer back (default: Hypomnema's metadata document, the "+
					"client given at an earlier sign-in there, or one registered there when it has a registration "+
					"endpoint)")
				fs.String("client-secret-file", "", "a file holding that client's secret, or - for standard input, "+
					"for a confidential client; kept in the vault and never printed")
				jsonFlag(fs)
			},
			run: integrationsMCPSignIn,
		},
		{
			name: "integrations mcp list", summary: "the remote MCP servers, each with its address, its status (connected, " +
				"needs sign-in, fetching tools or error with its reason), its tools, timeouts and the names of its headers",
			flags: jsonFlag, run: integrationsMCPList,
		},
		{
			name: "integrations mcp rm", args: "<name>", min: 1, max: 1,
			summary: "forget a remote MCP server and its headers (owner)", flags: jsonFlag, run: integrationsMCPRemove,
		},
	}
}
