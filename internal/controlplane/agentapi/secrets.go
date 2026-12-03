package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// The vault's secrets for every Bot and worker (issue #1785; the owner's decision of 2026-12-03, which replaces
// docs/decisions/2026-11-10-owner-reads-secret-values.md's "an agent never may"): secret_list names every secret,
// never a value, and secret_read gives one secret's value, to a Bot's pi (the main Bot's too), a worker and the
// owner's own tools. There is no grant per Run or per secret. Each read is recorded before it is answered, with who
// read it and where, and the value is masked from then on wherever the control plane keeps agents' output (the
// control plane's wiring registers it). A Routine's script and the coordinator token have no tools here and get
// none.

// Secrets is how the agent API reaches the vault, which it may not import (issue #66): the control plane's own
// wiring implements it.
type Secrets interface {
	// Names lists the vault's secrets: names and kinds, never a value.
	Names(ctx context.Context) ([]SecretName, error)
	// Read opens one secret, records the read by whom it names, and registers its values to be masked, before it
	// returns them.
	Read(ctx context.Context, name string, by orchestration.SecretReadBy) (map[string]string, error)
	// ChatForms are the strings a chat's pi keeps out of its session file: every form of every value read through
	// the secret tool in that chat, with its placeholder, the longest first.
	ChatForms(ctx context.Context, chatID string) ([]MaskForm, error)
}

// MaskForm is one string a pi's session file keeps out, and what it keeps in its place.
type MaskForm struct {
	Placeholder string
	Text        string
}

// SecretName is a secret as secret_list names it.
type SecretName struct {
	Name string
	Kind string
	// Keys are the names of its values: "value" for a generic secret.
	Keys []string
}

// WithSecrets gives the agents the vault's secrets, and the masker that hides what they read in the tools' answers.
// Without it no agent gets the secrets' tools.
func (s *Server) WithSecrets(v Secrets, mask *secretmask.Masker) *Server {
	s.secrets, s.mask = v, mask

	return s
}

// readsSecrets says whether the agent gets the secrets' tools: every agent with tools, a Bot's pi in any chat, a
// worker and the owner. A Routine's read run, which may not reach outside (no web_fetch, no node_exec), is refused
// them by its own rule (agenttool.ReadRunAllows), as every tool it has no use for.
func (s *Server) readsSecrets(a agent) bool { return s.secrets != nil && a.hasAgentTools() }

func secretTools(s *Server, a agent) []agenttool.BrowserTool {
	if !s.readsSecrets(a) {
		return nil
	}

	readSchema := json.RawMessage(`{"type":"object","properties":{` +
		`"name":{"type":"string","description":"The secret's name, as secret_list gives it."},` +
		`"key":{"type":"string","description":"One value of a secret that holds several (access_token of a ` +
		`token set); leave it out for an API key or a password."}},` +
		`"required":["name"],"additionalProperties":false}`)

	return []agenttool.BrowserTool{
		{
			Name: agenttool.ToolSecretList,
			Description: "List the secrets the owner keeps in the vault: each one's name, kind and the names of its " +
				"values, never a value.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		{
			Name: agenttool.ToolSecretRead,
			Description: "Read one secret's value from the vault, for a key the task needs. The read is recorded " +
				"for the owner and the value is shown as *** in what Hypomnema keeps. To hand it to a command " +
				"without reading it, run `hypomnema secret run <name> --env VAR -- <command>` instead. Never " +
				"paste the value into a message, an issue, a commit, a pull request, a file in a repository or " +
				"your memory.",
			InputSchema: readSchema,
		},
	}
}

// secretCall runs secret_list or secret_read.
func (s *Server) secretCall(w http.ResponseWriter, r *http.Request, a agent, asked agenttool.BrowserCall) {
	if asked.Tool == agenttool.ToolSecretList {
		names, err := s.secrets.Names(r.Context())
		if err != nil {
			s.secretFailed(w, r, err)

			return
		}

		var b strings.Builder

		for _, n := range names {
			b.WriteString(n.Name + " (" + n.Kind + ": " + strings.Join(n.Keys, ", ") + ")\n")
		}

		if len(names) == 0 {
			b.WriteString("The vault holds no secret.\n")
		}

		answerTool(w, b.String(), false)

		return
	}

	var args agenttool.SecretReadArgs
	if len(asked.Arguments) > 0 && json.Unmarshal(asked.Arguments, &args) != nil || args.Name == "" {
		answerTool(w, "Name the secret, as secret_list gives it.", true)

		return
	}

	values, err := s.secrets.Read(r.Context(), args.Name, a.secretReader())
	if err != nil {
		s.secretFailed(w, r, err)

		return
	}

	value, err := pickSecretValue(values, args.Key)
	if err != nil {
		answerTool(w, err.Error(), true)

		return
	}

	answerTool(w, value, false)
}

// pickSecretValue is the value a read asked for: the one named, the only one, or every value as a JSON object.
func pickSecretValue(values map[string]string, key string) (string, error) {
	if key != "" {
		v, ok := values[key]
		if !ok {
			return "", errors.New("this secret has no value named " + key)
		}

		return v, nil
	}

	if v, ok := values["value"]; ok && len(values) == 1 {
		return v, nil
	}

	raw, err := json.Marshal(values)
	if err != nil {
		return "", err
	}

	return string(raw), nil
}

// secretFailed answers a refusal of the vault in words, and any other failure as the agent API's.
func (s *Server) secretFailed(w http.ResponseWriter, r *http.Request, err error) {
	for _, refused := range []error{
		orchestration.ErrNotFound, orchestration.ErrForbidden, orchestration.ErrInvalid, orchestration.ErrUnavailable,
	} {
		if errors.Is(err, refused) {
			answerTool(w, err.Error(), true)

			return
		}
	}

	s.fail(w, r, err)
}

// secretMask answers a Bot's pi which strings its session file keeps out (agenttool.PathSecretMask): the values
// read in its chat, which it read already. Any other agent has no session file on the control plane.
func (s *Server) secretMask(w http.ResponseWriter, r *http.Request) {
	a, err := s.authenticate(r)
	if err != nil {
		refuse(w, http.StatusUnauthorized, err.Error())

		return
	}

	if s.secrets == nil || !a.isBotPi() {
		refuse(w, http.StatusNotFound, "only a Bot's pi keeps a session here")

		return
	}

	forms, err := s.secrets.ChatForms(r.Context(), a.chatID)
	if err != nil {
		s.fail(w, r, err)

		return
	}

	out := agenttool.SecretMask{Forms: make([]agenttool.SecretMaskForm, 0, len(forms))}
	for _, f := range forms {
		out.Forms = append(out.Forms, agenttool.SecretMaskForm{Placeholder: f.Placeholder, Text: f.Text})
	}

	w.Header().Set("Cache-Control", "no-store")
	answer(w, out)
}

// secretReader is who reads a secret, as the record names them.
func (a agent) secretReader() orchestration.SecretReadBy {
	switch {
	case a.dispatchID != "":
		return orchestration.SecretReadBy{
			TokenID: "dispatch " + a.dispatchID, Actor: orchestration.SecretReadByDispatch, Tool: true,
			DispatchID: a.dispatchID,
		}
	case a.bot != "":
		return orchestration.SecretReadBy{
			TokenID: a.name, Actor: orchestration.SecretReadByBot, Tool: true, Bot: a.bot, ChatID: a.chatID,
		}
	default:
		return orchestration.SecretReadBy{TokenID: a.name, Actor: orchestration.SecretReadByOwner, Tool: true}
	}
}

// maskedAnswer holds a tool's answer so that every value an agent read from the vault is masked in it before it is
// sent, as Hermes scrubs a tool's result before the model reads it (agent/tool_dispatch_helpers.py:422): a command
// that printed a key shows ***. secret_read's own answer is the one left whole.
type maskedAnswer struct {
	http.ResponseWriter

	status int
	body   bytes.Buffer
}

func (m *maskedAnswer) WriteHeader(status int) { m.status = status }

func (m *maskedAnswer) Write(b []byte) (int, error) { return m.body.Write(b) }

// flush sends the masked answer.
func (m *maskedAnswer) flush(ctx context.Context, mask *secretmask.Masker, logger *slog.Logger) {
	status := m.status
	if status == 0 {
		status = http.StatusOK
	}

	body := mask.JSON(m.body.Bytes())
	if len(body) != m.body.Len() {
		m.Header().Del("Content-Length")
	}

	m.ResponseWriter.WriteHeader(status)

	if _, err := m.ResponseWriter.Write(body); err != nil {
		logger.DebugContext(ctx, "a tool's answer was not read", slog.String("event", "agentapi.answer_unread"),
			slog.String("error", err.Error()))
	}
}
