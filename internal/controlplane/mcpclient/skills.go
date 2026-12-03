package mcpclient

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ListSkills ContentOperation = "list_skills"
	GetSkill   ContentOperation = "get_skill"

	// A skill tool uses the existing content budget. On the wire, one file can
	// expand up to sixfold when JSON-escaped, plus room for the MCP envelope.
	maxSkillResponseBytes = 7 * maxContentBytes
)

// skillResponseLimitKey limits the response before the SDK decodes it. It is
// set only on requests made for the Skills extension.
type skillResponseLimitKey struct{}

func supportsSkills(caps *mcp.ServerCapabilities) bool {
	settings, ok := caps.Extensions[skills.ExtensionID].(map[string]any)

	return ok && settings != nil && caps.Resources != nil
}

type skillCandidate struct {
	Name        string `json:"name"`
	URI         string `json:"uri"`
	Description string `json:"description"`
}

type skillFile struct {
	Path          string `json:"path"`
	Text          string `json:"text,omitempty"`
	BinaryOmitted bool   `json:"binaryOmitted,omitempty"`
}

func (s *Session) callSkill(ctx context.Context, call Call, name, uri string) (Result, error) {
	ctx = context.WithValue(ctx, skillResponseLimitKey{}, true)
	diagnostics := make(map[string]int)
	var data map[string]any
	var err error

	if call.Operation == ListSkills {
		var catalog []skillCandidate
		catalog, err = s.skillCatalog(ctx, call.ConnectionLabel, diagnostics)
		data = map[string]any{"candidates": catalog}
	} else {
		data, err = s.getSkill(ctx, call.ConnectionLabel, name, uri, diagnostics)
	}

	var result Result
	if err == nil {
		result, err = s.contentResult(data)
	}
	result.SkillDiagnostics = diagnostics

	return result, err
}

// skillCatalog exposes metadata only. As in the SDK and OpenCode, listing
// does not load any skill instructions or supporting files.
func (s *Session) skillCatalog(ctx context.Context, label string, diagnostics map[string]int,
) ([]skillCandidate, error) {
	candidates := []skillCandidate{}
	counts := make(map[string]int)
	seen := make(map[string]int)
	cursors := make(map[string]bool)
	cursor := ""
	entries := 0
	size := 0

	for range maxTools {
		page, err := skills.ListPage(ctx, s.cs, &skills.ListSkillsParams{Cursor: cursor},
			&skills.ListOptions{SkipInvalidSkills: true})
		if err != nil {
			return nil, errors.New("the MCP skill catalog could not be read")
		}

		entries += len(page.Skills) + len(page.InvalidSkills)
		if entries > maxTools {
			return nil, errContentTooLarge
		}

		for _, invalid := range page.InvalidSkills {
			diagnostics["invalid skill manifest"]++
			seen[invalid.URI]++
			size += len(invalid.URI)
		}

		for _, entry := range page.Skills {
			seen[entry.URI]++
			size += len(entry.URI)
			if err := checkSkillBudget(entry); err != nil {
				diagnostics[err.Error()]++

				continue
			}

			candidate := candidateOf(label, entry)
			size += len(candidate.Name) + len(candidate.Description)
			counts[candidate.Name]++
			candidates = append(candidates, candidate)
		}

		size += len(page.NextCursor)
		if size > maxContentBytes {
			return nil, errContentTooLarge
		}

		if page.NextCursor == "" {
			return distinctCandidates(candidates, counts, seen, diagnostics), nil
		}

		cursor = page.NextCursor
		if cursors[cursor] {
			return nil, errors.New("the MCP server returned an invalid skills cursor")
		}
		cursors[cursor] = true
	}

	return nil, errContentTooLarge
}

func candidateOf(label string, skill *skills.Skill) skillCandidate {
	return skillCandidate{
		Name: label + ":" + skill.Frontmatter.Name(), URI: skill.URI, Description: skill.Frontmatter.Description(),
	}
}

func distinctCandidates(candidates []skillCandidate, counts, seen, diagnostics map[string]int) []skillCandidate {
	out := candidates[:0]
	for _, candidate := range candidates {
		if seen[candidate.URI] > 1 {
			diagnostics["duplicate skill URI"]++

			continue
		}

		if counts[candidate.Name] > 1 {
			candidate.Name += fmt.Sprintf("@%x", sha256.Sum256([]byte(candidate.URI)))
		}
		out = append(out, candidate)
	}

	return out
}

func (s *Session) getSkill(ctx context.Context, label, name, uri string, diagnostics map[string]int,
) (map[string]any, error) {
	if (name == "") == (uri == "") {
		return nil, errors.New("get_skill requires exactly one skill name or SKILL.md URI")
	}

	if name != "" {
		catalog, err := s.skillCatalog(ctx, label, diagnostics)
		if err != nil {
			return nil, err
		}
		for _, candidate := range catalog {
			if candidate.Name == name {
				uri = candidate.URI

				break
			}
		}
		if uri == "" {
			return nil, errors.New("no candidate skill has that name on this MCP connection")
		}
	}

	root, err := url.Parse(uri)
	if err != nil || !root.IsAbs() || root.Opaque != "" || root.User != nil ||
		root.ForceQuery || root.RawQuery != "" || strings.Contains(uri, "#") || !strings.HasSuffix(root.Path, "/SKILL.md") {
		return nil, errors.New("get_skill requires an absolute SKILL.md resource URI")
	}

	entry, err := skills.Get(ctx, s.cs, &skills.GetSkillParams{URI: uri})
	if err != nil {
		diagnostics["invalid or unavailable skill manifest"]++

		return nil, errors.New("the MCP skill manifest is invalid or unavailable")
	}

	body, files, err := s.verifiedSkill(ctx, entry.Skill, strings.TrimSuffix(root.Path, "SKILL.md"))
	if err != nil {
		// Verification errors are fixed reasons. In particular, never log the SDK's URI or YAML errors.
		diagnostics[err.Error()]++

		return nil, err
	}

	candidate := candidateOf(label, entry.Skill)
	if name != "" {
		candidate.Name = name
	}

	return map[string]any{"skill": candidate, "body": body, "files": files}, nil
}

func checkSkillBudget(entry *skills.Skill) error {
	files, static := entry.Resources.List()
	if !static {
		return errors.New("skill has no static digests")
	}

	if len(files) > skills.BaselineLimits().MaxResourcesPerSkill {
		return errors.New("skill has too many files")
	}

	var size int64
	for _, file := range files {
		if file.Size > maxContentBytes-size {
			return errors.New("skill is too large")
		}
		size += file.Size
	}

	return nil
}

// verifiedSkill reads the complete bundle on an explicit get. The frontmatter
// is compared by the SDK and only the body and supporting text are returned.
// No file is placed in a runtime's skill search path or made executable.
func (s *Session) verifiedSkill(ctx context.Context, entry *skills.Skill, root string) (string, []skillFile, error) {
	if err := checkSkillBudget(entry); err != nil {
		return "", nil, err
	}

	manifest, _ := entry.Resources.List()
	files := make([]skillFile, 0, len(manifest)-1)
	seen := make(map[string]bool, len(manifest))
	var body string

	for _, ref := range manifest {
		uri, err := url.Parse(ref.URI)
		if err != nil {
			return "", nil, errors.New("invalid skill file URI")
		}

		path := strings.TrimPrefix(uri.Path, root)
		if seen[path] || (path == "SKILL.md" && ref.URI != entry.URI) {
			return "", nil, errors.New("duplicate skill path")
		}
		seen[path] = true

		text, binary, err := s.verifiedSkillFile(ctx, entry, ref)
		if err != nil {
			return "", nil, err
		}

		if ref.URI == entry.URI {
			if binary || !utf8.ValidString(text) || skills.VerifySkillMD(entry, []byte(text)) != nil {
				return "", nil, errors.New("skill frontmatter verification failed")
			}

			// Match the SDK's frontmatter delimiter handling, including CRLF.
			normalized := strings.ReplaceAll(text, "\r\n", "\n")
			_, body, _ = strings.Cut(normalized[4:], "\n---\n")

			continue
		}

		files = append(files, skillFile{Path: path, Text: text, BinaryOmitted: binary})
	}

	return body, files, nil
}

func (s *Session) verifiedSkillFile(ctx context.Context, entry *skills.Skill, ref *skills.Resource,
) (string, bool, error) {
	// The URI is sent only as a resource identifier to the originating MCP
	// session. It is never an HTTP destination.
	res, err := s.cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: ref.URI})
	if err != nil || res == nil {
		return "", false, errors.New("skill file could not be read")
	}
	if res.NeedsInput() || len(res.InputRequests) != 0 || res.RequestState != "" {
		return "", false, errors.New("MCP server requested input for a skill file")
	}
	if len(res.Contents) != 1 || res.Contents[0] == nil || res.Contents[0].URI != ref.URI {
		return "", false, errors.New("MCP server returned a different or ambiguous skill file")
	}

	file := res.Contents[0]
	content := file.Blob
	if content == nil {
		if len(file.Text) > maxContentBytes {
			return "", false, errors.New("skill file is too large")
		}
		content = []byte(file.Text)
	}
	if len(content) > maxContentBytes || int64(len(content)) != ref.Size {
		return "", false, errors.New("skill file size mismatch")
	}
	if err := skills.VerifyResource(entry, ref.URI, content); err != nil {
		return "", false, errors.New("skill file digest mismatch")
	}
	if file.Blob != nil {
		return "", true, nil
	}

	return file.Text, false, nil
}
