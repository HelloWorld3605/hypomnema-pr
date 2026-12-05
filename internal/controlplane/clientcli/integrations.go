package clientcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Integrations that sign in with an account, from the terminal (issue #103).
// A git host is connected with a token (hosts.go); these are connected by
// signing in, in a browser on any machine, or, when the Integration is an app
// of the service (Lark, issue #135), with no sign-in at all.

// maxPastedBytes bounds the address pasted back after a sign-in.
const maxPastedBytes = 8192

// signInIntegrations returns the Integrations that sign in with an account.
func signInIntegrations(ctx context.Context, e *env) ([]openapi.Integration, error) {
	resp, err := e.api.ListIntegrationsWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing integrations: %w", err)
	}

	if resp.JSON200 == nil {
		return nil, apiError("listing integrations", resp.StatusCode(), resp.JSONDefault)
	}

	return resp.JSON200.Data, nil
}

// serviceOf returns the Integration id names when it is one that signs in
// with an account or is an app, and nil when it is not: a git host.
func serviceOf(ctx context.Context, e *env, id string) (*openapi.Integration, error) {
	all, err := signInIntegrations(ctx, e)
	if err != nil {
		return nil, err
	}

	for _, i := range all {
		if i.Id == id {
			return &i, nil
		}
	}

	return nil, nil //nolint:nilnil // No such service is an answer, not a failure: the name is then a git host's.
}

func connectionNote(c openapi.IntegrationConnection) string {
	note := c.Label + " (" + c.Account
	if c.Address != nil {
		note += " at " + *c.Address
	}

	if len(c.Services) > 0 {
		note += ": " + strings.Join(c.Services, ",")
	}

	note += ")"

	if c.SignInRequired {
		note += " needs sign-in"
	}

	if len(c.Cannot) > 0 {
		note += fmt.Sprintf(" cannot %d", len(c.Cannot))
	}

	if c.Chats {
		note += " chats"
	}

	if c.Mcp != nil && c.Mcp.Workers {
		note += " workers"
	}

	return note
}

// chatsChoice reads --chats, the owner's choice of "Use in chats" while connecting (issue #1412): on, off, or nil
// when he made none, and the control plane decides (a new account of his own starts on, every other off, and one
// connected again keeps its own).
func chatsChoice(fs *flag.FlagSet) (*bool, error) {
	switch str(fs, "chats") {
	case "":
		return nil, nil //nolint:nilnil // No choice is an answer, not a failure.
	case "on":
		on := true

		return &on, nil
	case "off":
		off := false

		return &off, nil
	default:
		return nil, errors.New("--chats is on or off")
	}
}

// printChats says who may use an account just connected (issue #1412): the Bots with no limit on their
// Connections, by name, when it is on for chats, or how to turn it on when it is off.
func printChats(ctx context.Context, e *env, id, label string, on bool) {
	if !on {
		e.printf("off for chats; turn it on with `hypomnema integrations chats %s:%s on`\n", id, label)

		return
	}

	var names []string

	if resp, err := e.api.ListBotsWithResponse(ctx); err == nil && resp.JSON200 != nil {
		for _, b := range resp.JSON200.Data {
			if !b.Connections.Limited {
				names = append(names, b.Name)
			}
		}
	}

	if len(names) == 0 {
		e.printf("on for chats; a Bot uses it once its list of Connections names it\n")

		return
	}

	e.printf("on for chats: %s; a Bot with a list of Connections also needs it on that list\n",
		strings.Join(names, ", "))
}

// integrationsClientSet sends the OAuth client the owner created at the
// service, read from the JSON file Google gives for it. The secret is never
// an argument: arguments show in the shell's history and in the process
// list. An app (Lark) has no client: each Connection is given its own app
// (integrationsConnectApp).
func integrationsClientSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	file := str(fs, "client-file")
	if file == "" {
		return errors.New("pass --client-file with the JSON file the service gave for the client, or - to read it " +
			"from standard input")
	}

	raw, err := e.read(file)
	if err != nil {
		return err
	}

	// Google wraps the client in the kind it was created as: "installed" for a desktop app, "web" for a web one.
	type client struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}

	var parsed struct {
		client

		Installed *client `json:"installed"`
		Web       *client `json:"web"`
	}

	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return errors.New("the client file is not JSON; use the file downloaded from the service")
	}

	c := parsed.client
	if parsed.Installed != nil {
		c = *parsed.Installed
	} else if parsed.Web != nil {
		c = *parsed.Web
	}

	if c.ClientID == "" || c.ClientSecret == "" {
		return errors.New("the client file has no client_id and client_secret")
	}

	resp, err := e.api.PutIntegrationClientWithResponse(ctx, id, openapi.NewIntegrationClient{
		ClientId: c.ClientID, ClientSecret: &c.ClientSecret,
	})
	if err != nil {
		return fmt.Errorf("keeping the client of %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("keeping the client of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("%s signs in with client %s\n", id, c.ClientID) })
}

// integrationsConnectApp connects an app of an Integration that is one
// (Lark) as a Connection: there is nothing to sign in to, the control plane
// checks the app's id and secret with the service. They are read from a file
// with a JSON object of app_id and app_secret, which the service shows on a
// page and gives no file for, as a Lark Channel's are. Without a file a label
// that exists is checked again with its own app.
func integrationsConnectApp(ctx context.Context, e *env, fs *flag.FlagSet, id string) error {
	label := str(fs, "label")

	chats, err := chatsChoice(fs)
	if err != nil {
		return err
	}

	body := openapi.NewAccountConnection{Chats: chats}

	if file := str(fs, "app-file"); file != "" {
		raw, err := e.read(file)
		if err != nil {
			return err
		}

		var app struct {
			AppID     string `json:"app_id"`
			AppSecret string `json:"app_secret"`
		}

		if err := json.Unmarshal([]byte(raw), &app); err != nil || app.AppID == "" || app.AppSecret == "" {
			return errors.New("the app file is a JSON object with the app's app_id and app_secret")
		}

		body.AppId, body.AppSecret = &app.AppID, &app.AppSecret
	}

	resp, err := e.api.PutIntegrationConnectionWithResponse(ctx, id, label, body)
	if err != nil {
		return fmt.Errorf("connecting %s:%s: %w", id, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("connecting "+id+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	c := resp.JSON200

	return e.print(fs, c, func() {
		e.printf("%s:%s is connected as the app %s (%s)\n", id, c.Label, c.Account, val(c.AppId))
		printChats(ctx, e, id, c.Label, c.Chats)
	})
}

// integrationsSignIn signs an account in: it prints the link, waits for the
// address the browser ended on, and completes the sign-in with it. Nothing is
// opened on this machine, so the browser can be on any other.
func integrationsSignIn(ctx context.Context, e *env, fs *flag.FlagSet, id string) error {
	label := str(fs, "label")

	var services []string
	if given := str(fs, "services"); given != "" {
		services = strings.Split(given, ",")
	}

	chats, err := chatsChoice(fs)
	if err != nil {
		return err
	}

	begun, err := e.api.BeginIntegrationSignInWithResponse(ctx, id, openapi.NewSignIn{
		Label: label, Services: &services, Chats: chats,
	})
	if err != nil {
		return fmt.Errorf("starting the sign-in of %s:%s: %w", id, label, err)
	}

	if begun.JSON200 == nil {
		return apiError("starting the sign-in of "+id+":"+label, begun.StatusCode(), begun.JSONDefault)
	}

	// A phone's account (WhatsApp, Zalo) is linked by a QR code, which a terminal cannot show: the page does.
	if begun.JSON200.Url == "" {
		return fmt.Errorf("%s is linked by scanning a QR code with your phone: open Settings › Integrations in the "+
			"web app and choose Link phone", id)
	}

	e.printf("Open this link in a browser on any machine and sign in:\n\n  %s\n\n"+
		"The browser ends on a page that does not load. Copy its whole address and paste it here, within %d "+
		"minutes:\n", begun.JSON200.Url, begun.JSON200.ExpiresInSeconds/60)

	// A read that ends without a line still gave what was typed before it ended.
	pasted, _ := bufio.NewReader(io.LimitReader(e.in, maxPastedBytes)).ReadString('\n')

	pasted = strings.TrimSpace(pasted)
	if pasted == "" {
		return errors.New("no address was pasted")
	}

	done, err := e.api.CompleteIntegrationSignInWithResponse(ctx, id, begun.JSON200.Id, openapi.SignInCallback{
		Callback: &pasted,
	})
	if err != nil {
		return fmt.Errorf("completing the sign-in of %s:%s: %w", id, label, err)
	}

	if done.JSON200 == nil {
		return apiError("completing the sign-in of "+id+":"+label, done.StatusCode(), done.JSONDefault)
	}

	c := done.JSON200

	return e.print(fs, c, func() {
		e.printf("%s:%s is connected as %s, with %s\n", id, c.Label, c.Account, strings.Join(c.Services, ","))
		printChats(ctx, e, id, c.Label, c.Chats)
	})
}

// integrationsSignInAsUser signs the owner in to an app Integration (Lark) as
// himself, through the app of the Connection --app names (issue #468): it
// prints the link and the code, as lark-cli's `auth login` does, and waits
// until he entered the code on that page, on any device.
func integrationsSignInAsUser(ctx context.Context, e *env, fs *flag.FlagSet, id string) error {
	label, app := str(fs, "label"), str(fs, "app")
	if app == "" {
		return errors.New("--as-user signs in through one of your apps: name it with --app, such as --app work")
	}

	chats, err := chatsChoice(fs)
	if err != nil {
		return err
	}

	begun, err := e.api.BeginIntegrationSignInWithResponse(ctx, id, openapi.NewSignIn{
		Label: label, App: &app, Chats: chats,
	})
	if err != nil {
		return fmt.Errorf("starting the sign-in of %s:%s: %w", id, label, err)
	}

	if begun.JSON200 == nil {
		return apiError("starting the sign-in of "+id+":"+label, begun.StatusCode(), begun.JSONDefault)
	}

	e.printf("Open this link on any device, sign in as yourself and enter the code %s:\n\n  %s\n\n"+
		"Waiting for it, for %d minutes...\n", val(begun.JSON200.UserCode), begun.JSON200.Url,
		max(1, begun.JSON200.ExpiresInSeconds/60))

	done, err := e.api.CompleteIntegrationSignInWithResponse(ctx, id, begun.JSON200.Id, openapi.SignInCallback{})
	if err != nil {
		return fmt.Errorf("completing the sign-in of %s:%s: %w", id, label, err)
	}

	if done.JSON200 == nil {
		return apiError("completing the sign-in of "+id+":"+label, done.StatusCode(), done.JSONDefault)
	}

	c := done.JSON200

	return e.print(fs, c, func() {
		e.printf("%s:%s is connected as you, %s, through the app %s. A Bot uses it only when you ask it "+
			"yourself\n", id, c.Label, c.Account, val(c.App))
		printChats(ctx, e, id, c.Label, c.Chats)
	})
}

func integrationsSignOut(ctx context.Context, e *env, fs *flag.FlagSet, id, label string) error {
	resp, err := e.api.DeleteIntegrationConnectionWithResponse(ctx, id, label)
	if err != nil {
		return fmt.Errorf("disconnecting %s:%s: %w", id, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("disconnecting "+id+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		e.printf("%s:%s is forgotten\n", id, label)

		if !resp.JSON200.Revoked {
			e.printf("the service could not be asked to end the access; remove it in the account's own settings\n")
		}
	})
}

// integrationsChats says whether the coordinator may use an account in chats, after it was first chosen while
// connecting (issue #1412).
func integrationsChats(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, label, ok := strings.Cut(fs.Arg(0), ":")
	if !ok || label == "" {
		return errors.New("name the account as <integration>:<label>, such as google:work")
	}

	var allowed bool

	switch fs.Arg(1) {
	case "on":
		allowed = true
	case "off":
	default:
		return errors.New("say on or off")
	}

	resp, err := e.api.PatchIntegrationConnectionWithResponse(ctx, id, label, openapi.ConnectionUse{Chats: &allowed})
	if err != nil {
		return fmt.Errorf("changing %s:%s: %w", id, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("changing "+id+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if allowed {
			e.printf("the coordinator may use %s:%s in chats\n", id, label)
		} else {
			e.printf("the coordinator may not use %s:%s\n", id, label)
		}
	})
}

// integrationsProxy sets the proxy an account's requests to its service go through (issue #850), or clears it.
func integrationsProxy(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, label, ok := strings.Cut(fs.Arg(0), ":")
	if !ok || label == "" {
		return errors.New("name the account as <integration>:<label>, such as superset:prod")
	}

	proxy := fs.Arg(1)
	if proxy == "off" {
		proxy = ""
	}

	resp, err := e.api.PatchIntegrationConnectionWithResponse(ctx, id, label, openapi.ConnectionUse{Proxy: &proxy})
	if err != nil {
		return fmt.Errorf("changing %s:%s: %w", id, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("changing "+id+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if p := val(resp.JSON200.Proxy); p != "" {
			e.printf("%s:%s reaches its service through %s\n", id, label, p)
		} else {
			e.printf("%s:%s reaches its service direct\n", id, label)
		}
	})
}

// integrationsDialAddress sets where an account's requests are dialed instead of their host's (issue #850), as
// curl's --resolve, or clears it.
func integrationsDialAddress(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, label, ok := strings.Cut(fs.Arg(0), ":")
	if !ok || label == "" {
		return errors.New("name the account as <integration>:<label>, such as superset:prod")
	}

	dial := fs.Arg(1)
	if dial == "off" {
		dial = ""
	}

	resp, err := e.api.PatchIntegrationConnectionWithResponse(ctx, id, label,
		openapi.ConnectionUse{DialAddress: &dial})
	if err != nil {
		return fmt.Errorf("changing %s:%s: %w", id, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("changing "+id+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if d := val(resp.JSON200.DialAddress); d != "" {
			e.printf("%s:%s dials its service at %s; clear it once its name resolves\n", id, label, d)
		} else {
			e.printf("%s:%s dials its service by its name\n", id, label)
		}
	})
}

func integrationsCommands() []command {
	return []command{
		{
			name: "integrations chats", args: "<integration>:<label> on|off", min: 2, max: 2,
			summary: "let the coordinator use an account in chats, and give it to its Runs, or stop it; first chosen " +
				"while connecting, with --chats (owner)",
			flags: jsonFlag, run: integrationsChats,
		},
		{
			name: "integrations proxy", args: "<integration>:<label> <proxy>|off", min: 2, max: 2,
			summary: "send an account's requests to its service through a proxy, such as socks5://127.0.0.1:1055 for a " +
				"service in a private network, or off to send them direct (owner)",
			flags: jsonFlag, run: integrationsProxy,
		},
		{
			name: "integrations dial-address", args: "<integration>:<label> <host[:port]>|off", min: 2, max: 2,
			summary: "dial an account's service at another address while its name and certificate stay the service's, " +
				"as curl's --resolve: a temporary way round a name that does not resolve; off dials the name (owner)",
			flags: jsonFlag, run: integrationsDialAddress,
		},
	}
}

func integrationsClientCommands() []command {
	return []command{
		{
			name: "integrations client set", args: "<integration>", min: 1, max: 1,
			summary: "keep the OAuth client a service signs in with, from the JSON file the service gave; an app such " +
				"as lark has none, each account is connected with its own (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("client-file", "", "the client's JSON file, or - for standard input")
				jsonFlag(fs)
			},
			run: integrationsClientSet,
		},
	}
}
