// Package workertools is the stdio MCP server a worker's CLI starts from
// --mcp-config (issue #32), as Omnigent's `serve-mcp` bridge
// (omnigent/harnesses/claude_native/bridge.py at cf1021e): Hypomnema's one
// tools server (internal/shared/toolsmcp, which a Bot's pi mounts too, issue
// #492) with a worker's tools. It offers tools of its own, which talk to
// the node daemon only through the bridge directory, and the tools the
// control plane lists for a worker (PathTools, issue #536: the memory's, the
// gateway's, show_artifact and the browser every agent shares) and the
// phone's (issue #417), which it passes on to the control plane;
// generate_image's files are read and written on the node
// (toolsmcp/image.go), and show_artifact's read in the worker's worktree
// (toolsmcp/artifact.go).
//
//   - ask: a question the worker waits for (a `wait` question of the
//     orchestration core). The call blocks until the answer arrives and sends
//     notifications/progress every ProgressEvery, because Claude Code ends a
//     tool call that is silent for 30 min (spike 2,
//     docs/research/2026-11-08-worker-survival-and-long-tool-calls.md).
//   - finish: the worker's final report, called once (Orca's worker_done),
//     optionally with a decision Gate for the owner.
//   - publish_branch: push the GitHub Task branch through the node.
package workertools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/toolsmcp"
)

// Timers.
const (
	ProgressEvery = time.Minute
	pollEvery     = time.Second
)

// Name is the server's name in --mcp-config; the tools are mcp__hypomnema__ask and mcp__hypomnema__finish.
const Name = "hypomnema"

type server struct {
	dir string
	// poll is how often an ask looks for its answer (shorter in tests).
	poll     time.Duration
	progress time.Duration
	// agent reaches the control plane's agent API with the Dispatch's key;
	// nil when the runner gave none.
	agent *toolsmcp.Agent
	// worktree is the folder the worker works in, where show_artifact reads
	// its path.
	worktree string
}

// Serve answers MCP requests on in until it closes.
func Serve(ctx context.Context, in io.Reader, out io.Writer, dir string) error {
	s := &server{dir: dir, poll: pollEvery, progress: ProgressEvery}
	s.agent, s.worktree = agentOf(dir)

	return toolsmcp.Serve(ctx, in, out, s.config())
}

// agentOf is the agent API of the Dispatch whose bridge directory dir is, or
// nil when the runner gave none: the worker then has no browser; and the
// worker's worktree.
func agentOf(dir string) (*toolsmcp.Agent, string) {
	agent, ok, err := bridge.AgentOf(dir)
	if err != nil || !ok {
		return nil, ""
	}

	return toolsmcp.NewAgent(agent.URL, agent.Key), agent.Worktree
}

// config is the worker's tools: ask and finish, and with the agent API those
// the control plane lists, its own and the phone's.
func (s *server) config() toolsmcp.Config {
	return toolsmcp.Config{
		Name: Name,
		List: func(ctx context.Context) ([]map[string]any, error) {
			listed := tools()
			if !bridge.QuestionPartsEnabled(s.dir) {
				listed = oneQuestionTools()
			}

			if bridge.PublishEnabled(s.dir) {
				listed = append(listed, map[string]any{
					"name":        "publish_branch",
					"description": "Push the committed GitHub Task branch to the Run's repository. The node records the pushed head; it never force-pushes.",
					"inputSchema": map[string]any{"type": "object", "additionalProperties": false},
				})
			}
			if s.agent == nil {
				return listed, nil
			}

			own, err := s.agent.Tools(ctx, agenttool.PathTools)
			device, deviceErr := s.agent.Tools(ctx, agenttool.PathDeviceTools)

			return append(append(listed, own...), device...), errors.Join(err, deviceErr)
		},
		Call: s.call,
	}
}

func tools() []map[string]any {
	return []map[string]any{
		{
			"name": "ask",
			"description": "Ask the owner (or the coordinator) a question and wait for the answer. " +
				"Use it instead of guessing when a decision is not yours to make. It can take hours.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"questions": questionsSchema("The questions, " + questionsHelp),
					"to":        map[string]any{"type": "string", "enum": []string{"owner", "coordinator"}, "default": "owner"},
				},
				"required": []string{"questions"},
			},
		},
		{
			"name": "finish",
			"description": "Report the end of your task, exactly once, then end your turn. " +
				"Give a short summary and the evidence (the pull request). With a gate, the owner decides before work goes on.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"summary": map[string]any{"type": "string"},
					"evidence": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"kind": map[string]any{"type": "string", "description": "pull_request, commit or ci_run"},
								"ref":  map[string]any{"type": "string", "description": "the pull request's URL, a SHA or another URL"},
							},
							"required": []string{"kind", "ref"},
						},
					},
					"gate": map[string]any{
						"type": "object",
						"description": "A decision the owner must make before the task can go on, such as a choice between designs. " +
							"He reads it on its own, without your report.",
						"properties": map[string]any{
							"questions": questionsSchema("The decisions, " + questionsHelp),
						},
						"required": []string{"questions"},
					},
				},
				"required": []string{"summary"},
			},
		},
	}
}

// oneQuestionTools are ask and finish as a control plane before issue #1219
// takes them: one question, its options a label or {label, allows_text}. A
// node offers them when the control plane that sent the Dispatch does not say
// it keeps several decisions (Offer.QuestionParts), so no decision or
// description is lost there; as MCP's initialize, a party offers only what
// the other said it supports.
func oneQuestionTools() []map[string]any {
	options := map[string]any{
		"type": "array",
		"items": map[string]any{"anyOf": []any{
			map[string]any{"type": "string"},
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"label":       map[string]any{"type": "string"},
					"allows_text": map[string]any{"type": "boolean"},
				},
				"required": []string{"label"},
			},
		}},
	}
	optionsWith := func(description string) map[string]any {
		out := maps.Clone(options)
		out["description"] = description

		return out
	}
	help := "An option is its label, or {label, allows_text} when the answer may add text to it " +
		"(such as \"Change first\", with what to change). At most 9: a last option \"Other\", with text, is added."

	out := tools()
	out[0]["inputSchema"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"question": map[string]any{"type": "string", "description": "The question, with what is needed to answer it."},
			"options":  optionsWith("Choices to pick from; leave empty for a free answer. " + help),
			"to":       map[string]any{"type": "string", "enum": []string{"owner", "coordinator"}, "default": "owner"},
		},
		"required": []string{"question"},
	}
	finish, _ := out[1]["inputSchema"].(map[string]any)
	properties, _ := finish["properties"].(map[string]any)
	properties["gate"] = map[string]any{
		"type":        "object",
		"description": "A decision the owner must make before the task can go on, such as a choice between designs.",
		"properties": map[string]any{
			"question": map[string]any{"type": "string"},
			"options":  optionsWith("Choices to pick from. " + help),
		},
		"required": []string{"question"},
	}

	return out
}

func (s *server) call(ctx context.Context, c toolsmcp.Call) (any, error) {
	switch c.Name {
	case "ask":
		return s.ask(ctx, c.Arguments, c.Progress)
	case "finish":
		return s.finish(c.Arguments)
	case "publish_branch":
		return s.publishBranch(ctx)
	default:
		// The phone's tools are named device_* (issue #417) and video_* (issue #817); generate_image's files are read and written here
		// (issue #492), show_artifact's read here (issue #536); any other tool is one the control plane lists for the worker (issue #536): it knows which
		// it offers.
		// A screenshot asked with save_to is written in the worktree (issue #1059).
		if path, within, ok := toolsmcp.ShotRoute(c.Name); ok && s.agent != nil {
			dir, err := s.workFolder()
			if err != nil {
				return nil, err
			}

			return s.agent.ShotCall(ctx, path, within, c.Name, c.Arguments, dir)
		}

		if s.agent != nil && devicetool.Routed(c.Name) {
			return s.agent.ToolCall(ctx, agenttool.PathDeviceCall, toolsmcp.DeviceCallTimeout, c.Name, c.Arguments)
		}

		if s.agent != nil && c.Name == agenttool.ToolGenerateImage {
			return s.agent.ImageCall(ctx, c.Arguments, toolsmcp.Images{Path: agenttool.PathToolsCall})
		}

		// The speech tools' recording is read here and their speech saved here (issue #723).
		if s.agent != nil && c.Name == agenttool.ToolAudioTranscribe {
			return s.agent.TranscribeCall(ctx, c.Arguments, toolsmcp.Audio{Path: agenttool.PathToolsCall})
		}

		if s.agent != nil && c.Name == agenttool.ToolAudioSpeak {
			return s.agent.SpeakCall(ctx, c.Arguments, toolsmcp.Audio{Path: agenttool.PathToolsCall})
		}

		if s.agent != nil && c.Name == agenttool.ToolShowArtifact {
			dir, err := s.workFolder()
			if err != nil {
				return nil, err
			}

			return s.agent.ArtifactCall(ctx, agenttool.PathToolsCall, c.Arguments, dir)
		}

		// A command on a node is read again when the control plane restarts while it runs (issue #1060).
		if s.agent != nil && agenttool.NodeRereadable(c.Name) {
			return s.agent.NodeCall(ctx, agenttool.PathToolsCall, c.Name, c.Arguments)
		}

		if s.agent != nil {
			return s.agent.ToolCall(ctx, agenttool.PathToolsCall, toolsmcp.CallTimeout, c.Name, c.Arguments)
		}

		return nil, fmt.Errorf("unknown tool %q", c.Name)
	}
}

func (s *server) publishBranch(ctx context.Context) (any, error) {
	if !bridge.PublishEnabled(s.dir) {
		return nil, errors.New("publish_branch is not available for this Task")
	}
	id, err := bridge.RequestPublish(s.dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	poll := time.NewTicker(s.poll)
	defer poll.Stop()
	for {
		result, done, err := bridge.Published(s.dir, id)
		if err != nil {
			return nil, err
		}
		if done {
			return toolsmcp.Text(result.Message, result.Failed), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-poll.C:
		}
	}
}

// workFolder is where show_artifact reads the path it names: the worktree
// the runner named beside the agent API.
func (s *server) workFolder() (string, error) {
	if s.worktree == "" {
		return "", errors.New("the runner named no worktree for this worker")
	}

	return s.worktree, nil
}

// questionsHelp says how a question stands on its own (issue #1219,
// decisions 1-3), after Codex's request_user_input ("Questions to show the
// user. Prefer 1 and do not exceed 3", a header, "Single-sentence prompt";
// codex-rs/core/src/tools/handlers/request_user_input_spec.rs:39-72) and
// Gemini CLI's ask_user (each option's description, "to help the user
// understand the implications of their choice"; packages/core/src/prompts/snippets.ts:633).
const questionsHelp = "one decision each, at most 3, each understood without your report: " +
	"name the case it is about."

// optionsHelp says what an option carries (issues #714 and #1219): its
// description after Codex's ("One short sentence explaining impact/tradeoff if
// selected", request_user_input_spec.rs:20-27), the recommended one first
// after Codex's and opencode's ("make that the first option in the list and
// add "(Recommended)" at the end of the label",
// packages/core/src/tool/plugin/question.ts:21), the reference it is learned
// from after this repository's "From" rule (AGENTS.md, "Do not invent logic").
const optionsHelp = "Each option is {label, description}: the description says in one sentence what changes if " +
	"it is chosen and which reference it is learned from, or that none does. Put the one you recommend first and " +
	"end its label with \" (Recommended)\". allows_text: true lets the answer add text to it (such as \"Change " +
	"first\", with what to change). At most 9: a last option \"Other\", with text, is added."

// questionsSchema is the schema of a question's decisions, each with a
// header, its text and options.
func questionsSchema(description string) map[string]any {
	return map[string]any{
		"type":     "array",
		"minItems": 1,
		"maxItems": maxQuestions,
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"header": map[string]any{
					"type":        "string",
					"description": fmt.Sprintf("A short title of the decision, at most %d characters.", maxHeader),
				},
				"question": map[string]any{"type": "string", "description": "The decision, with what is needed to make it."},
				"options":  optionsSchema("Choices to pick from; leave empty for a free answer. " + optionsHelp),
			},
			"required": []string{"header", "question"},
		},
		"description": description,
	}
}

// optionsSchema is the schema of a question's options: a label with its
// description, and allows_text. A plain string, which workers sent before
// issue #714, and an option without a description, sent before issue #1219,
// are still accepted, but not offered.
func optionsSchema(description string) map[string]any {
	return map[string]any{
		"type": "array",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"label":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"allows_text": map[string]any{"type": "boolean"},
			},
			"required": []string{"label", "description"},
		},
		"description": description,
	}
}

// option is one choice as the worker gives it: a label, or a label with
// allows_text.
type option nodeproto.Option

func (o *option) UnmarshalJSON(b []byte) error {
	var label string
	if err := json.Unmarshal(b, &label); err == nil {
		*o = option{Label: label}

		return nil
	}

	var full nodeproto.Option
	if err := json.Unmarshal(b, &full); err != nil {
		return fmt.Errorf("an option is {label, description, allows_text}: %w", err)
	}

	*o = option(full)

	return nil
}

// otherLabel is the last option of every question with options, which takes
// text: Omnara adds "Other" with AllowsText to every question
// (interaction_tools.go:66-72).
const otherLabel = "Other"

// maxOptions is the control plane's MaxOptions, "Other" included.
const maxOptions = nodeproto.MaxOptions

// options keeps the options that have a label, each with its AllowsText, and
// ends them with "Other", which takes text (issue #714, decision 8): added
// when the worker gave none, moved last and made to take text when it gave
// one. A question with more options than fit beside "Other" is refused, so
// the worker cuts one, rather than one of them, or "Other", being dropped.
func options(given []option) ([]nodeproto.Option, error) {
	out := make([]nodeproto.Option, 0, len(given)+1)

	for _, o := range given {
		if o.Label = strings.TrimSpace(o.Label); o.Label != "" && !strings.EqualFold(o.Label, otherLabel) {
			o.Description = strings.TrimSpace(o.Description)
			out = append(out, nodeproto.Option(o))
		}
	}

	if len(out) == 0 {
		return nil, nil
	}

	if len(out) > maxOptions-1 {
		return nil, fmt.Errorf("a question offers at most %d options, then \"Other\" with text; give fewer",
			maxOptions-1)
	}

	return append(out, nodeproto.Option{Label: otherLabel, AllowsText: true}), nil
}

// maxQuestions and maxHeader are the control plane's MaxMoreQuestions + 1
// and MaxQuestionHeader (issue #1219).
const (
	maxQuestions = nodeproto.MaxMoreQuestions + 1
	maxHeader    = nodeproto.MaxQuestionHeader
)

// question is one decision as the worker gives it, as Codex's
// request_user_input question {header, question, options} without its id,
// since the answers come back in the same order.
type question struct {
	Header   string   `json:"header"`
	Question string   `json:"question"`
	Options  []option `json:"options"`
}

// asked is what `ask` and `finish`'s gate take, the same shape (issue #1219):
// the decisions, or one question with its options as before issue #1219,
// which a worker may still send.
type asked struct {
	Questions []question `json:"questions"`
	Question  string     `json:"question"`
	Options   []option   `json:"options"`
}

// given reports whether a question was given at all.
func (a asked) given() bool {
	return len(a.Questions) > 0 || strings.TrimSpace(a.Question) != ""
}

// ask is the question for the control plane: its first decision, then the
// more. Each decision needs a header in the new shape, and options end with
// "Other". For a control plane that keeps one question only (parts false),
// several decisions are refused and a header or descriptions are written
// into the question's text, so none is lost there.
func (a asked) ask(to string, parts bool) (nodeproto.Ask, error) {
	if len(a.Questions) == 0 {
		opts, err := options(a.Options)
		if err != nil {
			return nodeproto.Ask{}, err
		}

		return fitting(nodeproto.Ask{Text: strings.TrimSpace(a.Question), Options: opts, To: to}, parts)
	}

	if !parts && len(a.Questions) > 1 {
		return nodeproto.Ask{}, errors.New("this control plane takes one question at a time: " +
			"ask the first decision, then the next after its answer")
	}

	if len(a.Questions) > maxQuestions {
		return nodeproto.Ask{}, fmt.Errorf("ask at most %d decisions at once; ask the rest after the answer", maxQuestions)
	}

	out := nodeproto.Ask{To: to}

	for i, q := range a.Questions {
		header, text := strings.TrimSpace(q.Header), strings.TrimSpace(q.Question)

		switch {
		case text == "":
			return nodeproto.Ask{}, fmt.Errorf("question %d needs its question", i+1)
		case header == "" || utf8.RuneCountInString(header) > maxHeader:
			return nodeproto.Ask{}, fmt.Errorf("question %d needs a header of at most %d characters", i+1, maxHeader)
		}

		opts, err := options(q.Options)
		if err != nil {
			return nodeproto.Ask{}, fmt.Errorf("question %d: %w", i+1, err)
		}

		if i == 0 {
			out.Header, out.Text, out.Options = header, text, opts

			continue
		}

		out.More = append(out.More, nodeproto.Part{Header: header, Text: text, Options: opts})
	}

	return fitting(out, parts)
}

// fitting is the question as the control plane is sent it, written into one
// question's text for a control plane that keeps one (parts false), once its
// texts fit the control plane's bounds, counted in characters as it counts
// them (nodeproto.MaxQuestionText, issue #1518). A longer one is refused here,
// saying the bound, so the worker shortens or splits it at once, rather than
// waiting while the control plane refuses it (Omnara checks the ask_question
// tool's input with the parser its store uses, internal/harness/tools/
// interaction_tools.go:26-28 at 2ef7f95).
func fitting(a nodeproto.Ask, parts bool) (nodeproto.Ask, error) {
	decisions := append([]nodeproto.Part{{Header: a.Header, Text: a.Text, Options: a.Options}}, a.More...)

	for i, p := range decisions {
		which := "the question"
		if len(decisions) > 1 {
			which = fmt.Sprintf("question %d", i+1)
		}

		if err := fits(which+"'s text", p.Text); err != nil {
			return nodeproto.Ask{}, err
		}

		for _, o := range p.Options {
			if err := fits(fmt.Sprintf("%s: the description of option %q", which, o.Label), o.Description); err != nil {
				return nodeproto.Ask{}, err
			}
		}
	}

	if parts {
		return a, nil
	}

	one := a.OneQuestion()
	if err := fits("the question, with its header and options' descriptions written into it for this control plane,",
		one.Text); err != nil {
		return nodeproto.Ask{}, err
	}

	return one, nil
}

// fits says what is too long, by how much, and what to do instead.
func fits(what, text string) error {
	n := utf8.RuneCountInString(strings.TrimSpace(text))
	if n <= nodeproto.MaxQuestionText {
		return nil
	}

	return fmt.Errorf("%s has %d characters, and a question's text is at most %d characters: shorten it, "+
		"split it into several questions, or put the long part (a script, a log, a list) in a file and give its path",
		what, n, nodeproto.MaxQuestionText)
}

func (s *server) ask(ctx context.Context, raw json.RawMessage, report func(n int, message string),
) (map[string]any, error) {
	var a struct {
		asked

		To string `json:"to"`
	}

	if err := json.Unmarshal(raw, &a); err != nil || !a.given() {
		return nil, errors.New("ask needs a question")
	}

	if a.To == "" {
		a.To = "owner"
	}

	question, err := a.ask(a.To, bridge.QuestionPartsEnabled(s.dir))
	if err != nil {
		return nil, err
	}

	seq, err := bridge.Ask(s.dir, question)
	if err != nil {
		return nil, fmt.Errorf("recording the question: %w", err)
	}

	hold, held := bridge.AskHold(s.dir)

	var holdC <-chan time.Time
	if held {
		timer := time.NewTimer(hold)
		defer timer.Stop()

		holdC = timer.C
	}

	poll := time.NewTicker(s.poll)
	defer poll.Stop()

	progress := time.NewTicker(s.progress)
	defer progress.Stop()

	waited := 0

	for {
		if held {
			if bridge.Withdrawn(s.dir, seq) {
				return toolsmcp.Text("The question was withdrawn.", true), nil
			}

			if bridge.Detached(s.dir, seq) {
				return toolsmcp.Text(deferredAskResult(s.dir, seq), false), nil
			}
		}

		// A read that fails (the answer being renamed into place on Windows)
		// is tried again on the next poll.
		answer, ok, err := bridge.Answered(s.dir, seq)
		if err == nil && ok {
			return toolsmcp.Text("The answer: "+answer, false), nil
		}

		// A question the control plane refused for good is never answered: the ask ends with its reason, as
		// Orca rejects a waiting call with the error its server answered (src/main/computer/sidecar-transport/
		// sidecar-client.ts:263-273 at 4f37295). A lost connection is not a refusal: the node sends it again.
		if reason, refused := bridge.Refused(s.dir, seq); refused {
			return toolsmcp.Text(Refusal(reason), true), nil
		}

		select {
		case <-holdC:
			return s.detachAsk(seq), nil
		case <-ctx.Done():
			if held {
				// For native agy workers (issue #2058), agy canceling the MCP call itself (the 5 s cancel
				// margin before its 180 s limit) must not withdraw the question: leave it open for late
				// delivery unless the Dispatch itself already withdrew it.
				return s.detachAsk(seq), nil
			}

			// The node never sends a withdrawn question, and takes one still queued out of its outbox (issue
			// #1553, Q4; the owner's rule on that issue).
			_ = bridge.Withdraw(s.dir, seq)

			return toolsmcp.Text("The question was withdrawn.", true), nil
		case <-progress.C:
			waited++

			report(waited, fmt.Sprintf("waiting for the answer (%d min)", waited))
		case <-poll.C:
		}
	}
}

// detachAsk settles a held agy ask call at the hold limit or on client cancellation: if an answer, refusal, or
// Dispatch withdrawal landed at the boundary it returns that; otherwise it marks the question detached without
// withdrawing it so the runner delivers the answer in the next session/prompt (issue #2058; omp host.ts:56-58,629).
func (s *server) detachAsk(seq int) map[string]any {
	if bridge.Withdrawn(s.dir, seq) {
		return toolsmcp.Text("The question was withdrawn.", true)
	}

	if answer, ok, err := bridge.Answered(s.dir, seq); err == nil && ok {
		return toolsmcp.Text("The answer: "+answer, false)
	}

	if reason, refused := bridge.Refused(s.dir, seq); refused {
		return toolsmcp.Text(Refusal(reason), true)
	}

	_ = bridge.Detach(s.dir, seq)

	return toolsmcp.Text(deferredAskResult(s.dir, seq), false)
}

// deferredAskResult is returned to a native agy worker when ask reaches the 165 s hold limit ahead of agy's 180 s
// MCP tool timeout (issue #2058; adapted from omp packages/ai/src/providers/antigravity-cli/host.ts:629).
func deferredAskResult(dir string, seq int) string {
	id := "ask_" + strconv.Itoa(seq)
	if qid, ok := bridge.Marked(dir, seq, "question"); ok && strings.TrimSpace(qid) != "" {
		id = strings.TrimSpace(qid)
	}

	//nolint:misspell // omp's own wording (host.ts:629)
	return "Tool transport cancelled before the deadline while the host keeps question " + id +
		" open; the actual answer will follow in a later message. Do not repeat the ask call; " +
		"end your turn and wait for the answer."
}

// Refusal is what an ask the control plane refused returns: its reason, and
// that nothing waits for an answer, so the worker asks again, changed as the
// reason says.
func Refusal(reason string) string {
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "no reason given"
	}

	return "The question was refused and not asked (" + reason + "). " +
		"Nobody will answer it: ask again, changed as the reason says."
}

func (s *server) finish(raw json.RawMessage) (map[string]any, error) {
	final, err := ParseFinish(raw, bridge.QuestionPartsEnabled(s.dir))
	if err != nil {
		return nil, err
	}

	if err := bridge.Finish(s.dir, final); err != nil {
		return nil, fmt.Errorf("recording the final report: %w", err)
	}

	return toolsmcp.Text("Recorded. End your turn now, without calling more tools.", false), nil
}

// ParseFinish validates the finish tool arguments for delivery or recovery;
// parts says the control plane keeps several decisions (Offer.QuestionParts).
func ParseFinish(raw json.RawMessage, parts bool) (bridge.Final, error) {
	var f struct {
		Summary  string               `json:"summary"`
		Evidence []nodeproto.Evidence `json:"evidence"`
		Gate     *asked               `json:"gate"`
	}

	if err := json.Unmarshal(raw, &f); err != nil || strings.TrimSpace(f.Summary) == "" {
		return bridge.Final{}, errors.New("finish needs a summary")
	}

	final := bridge.Final{Summary: f.Summary, Evidence: f.Evidence}
	if f.Gate != nil && f.Gate.given() {
		gate, err := f.Gate.ask("owner", parts)
		if err != nil {
			return bridge.Final{}, err
		}

		final.Gate = &gate
	}

	return final, nil
}
