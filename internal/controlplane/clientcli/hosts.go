package clientcli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Git hosts and registered repositories from the terminal (issue #44).

func hostsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListGitHostsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing hosts: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing hosts", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, h := range resp.JSON200.Data {
			note := "declared"
			if h.Known {
				note = "known"
			}

			token := "no token"
			if h.HasToken {
				token = "token"
			}

			e.printf("%s\t%s\t%s\t%s\n", h.Host, string(h.Kind), note, token)
		}
	})
}

func hostsAdd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	host := hostOf(fs.Arg(0))

	resp, err := e.api.PutGitHostWithResponse(ctx, host, openapi.NewGitHost{Kind: openapi.GitHostKind(str(fs, "kind"))})
	if err != nil {
		return fmt.Errorf("declaring host %s: %w", host, err)
	}

	if resp.JSON200 == nil {
		return apiError("declaring host "+host, resp.StatusCode(), resp.JSONDefault)
	}

	h := resp.JSON200

	return e.print(fs, h, func() { e.printf("host %s is %s\n", h.Host, string(h.Kind)) })
}

// hostOf takes a host as the owner types it: its name, or a URL copied from the browser.
func hostOf(s string) string {
	s = strings.TrimSpace(s)
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}

	host, _, _ := strings.Cut(s, "/")

	return strings.ToLower(host)
}

// integrationsList shows each Integration with its Connections: the git
// hosts, then the services that sign in with an account (issue #103).
func integrationsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	services, err := signInIntegrations(ctx, e)
	if err != nil {
		return err
	}

	resp, err := e.api.ListGitHostsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing integrations: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing integrations", resp.StatusCode(), resp.JSONDefault)
	}

	all := struct {
		Data     []openapi.GitHost     `json:"data"`
		Services []openapi.Integration `json:"services"`
	}{Data: resp.JSON200.Data, Services: services}

	return e.print(fs, all, func() {
		for _, h := range all.Data {
			connected := "not connected"
			if len(h.Connections) > 0 {
				connected = strings.Join(h.Connections, ",")
			}

			e.printf("%s\t%s\t%s\n", h.Host, h.Kind, connected)
		}

		for _, i := range all.Services {
			connected := "not connected"

			switch {
			case i.ClientId == nil && i.Kind == openapi.IntegrationKindOauth:
				connected = "no client"
			case len(i.Connections) > 0:
				notes := make([]string, 0, len(i.Connections))
				for _, c := range i.Connections {
					notes = append(notes, connectionNote(c))
				}

				connected = strings.Join(notes, "; ")
			}

			e.printf("%s\t%s\t%s\n", i.Id, i.Kind, connected)
		}
	})
}

// integrationsConnect sends a token read from a file, as a Connection under
// a label. The token is never an argument: arguments show in the shell's
// history and in the process list.
func integrationsConnect(ctx context.Context, e *env, fs *flag.FlagSet) error {
	host, label := hostOf(fs.Arg(0)), str(fs, "label")

	// A service that signs in with an account takes no token: the owner signs in. One that is an app has
	// nothing to sign in to.
	service, err := serviceOf(ctx, e, host)
	if err != nil {
		return err
	}

	if service != nil && service.Kind == openapi.IntegrationKindApp && fs.Lookup("as-user").Value.String() == "true" {
		return integrationsSignInAsUser(ctx, e, fs, host)
	}

	if service != nil && service.Kind == openapi.IntegrationKindApp {
		return integrationsConnectApp(ctx, e, fs, host)
	}

	if service != nil && service.Kind == openapi.IntegrationKindAccount {
		return integrationsConnectAccount(ctx, e, fs, host)
	}

	if service != nil && service.Kind == openapi.IntegrationKindRole {
		return integrationsConnectRole(ctx, e, fs, host)
	}

	if service != nil {
		return integrationsSignIn(ctx, e, fs, host)
	}

	file := str(fs, "token-file")
	if file == "" {
		return errors.New("pass --token-file with the file holding the token, or - to read it from standard input")
	}

	token, err := e.read(file)
	if err != nil {
		return err
	}

	token = strings.TrimSpace(token)

	chats, err := chatsChoice(fs)
	if err != nil {
		return err
	}

	// A host's answer names its Connections, not their switch: a label it had before keeps its own.
	had := chats == nil && gitHostHas(ctx, e, host, label)

	resp, err := e.api.PutGitHostConnectionWithResponse(ctx, host, label, openapi.NewGitHostToken{
		Token: &token, Chats: chats,
	})
	if err != nil {
		return fmt.Errorf("connecting %s:%s: %w", host, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("connecting "+host+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		e.printf("%s:%s is connected\n", host, label)

		if had {
			e.printf("its switch for chats is as it was; change it with `hypomnema integrations chats %s:%s on|off`\n",
				host, label)
		} else {
			printChats(ctx, e, host, label, chats != nil && *chats)
		}
	})
}

// gitHostHas says whether a git host has a Connection under a label; false when the hosts cannot be read.
func gitHostHas(ctx context.Context, e *env, host, label string) bool {
	resp, err := e.api.ListGitHostsWithResponse(ctx)
	if err != nil || resp.JSON200 == nil {
		return false
	}

	for _, h := range resp.JSON200.Data {
		if h.Host == host {
			return slices.Contains(h.Connections, label)
		}
	}

	return false
}

func integrationsDisconnect(ctx context.Context, e *env, fs *flag.FlagSet) error {
	given, label, ok := strings.Cut(fs.Arg(0), ":")
	if !ok || label == "" {
		return errors.New("name the account as <integration>:<label>, such as github.com:work")
	}

	host := hostOf(given)

	if service, err := serviceOf(ctx, e, host); err != nil {
		return err
	} else if service != nil {
		return integrationsSignOut(ctx, e, fs, host, label)
	}

	resp, err := e.api.DeleteGitHostConnectionWithResponse(ctx, host, label)
	if err != nil {
		return fmt.Errorf("disconnecting %s:%s: %w", host, label, err)
	}

	if resp.JSON200 == nil {
		return apiError("disconnecting "+host+":"+label, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("%s:%s is forgotten\n", host, label) })
}

func hostsRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	host := hostOf(fs.Arg(0))

	resp, err := e.api.DeleteGitHostWithResponse(ctx, host)
	if err != nil {
		return fmt.Errorf("removing host %s: %w", host, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("removing host "+host, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"removed": host}, func() { e.printf("host %s is forgotten\n", host) })
}

func reposList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListReposWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing repositories: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing repositories", resp.StatusCode(), resp.JSONDefault)
	}

	// Each repository's Bot (issue #1334), by its name when the Bots can be read, else by its id.
	bots := map[string]string{}
	if listed, err := e.api.ListBotsWithResponse(ctx); err == nil && listed.JSON200 != nil {
		for _, b := range listed.JSON200.Data {
			bots[b.Id] = b.Name
		}
	}

	return e.print(fs, resp.JSON200, func() {
		for _, r := range resp.JSON200.Data {
			bot := "main bot"
			if id := val(r.Bot); id != "" {
				bot = cmp.Or(bots[id], id)
			}

			e.printf("%s\t%s\t%s\t%s\t%s\tbot: %s\n", r.Name, githost.Repo{Host: r.Host, Path: r.Path}.String(),
				val(r.Base), val(r.Connection), val(r.SshUrl), bot)
		}
	})
}

func reposAdd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	repo := fs.Arg(0)

	name := str(fs, "name")
	if name == "" {
		parsed, err := githost.Parse(repo)
		if err != nil {
			return errors.New("give the repository as owner/name or its URL, or pass --name")
		}

		// The last part of its path: kl3inIT/second-bite is second-bite.
		name = strings.ToLower(parsed.Path[strings.LastIndex(parsed.Path, "/")+1:])
	}

	hostKey, err := sshHostKey(e, fs)
	if err != nil {
		return err
	}

	resp, err := e.api.PutRepoWithResponse(ctx, name, openapi.NewRepo{
		Repo: repo, Base: optional(fs, "base"), Connection: optional(fs, "connection"), SshUrl: optional(fs, "ssh-url"),
		SshHostKey: hostKey,
	})
	if err != nil {
		return fmt.Errorf("registering repository %s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("registering repository "+name, resp.StatusCode(), resp.JSONDefault)
	}

	r := resp.JSON200

	return e.print(fs, r, func() {
		e.printf("repository %s is %s\n", r.Name, githost.Repo{Host: r.Host, Path: r.Path}.String())
		printHostKeys(e, r.SshHostKey)
	})
}

// sshHostKey reads --ssh-host-key-file: the SSH host's keys, as ssh-keyscan
// prints them. Nil when it is not given.
func sshHostKey(e *env, fs *flag.FlagSet) (*string, error) {
	file := str(fs, "ssh-host-key-file")
	if file == "" {
		return nil, nil //nolint:nilnil // No file, no keys: the flag is optional.
	}

	keys, err := e.read(file)
	if err != nil {
		return nil, err
	}

	return &keys, nil
}

// printHostKeys prints the fingerprints of the SSH host's keys a repository
// trusts, for the owner to check against the host's own (issue #625): a host
// is trusted under them alone, never on first use.
func printHostKeys(e *env, keys *string) {
	if keys == nil {
		return
	}

	for _, fingerprint := range githost.HostKeyFingerprints(*keys) {
		e.printf("  trusts the SSH host key %s\n", fingerprint)
	}
}

func reposRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	resp, err := e.api.DeleteRepoWithResponse(ctx, name)
	if err != nil {
		return fmt.Errorf("removing repository %s: %w", name, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("removing repository "+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"removed": name}, func() { e.printf("repository %s is forgotten\n", name) })
}

// reposSet changes the flags given of a registered repository and keeps the
// rest: the API registers a name whole, so what it says now is read first.
func reposSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	list, err := e.api.ListReposWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading repository %s: %w", name, err)
	}

	if list.JSON200 == nil {
		return apiError("reading repository "+name, list.StatusCode(), list.JSONDefault)
	}

	i := slices.IndexFunc(list.JSON200.Data, func(r openapi.Repo) bool { return r.Name == name })
	if i < 0 {
		return fmt.Errorf("no repository is registered as %s; register it with `hypomnema repos add`", name)
	}

	r := list.JSON200.Data[i]
	body := openapi.NewRepo{
		Repo: githost.Repo{Host: r.Host, Path: r.Path}.String(), Base: r.Base, Connection: r.Connection,
		SshUrl: r.SshUrl, SshHostKey: r.SshHostKey,
	}

	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "base":
			body.Base = optional(fs, "base")
		case "connection":
			body.Connection = optional(fs, "connection")
		case "ssh-url":
			// Cloned over HTTPS again, the host's keys go with the address.
			if body.SshUrl = optional(fs, "ssh-url"); body.SshUrl == nil {
				body.SshHostKey = nil
			}
		}
	})

	if hostKey, err := sshHostKey(e, fs); err != nil {
		return err
	} else if hostKey != nil {
		body.SshHostKey = hostKey
	}

	resp, err := e.api.PutRepoWithResponse(ctx, name, body)
	if err != nil {
		return fmt.Errorf("changing repository %s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("changing repository "+name, resp.StatusCode(), resp.JSONDefault)
	}

	changed := resp.JSON200

	return e.print(fs, changed, func() {
		over := "over HTTPS"
		if changed.SshUrl != nil {
			over = "over SSH from " + *changed.SshUrl
		}

		e.printf("repository %s is %s, cloned %s\n", changed.Name,
			githost.Repo{Host: changed.Host, Path: changed.Path}.String(), over)
		printHostKeys(e, changed.SshHostKey)
	})
}

// gitSSHKey prints the public key nodes clone over SSH with (issue #625),
// one line to paste into the git host's SSH keys.
func gitSSHKey(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.GetGitSSHKeyWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading the SSH key: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("reading the SSH key", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("%s\n", resp.JSON200.PublicKey) })
}

func hostsCommands() []command {
	return []command{
		{
			name: "hosts list", summary: "the git hosts a Run can be on", flags: jsonFlag, run: hostsList,
		},
		{
			name: "hosts add", args: "<host>", min: 1, max: 1,
			summary: "declare a company's git server, by its name or URL (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("kind", "gitlab", "github or gitlab")
				jsonFlag(fs)
			},
			run: hostsAdd,
		},
	}
}

func hostsConnectCommands() []command {
	return []command{
		{
			name: "hosts rm", args: "<host>", min: 1, max: 1,
			summary: "forget a declared host and its token; no open Run or registered repository may be on it (owner)",
			flags:   jsonFlag, run: hostsRemove,
		},
		{
			name: "integrations list", summary: "the services Hypomnema works with and the accounts connected to each",
			flags: jsonFlag, run: integrationsList,
		},
		{
			name: "integrations connect", args: "<integration>", min: 1, max: 1,
			summary: "connect an account under a label: a git host with a token read from a file, a service such as " +
				"google by signing in, an app of lark with its app_id and app_secret read from a file, yourself at lark " +
				"through one of its apps (--as-user --app work), superset with its address, a user name and a password " +
				"read from a file, a role of an aws account with its ARN and the key that assumes it (owner)",
			// A sign-in as yourself waits until the code was entered.
			long: true,
			flags: func(fs *flag.FlagSet) {
				fs.String("label", "default", "the name of this account, such as work")
				fs.String("token-file", "", "for a git host: the file holding the token, or - for standard input")
				fs.String("app-file", "", "for an app such as lark: a JSON file with its app_id and app_secret, or - "+
					"for standard input; without it, a label that exists is checked again")
				fs.Bool("as-user", false, "for lark: sign in as yourself, by a code entered on any device; the "+
					"account acts as you, for a Bot given it, on your own turn only")
				fs.String("app", "", "with --as-user: the label of the app to sign in through, such as work")
				fs.String("services", "", "for a service that signs in: what to connect, such as gmail:read,calendar "+
					"(:read is read only)")
				fs.String("url", "", "for superset: its address, such as https://superset.example.com")
				fs.String("proxy", "", "for superset: the proxy its address is reached through, such as "+
					"socks5://127.0.0.1:1055 (default: the one the label has, or none)")
				fs.String("dial-address", "", "for superset: an address to dial instead of its host's, as curl's "+
					"--resolve; temporary (default: the one the label has, or none)")
				fs.String("user", "", "for superset: the account's user name")
				fs.String("password-file", "", "for superset: the file holding the password, or - for standard input")
				fs.String("role", "", "for aws: the role's ARN, such as arn:aws:iam::123456789012:role/hypomnema/read")
				fs.String("key", "main", "for aws: the name of the key that assumes the role")
				fs.String("key-file", "", "for aws, when the key is new or replaced: the access key file the AWS "+
					"console gives (.csv), or a file with ACCESS_KEY_ID:SECRET_ACCESS_KEY, or - for standard input")
				fs.String("chats", "", "on or off: whether your Bots may use the account in chats, as `integrations "+
					"chats` sets it (default: a new account of your own, a phone you link or yourself at lark, starts "+
					"on, every other off; one connected again keeps its own)")
				jsonFlag(fs)
			},
			run: integrationsConnect,
		},
	}
}

func integrationsDisconnectCommands() []command {
	return []command{
		{
			name: "integrations disconnect", args: "<integration>:<label>", min: 1, max: 1,
			summary: "forget a connected account and its token (owner)",
			flags:   jsonFlag, run: integrationsDisconnect,
		},
	}
}

func reposCommands() []command {
	return []command{
		{
			name: "repos list", summary: "the repositories registered under a name, each with the bot whose chat takes " +
				"its Runs", flags: jsonFlag, run: reposList,
		},
		{
			name: "repos add", args: "<repo>", min: 1, max: 1,
			summary: "register a repository (owner/name or its URL) under a name a Run can use (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("name", "", "the name (default: the last part of its path)")
				fs.String("base", "", "branch worktrees start from when a Run names none")
				fs.String("connection", "", "the label of the host's connected account work on it uses")
				fs.String("ssh-url", "", "clone it over SSH from this address, with the key `hypomnema git ssh-key` "+
					"shows, such as ssh://git@host:222/group/name.git")
				fs.String("ssh-host-key-file", "", "with --ssh-url: the SSH host's keys as `ssh-keyscan -p <port> <host>` "+
					"prints them, in a file or - for standard input; check the fingerprints it prints")
				jsonFlag(fs)
			},
			run: reposAdd,
		},
		{
			name: "repos set", args: "<name>", min: 1, max: 1,
			summary: "change what a registered repository says; a flag given empty clears it (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("base", "", "branch worktrees start from when a Run names none")
				fs.String("connection", "", "the label of the host's connected account work on it uses")
				fs.String("ssh-url", "", "clone it over SSH from this address; empty clones it over HTTPS")
				fs.String("ssh-host-key-file", "", "the SSH host's keys as `ssh-keyscan -p <port> <host>` prints them, "+
					"in a file or - for standard input; check the fingerprints it prints")
				jsonFlag(fs)
			},
			run: reposSet,
		},
		{
			name: "git ssh-key", summary: "the public key nodes clone over SSH with, to add to the git host (owner)",
			flags: jsonFlag, run: gitSSHKey,
		},
		{
			name: "repos rm", args: "<name>", min: 1, max: 1, summary: "forget a registered repository (owner)",
			flags: jsonFlag, run: reposRemove,
		},
	}
}
