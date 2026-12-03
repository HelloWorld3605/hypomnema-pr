package agenttool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The vault's secrets for every Bot and worker (issue #1785; the owner's decision of 2026-12-03): every agent with
// tools lists the vault's secrets by name and reads one by name, each read recorded and its value masked in what the
// control plane keeps. They are tools of the control plane's (agentapi), and a command a script can use:
//
//	hypomnema secret list
//	hypomnema secret get <name> [--key KEY]              the value on standard output, as Coder's
//	                                                     `coder external-auth access-token <provider>` prints its token
//	                                                     (cli/externalauth.go:35-125)
//	hypomnema secret run <name> --env VAR [--key KEY] -- <command> [args...]
//	                                                     the command with the value in its environment only, as GitHub
//	                                                     Actions gives a step `env: X: ${{ secrets.X }}`, Coder a
//	                                                     workspace's secrets (agent/agent.go:1590-1601) and Omnara a
//	                                                     process its `secret_env`
//
// A value is never an argument of a command: another user of the machine could read it in /proc.
const (
	ToolSecretList = "secret_list"
	ToolSecretRead = "secret_read"
)

// PathSecretMask gives a Bot's pi the strings its session file keeps out, each with the placeholder kept in its
// place: every form of every value read through the secret tool in its chat (pi-secret-mask.mts, issue #1785). Only
// a pi's own token, bound to its chat, gets an answer.
const PathSecretMask = "/agent/v1/secrets/mask"

// SecretMask answers PathSecretMask, the longest text first.
type SecretMask struct {
	Forms []SecretMaskForm `json:"forms"`
}

// SecretMaskForm is one string a session file keeps out, and what it keeps in its place.
type SecretMaskForm struct {
	Placeholder string `json:"placeholder"`
	Text        string `json:"text"`
}

// SecretTools are the secrets' tools.
var SecretTools = []string{ToolSecretList, ToolSecretRead}

// SecretUsage is how the secret command is used.
const SecretUsage = "usage: hypomnema secret list | secret get <name> [--key KEY] | " +
	"secret run <name> --env VAR [--key KEY] -- <command> [args...]"

// SecretReadArgs are secret_read's arguments.
type SecretReadArgs struct {
	Name string `json:"name"`
	// Key names one value of a secret of several (a token set's access_token); empty is the generic secret's value.
	Key string `json:"key,omitempty"`
}

// SecretClient runs the secret command over the agent API, with the agent's credential: a Bot's pi's token or the
// owner's (the client's configuration), or a worker's Dispatch key (its environment).
type SecretClient struct {
	URL  string
	Key  string
	HTTP *http.Client
}

// Main runs `secret list`, `secret get` or `secret run` (args after "secret").
func (c SecretClient) Main(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if c.URL == "" || c.Key == "" {
		return fmt.Errorf("the secret command needs the control plane's address and this agent's key (%s and %s)",
			EnvURL, EnvKey)
	}

	if len(args) == 0 {
		return errors.New(SecretUsage)
	}

	switch args[0] {
	case "list":
		if len(args) != 1 {
			return errors.New(SecretUsage)
		}

		text, err := c.call(ctx, ToolSecretList, struct{}{})
		if err != nil {
			return err
		}

		_, err = io.WriteString(stdout, text)

		return err
	case "get":
		read, rest, err := secretArgs(args[1:])
		if err != nil || len(rest) != 0 || read.env != "" {
			return errors.New(SecretUsage)
		}

		value, err := c.call(ctx, ToolSecretRead, read.SecretReadArgs)
		if err != nil {
			return err
		}

		_, err = io.WriteString(stdout, value)

		return err
	case "run":
		read, command, err := secretArgs(args[1:])
		if err != nil || read.env == "" || len(command) == 0 {
			return errors.New(SecretUsage)
		}

		value, err := c.call(ctx, ToolSecretRead, read.SecretReadArgs)
		if err != nil {
			return err
		}

		return runWithSecret(ctx, read.env, value, command, stdin, stdout, stderr)
	default:
		return errors.New(SecretUsage)
	}
}

type secretRequest struct {
	SecretReadArgs
	env string
}

// secretArgs reads `<name> [--key KEY] [--env VAR] [-- command...]`.
func secretArgs(args []string) (secretRequest, []string, error) {
	var (
		out     secretRequest
		command []string
	)

	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			command = args[i+1:]
			i = len(args)
		case (a == "--key" || a == "--env") && i+1 < len(args):
			if a == "--key" {
				out.Key = args[i+1]
			} else {
				out.env = args[i+1]
			}

			i++
		case strings.HasPrefix(a, "--key="):
			out.Key = strings.TrimPrefix(a, "--key=")
		case strings.HasPrefix(a, "--env="):
			out.env = strings.TrimPrefix(a, "--env=")
		case strings.HasPrefix(a, "-") || out.Name != "":
			return out, nil, errors.New(SecretUsage)
		default:
			out.Name = a
		}
	}

	if out.Name == "" || (out.env != "" && !validEnvName(out.env)) {
		return out, nil, errors.New(SecretUsage)
	}

	return out, command, nil
}

// validEnvName says whether name is a POSIX environment variable's name.
func validEnvName(name string) bool {
	for i, r := range name {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}

	return name != ""
}

// runWithSecret runs command with the value in its environment under env, and nowhere else: not in its arguments,
// and not in the agent's key, which the command does not get.
func runWithSecret(ctx context.Context, env, value string, command []string, stdin io.Reader, stdout,
	stderr io.Writer,
) error {
	//nolint:gosec // The agent's own command, run as the agent, as any command it runs.
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	if errors.Is(cmd.Err, exec.ErrNotFound) {
		return fmt.Errorf("%s is not installed or not on PATH", command[0])
	}

	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Env = append(without(os.Environ(), EnvKey, env), env+"="+value)

	err := cmd.Run()

	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &ExitError{Code: exit.ExitCode()}
	}

	return err
}

// secretCallTimeout bounds one call of a secret tool.
const secretCallTimeout = time.Minute

// call runs a secret tool and returns its text, or its refusal as an error.
func (c SecretClient) call(ctx context.Context, tool string, args any) (string, error) {
	rawArgs, err := json.Marshal(args)
	if err != nil {
		return "", err
	}

	body, err := json.Marshal(BrowserCall{Tool: tool, Arguments: rawArgs})
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, secretCallTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.URL, "/")+PathToolsCall,
		bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")

	client := c.HTTP
	if client == nil {
		client = &http.Client{}
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("asking the control plane for %s: %w", tool, err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}

	var answer struct {
		Message string `json:"message"`
		IsError bool   `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}

	if err := json.Unmarshal(raw, &answer); err != nil {
		return "", fmt.Errorf("the control plane answered %s to %s", resp.Status, tool)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s was refused (%s): %s", tool, resp.Status, answer.Message)
	}

	var text strings.Builder

	for _, item := range answer.Content {
		if item.Type == "text" {
			text.WriteString(item.Text)
		}
	}

	if answer.IsError {
		return "", errors.New(text.String())
	}

	return text.String(), nil
}
