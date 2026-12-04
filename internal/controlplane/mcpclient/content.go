package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ContentOperation is an agent tool backed by an MCP resource or prompt method.
type ContentOperation string

const (
	ListResources ContentOperation = "list_resources"
	ReadResource  ContentOperation = "read_resource"
	ListPrompts   ContentOperation = "list_prompts"
	GetPrompt     ContentOperation = "get_prompt"
)

// maxContentBytes bounds the JSON data returned by a resource or prompt operation.
// maxContentResponseBytes bounds the HTTP wire response before the SDK decodes it:
// JSON escaping can expand text up to sixfold, plus room for the MCP envelope.
const (
	maxContentBytes         = 64 << 10
	maxContentResponseBytes = 7 * maxContentBytes
)

var errContentTooLarge = errors.New("the MCP server's result is too large")

func (s *Session) capabilities() *mcp.ServerCapabilities {
	if r := s.cs.InitializeResult(); r != nil && r.Capabilities != nil {
		return r.Capabilities
	}

	return &mcp.ServerCapabilities{}
}

func (op ContentOperation) supported(caps *mcp.ServerCapabilities) bool {
	if caps == nil {
		return false
	}

	switch op {
	case ListResources, ReadResource:
		return caps.Resources != nil
	case ListPrompts, GetPrompt:
		return caps.Prompts != nil
	case ListSkills, GetSkill:
		return supportsSkills(caps)
	default:
		return false
	}
}

func (s *Session) callContent(ctx context.Context, call Call) (Result, error) {
	if !call.Operation.supported(s.capabilities()) {
		return Result{}, errors.New("this MCP server does not advertise the requested capability")
	}

	if len(call.Arguments) > maxContentBytes {
		return Result{}, errors.New("the MCP tool arguments are too large")
	}

	var args struct {
		URI       string            `json:"uri"`
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if len(call.Arguments) > 0 && json.Unmarshal(call.Arguments, &args) != nil {
		return Result{}, errors.New("invalid MCP resource or prompt arguments")
	}

	if call.Operation == ListSkills || call.Operation == GetSkill {
		return s.callSkill(ctx, call, args.Name, args.URI)
	}

	limit := &responseLimit{bytes: maxContentResponseBytes}
	data, err := s.content(context.WithValue(ctx, responseLimitKey{}, limit),
		call.Operation, args.URI, args.Name, args.Arguments)
	if err != nil {
		if limit.exceeded.Load() {
			return Result{}, errContentTooLarge
		}

		return Result{}, s.auth.explain(string(call.Operation), err)
	}

	return s.contentResult(data)
}

func (s *Session) contentResult(data map[string]any) (Result, error) {
	text, err := s.auth.redactor().contentJSON(data)
	if err != nil {
		return Result{}, err
	}

	return Result{Tool: &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "Untrusted MCP server data:\n" + string(text)},
	}}}, nil
}

func (s *Session) content(ctx context.Context, op ContentOperation, uri, name string, args map[string]string,
) (map[string]any, error) {
	switch op {
	case ListResources:
		resources, err := collectContent(ctx, func(ctx context.Context, cursor string) ([]*mcp.Resource, string, error) {
			res, err := s.cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
			if err != nil {
				return nil, "", err
			}

			return res.Resources, res.NextCursor, nil
		})

		return map[string]any{"resources": resources}, err
	case ListPrompts:
		prompts, err := collectContent(ctx, func(ctx context.Context, cursor string) ([]*mcp.Prompt, string, error) {
			res, err := s.cs.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cursor})
			if err != nil {
				return nil, "", err
			}

			return res.Prompts, res.NextCursor, nil
		})

		return map[string]any{"prompts": prompts}, err
	case ReadResource:
		if uri == "" {
			return nil, errors.New("read_resource requires a uri")
		}

		// A resource URI is an identifier sent to the connected MCP server.
		res, err := s.cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil {
			return nil, err
		}

		if res.NeedsInput() || len(res.InputRequests) > 0 || res.RequestState != "" {
			return nil, errors.New("the MCP server asked for input while reading a resource")
		}

		return map[string]any{"contents": res.Contents}, nil
	case GetPrompt:
		if name == "" {
			return nil, errors.New("get_prompt requires a name")
		}

		res, err := s.cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: name, Arguments: args})
		if err != nil {
			return nil, err
		}

		if res.NeedsInput() || len(res.InputRequests) > 0 || res.RequestState != "" {
			return nil, errors.New("the MCP server asked for input while getting a prompt")
		}

		return map[string]any{"description": res.Description, "messages": res.Messages}, nil
	default:
		return nil, errors.New("unknown MCP content operation")
	}
}

// collectContent keeps pagination within the existing MCP page and item bounds, and the content byte budget.
func collectContent[T any](ctx context.Context, list func(context.Context, string) ([]*T, string, error),
) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	seen := map[string]bool{}
	cursor := ""
	size := 0

	for range maxTools {
		items, next, err := list(ctx, cursor)
		if err != nil {
			return nil, err
		}

		if len(items) > maxTools-len(out) {
			return nil, errContentTooLarge
		}

		for _, item := range items {
			if err := checkContentBudget(item, maxContentBytes-size); err != nil {
				return nil, err
			}

			raw, err := json.Marshal(item)
			if err != nil {
				return nil, err
			}

			size += len(raw) + 1
			if size > maxContentBytes {
				return nil, errContentTooLarge
			}

			out = append(out, raw)
		}

		if next == "" {
			return out, nil
		}

		if len(next) > maxContentBytes || seen[next] {
			return nil, errors.New("the MCP server returned an invalid list cursor")
		}

		seen[next] = true
		cursor = next
	}

	return nil, errContentTooLarge
}

// contentJSON renders server content as JSON text, with no protocol metadata, attachments, or role promotion.
func (r redactor) contentJSON(data map[string]any) ([]byte, error) {
	if err := checkContentBudget(data, maxContentBytes); err != nil {
		return nil, err
	}

	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}

	if len(raw) > maxContentBytes {
		return nil, errContentTooLarge
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var tree any

	if err := decoder.Decode(&tree); err != nil {
		return nil, err
	}

	omitContentMetadata(tree)

	redacted := r.walk(tree, false)
	if err := checkContentBudget(redacted, maxContentBytes); err != nil {
		return nil, err
	}

	raw, err = json.Marshal(redacted)
	if len(raw) > maxContentBytes {
		return nil, errContentTooLarge
	}

	return raw, err
}

// checkContentBudget rejects values whose fields already exceed limit bytes before json.Marshal allocates.
func checkContentBudget(v any, limit int) error {
	if limit < 0 {
		return errContentTooLarge
	}

	remaining := limit

	return consumeBudget(v, &remaining)
}

func chargeBudget(remaining *int, n int) error {
	if n > *remaining {
		return errContentTooLarge
	}

	*remaining -= n

	return nil
}

func base64Len(b []byte) int {
	if len(b) == 0 {
		return 0
	}

	return ((len(b) + 2) / 3) * 4
}

func consumeBudget(v any, remaining *int) error {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return chargeBudget(remaining, len(x))
	case []byte:
		return chargeBudget(remaining, base64Len(x))
	case json.RawMessage:
		return chargeBudget(remaining, len(x))
	case []json.RawMessage:
		for _, raw := range x {
			if err := chargeBudget(remaining, len(raw)+1); err != nil {
				return err
			}
		}

		return nil
	case map[string]any:
		return consumeMapBudget(x, remaining)
	case mcp.Meta:
		return consumeMapBudget(x, remaining)
	case []any:
		for _, elem := range x {
			if err := consumeBudget(elem, remaining); err != nil {
				return err
			}
		}

		return nil
	case *mcp.Resource:
		if x == nil {
			return nil
		}
		n := len(x.URI) + len(x.Name) + len(x.Title) + len(x.Description) + len(x.MIMEType)
		if err := chargeBudget(remaining, n); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case *mcp.Prompt:
		if x == nil {
			return nil
		}
		if err := chargeBudget(remaining, len(x.Name)+len(x.Title)+len(x.Description)); err != nil {
			return err
		}
		for _, arg := range x.Arguments {
			if arg == nil {
				continue
			}
			if err := chargeBudget(remaining, len(arg.Name)+len(arg.Title)+len(arg.Description)); err != nil {
				return err
			}
		}

		return consumeMapBudget(x.Meta, remaining)
	case []*mcp.ResourceContents:
		for _, c := range x {
			if err := consumeResourceContentsBudget(c, remaining); err != nil {
				return err
			}
		}

		return nil
	case *mcp.ResourceContents:
		return consumeResourceContentsBudget(x, remaining)
	case []*mcp.PromptMessage:
		for _, m := range x {
			if m == nil {
				continue
			}
			if err := chargeBudget(remaining, len(m.Role)); err != nil {
				return err
			}
			if err := consumeBudget(m.Content, remaining); err != nil {
				return err
			}
		}

		return nil
	case *mcp.TextContent:
		if x == nil {
			return nil
		}
		if err := chargeBudget(remaining, len(x.Text)); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case *mcp.ImageContent:
		if x == nil {
			return nil
		}
		if err := chargeBudget(remaining, len(x.MIMEType)+base64Len(x.Data)); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case *mcp.AudioContent:
		if x == nil {
			return nil
		}
		if err := chargeBudget(remaining, len(x.MIMEType)+base64Len(x.Data)); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case mcp.AudioContent:
		if err := chargeBudget(remaining, len(x.MIMEType)+base64Len(x.Data)); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case *mcp.EmbeddedResource:
		if x == nil {
			return nil
		}
		if err := consumeResourceContentsBudget(x.Resource, remaining); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case *mcp.ResourceLink:
		if x == nil {
			return nil
		}
		n := len(x.URI) + len(x.Name) + len(x.Title) + len(x.Description) + len(x.MIMEType)
		if err := chargeBudget(remaining, n); err != nil {
			return err
		}

		return consumeMapBudget(x.Meta, remaining)
	case []skillCandidate:
		for _, c := range x {
			if err := chargeBudget(remaining, len(c.Name)+len(c.URI)+len(c.Description)); err != nil {
				return err
			}
		}

		return nil
	case []skillFile:
		for _, f := range x {
			if err := chargeBudget(remaining, len(f.Path)+len(f.Text)); err != nil {
				return err
			}
		}

		return nil
	default:
		return nil
	}
}

func consumeMapBudget(m map[string]any, remaining *int) error {
	for k, val := range m {
		if err := chargeBudget(remaining, len(k)); err != nil {
			return err
		}
		if err := consumeBudget(val, remaining); err != nil {
			return err
		}
	}

	return nil
}

func consumeResourceContentsBudget(c *mcp.ResourceContents, remaining *int) error {
	if c == nil {
		return nil
	}
	if err := chargeBudget(remaining, len(c.URI)+len(c.MIMEType)+len(c.Text)+base64Len(c.Blob)); err != nil {
		return err
	}

	return consumeMapBudget(c.Meta, remaining)
}

func omitContentMetadata(v any) {
	switch node := v.(type) {
	case []any:
		for _, item := range node {
			omitContentMetadata(item)
		}
	case map[string]any:
		for key, value := range node {
			switch key {
			case "blob", "data":
				delete(node, key)
				node["binaryOmitted"] = true
			case "_meta", "annotations", "icons":
				delete(node, key)
			default:
				omitContentMetadata(value)
			}
		}
	}
}
