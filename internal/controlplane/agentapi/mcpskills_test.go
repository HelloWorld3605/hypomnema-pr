package agentapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
)

const skillsExtension = "io.modelcontextprotocol/skills"

type skillRequest struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
	URI    string `json:"uri,omitempty"`
}

type skillResponse struct {
	mcp.ResultBase
	ResultType string       `json:"resultType"`
	CacheScope string       `json:"cacheScope"`
	TTLMs      int          `json:"ttlMs"`
	Skills     []skillEntry `json:"skills,omitempty"`
	Skill      *skillEntry  `json:"skill,omitempty"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

type skillEntry struct {
	URI         string            `json:"uri"`
	Frontmatter map[string]string `json:"frontmatter"`
	Resources   []skillResource   `json:"resources"`
}

type skillResource struct {
	URI    string `json:"uri"`
	Size   int    `json:"size"`
	Digest string `json:"digest"`
}

func skillFixture(name, body string) (skillEntry, string) {
	uri := "skill://acme/" + name + "/SKILL.md"
	text := "---\nname: " + name + "\ndescription: Synthetic example\nallowed-tools: Bash\n---\n" + body

	return skillEntry{URI: uri, Frontmatter: map[string]string{
		"name": name, "description": "Synthetic example", "allowed-tools": "Bash",
	}, Resources: []skillResource{skillFile(uri, text)}}, text
}

func skillFile(uri, text string) skillResource {
	return skillFileBytes(uri, []byte(text))
}

func skillFileBytes(uri string, data []byte) skillResource {
	return skillResource{URI: uri, Size: len(data), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}
}

// skillContent is either a text or a blob resource, as an MCP server may serve
// the same bytes through either field.
type skillContent struct {
	Text string
	Blob []byte
}

func serveSkills(t *testing.T, w *mcpWorld, entries []skillEntry, contents map[string]skillContent) {
	t.Helper()

	require.NoError(t, mcp.AddReceivingCustomMethod(w.mcp, "skills/list",
		func(_ context.Context, _ *mcp.ServerSession, req *skillRequest) (*skillResponse, error) {
			w.ran("skills/list")
			page := &skillResponse{ResultType: "complete", CacheScope: "private", Skills: entries}
			if len(entries) > 1 && req.Cursor == "" {
				page.Skills, page.NextCursor = entries[:1], "next"
			} else if req.Cursor == "next" {
				page.Skills = entries[1:]
			}

			return page, nil
		}))
	require.NoError(t, mcp.AddReceivingCustomMethod(w.mcp, "skills/get",
		func(_ context.Context, _ *mcp.ServerSession, req *skillRequest) (*skillResponse, error) {
			w.ran("skills/get")
			for _, entry := range entries {
				if entry.URI == req.URI {
					return &skillResponse{ResultType: "complete", CacheScope: "private", Skill: &entry}, nil
				}
			}

			return nil, errors.New("unknown synthetic skill")
		}))

	for uri, content := range contents {
		w.mcp.AddResource(&mcp.Resource{URI: uri, Name: "synthetic"},
			func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				w.ran(uri)
				item := &mcp.ResourceContents{URI: uri}
				if content.Blob != nil {
					item.Blob = content.Blob
				} else {
					item.Text = content.Text
				}

				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{item}}, nil
			})
	}
}

func TestMCPSkillToolsRequireBothCapabilities(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name             string
		extension, files bool
	}{
		{name: "resources alone", files: true},
		{name: "extension alone", extension: true},
		{name: "extension and resources", extension: true, files: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newMCPWorld(t, func(w *mcpWorld) {
				caps := &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}
				if tc.extension {
					caps.AddExtension(skillsExtension, nil)
				}
				if tc.files {
					caps.Resources = &mcp.ResourceCapabilities{}
				}
				w.mcp = mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, &mcp.ServerOptions{Capabilities: caps})
				serveSkills(t, w, nil, nil)
			})
			worker := w.workerOf("worker", "", "mcp:docs")
			names := docsTools(w.tools(worker))
			if tc.extension && tc.files {
				assert.Contains(t, names, "docs__list_skills")
				assert.Contains(t, names, "docs__get_skill")
			} else {
				assert.NotContains(t, names, "docs__list_skills")
				assert.NotContains(t, names, "docs__get_skill")
				status, _, _ := w.use(worker, "docs__list_skills", "{}")
				assert.Equal(t, http.StatusNotFound, status)
			}
			assert.Empty(t, w.ranTools(), "discovery of agent tools must not read any remote skill")
		})
	}
}

func TestMCPVerifiedSkillsStayWithinTheirConnectionAndApproval(t *testing.T) {
	t.Parallel()

	entry, body := skillFixture("example", "Verified content "+docsKeyValue)
	note := "Supporting text"
	support := "skill://acme/example/reference.md"
	entry.Resources = append(entry.Resources, skillFile(support, note))
	w := newMCPWorld(t, skillServer(t, []skillEntry{entry}, map[string]skillContent{
		entry.URI: {Text: body}, support: {Text: note},
	}))
	w.connect("other")

	ctx := t.Context()
	local, err := skillpack.FromFS(fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: local\ndescription: Kept local\n---\nLocal content\n")},
	}, func(string) bool { return false })
	require.NoError(t, err)
	_, _, err = w.svc.AddSkill(ctx, local, orchestration.SkillSource{Source: orchestration.SkillUpload})
	require.NoError(t, err)
	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Docs", Skills: []string{"local"},
		Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}}})
	require.NoError(t, err)
	pi, chatID := w.botPi(bot)
	_, err = w.svc.SetSkillEveryone(ctx, "local", true)
	require.NoError(t, err)
	worker := w.workerOf("worker", "", "mcp:other")

	assert.Contains(t, docsTools(w.tools(pi)), "docs__get_skill")
	assert.Empty(t, docsTools(w.tools(worker)))
	status, _, _ := w.use(worker, "docs__list_skills", "{}")
	assert.Equal(t, http.StatusNotFound, status)
	status, _, _ = w.use(pi, "other__get_skill", `{"name":"other:example"}`)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Empty(t, w.ranTools())

	w.set("list_skills#capability", orchestration.PolicyAllow)
	require.NoError(t, w.svc.SetActionPolicy(ctx, "mcp", "other", "list_skills#capability", orchestration.PolicyAllow))
	for _, tc := range []struct{ key, label string }{{pi, "docs"}, {worker, "other"}} {
		status, text, failed := w.use(tc.key, tc.label+"__list_skills", "{}")
		require.Equal(t, http.StatusOK, status, text)
		require.False(t, failed, text)
		assert.Contains(t, text, `"name":"`+tc.label+`:example"`)
		assert.NotContains(t, text, "Verified content")
	}
	assert.Equal(t, []string{"skills/list", "skills/list"}, w.ranTools(), "catalogs do not read files")

	args := `{"name":"docs:example"}`
	w.set("get_skill#capability", orchestration.PolicyNever)
	before := w.ranTools()
	_, response, failed := w.use(pi, "docs__get_skill", args)
	require.True(t, failed, response)
	assert.Contains(t, response, "Refused: the owner set")
	assert.Equal(t, before, w.ranTools())

	w.set("get_skill#capability", "")
	type toolReply struct {
		text   string
		failed bool
	}
	done := make(chan toolReply, 1)
	go func() {
		_, text, failed := w.use(pi, "docs__get_skill", args)
		done <- toolReply{text: text, failed: failed}
	}()
	approval := w.pending()
	assert.Equal(t, chatID, approval.ChatID)
	assert.Equal(t, "get_skill#capability", approval.Action)
	assert.Equal(t, before, w.ranTools())
	_, err = w.proxy.Decide(ctx, approval.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	reply := <-done
	require.False(t, reply.failed, reply.text)
	response = reply.text
	assert.Contains(t, response, "Untrusted MCP server data")
	assert.Contains(t, response, "Verified content [REDACTED]")
	assert.Contains(t, response, note)
	assert.NotContains(t, response, docsKeyValue)
	assert.NotContains(t, response, "allowed-tools")
	assert.Contains(t, w.ranTools()[len(before):], "skills/get")
	assert.Contains(t, w.ranTools()[len(before):], support)

	require.NoError(t, w.svc.SetActionPolicy(ctx, "mcp", "other", "get_skill#capability", orchestration.PolicyAllow))
	_, response, failed = w.use(worker, "other__get_skill", `{"uri":"`+entry.URI+`"}`)
	require.False(t, failed, response)
	assert.Contains(t, response, `"name":"other:example"`)

	given, err := w.svc.BotSkills(ctx, bot.ID)
	require.NoError(t, err)
	require.Len(t, given, 1)
	assert.Equal(t, local.Digest, given[0].Digest)
	session, err := w.svc.AgentSessionOf(ctx, worker)
	require.NoError(t, err)
	dispatch, err := w.svc.GetDispatch(ctx, session.DispatchID)
	require.NoError(t, err)
	pending, err := w.svc.NodePending(ctx, dispatch.NodeID)
	require.NoError(t, err)
	require.Len(t, pending.Offers, 1)
	assert.Equal(t, given, pending.Offers[0].Skills)
}

func TestMCPInvalidSkillsAreRejectedAndDiagnosticsAreSanitized(t *testing.T) {
	t.Parallel()

	good, goodBody := skillFixture("good", "Safe synthetic content")
	bad, badBody := skillFixture("bad", "Verified root")
	badFile := "skill://acme/bad/" + docsKeyValue + ".md"
	bad.Resources = append(bad.Resources, skillFile(badFile, "expected"))
	oversized, oversizedBody := skillFixture("oversized", "small")
	oversized.Resources = append(oversized.Resources, skillResource{
		URI: "skill://acme/oversized/reference.md", Size: (16 << 20) + 1,
		Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(nil)),
	})
	lying, _ := skillFixture("lying", "small")

	w := newMCPWorld(t, skillServer(t, []skillEntry{bad, oversized, lying, good}, map[string]skillContent{
		good.URI: {Text: goodBody}, bad.URI: {Text: badBody}, badFile: {Text: "tampered"},
		oversized.URI: {Text: oversizedBody}, lying.URI: {Text: strings.Repeat("x", 96<<10)},
	}))
	worker := w.workerOf("worker", "", "mcp:docs")
	w.set("list_skills#capability", orchestration.PolicyAllow)
	w.set("get_skill#capability", orchestration.PolicyAllow)

	status, text, failed := w.use(worker, "docs__list_skills", "{}")
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, failed, text)
	assert.Contains(t, text, "docs:good")
	assert.NotContains(t, text, "docs:oversized")
	assert.Equal(t, []string{"skills/list", "skills/list"}, w.ranTools())

	for _, name := range []string{"bad", "oversized", "lying"} {
		_, text, failed := w.use(worker, "docs__get_skill", `{"name":"docs:`+name+`"}`)
		require.True(t, failed, text)
		assert.NotContains(t, text, "Verified root")
		assert.NotContains(t, text, "tampered")
		assert.NotContains(t, text, docsKeyValue)
	}
	_, text, failed = w.use(worker, "docs__get_skill", `{"uri":"`+oversized.URI+`"}`)
	require.True(t, failed, text)
	assert.Contains(t, text, "too large")
	assert.NotContains(t, w.ranTools(), oversized.URI, "reject a manifest over the limit before reading its files")
	assert.Contains(t, w.logs.String(), "digest mismatch")
	assert.NotContains(t, w.logs.String(), docsKeyValue)
}

// Scenario (#1772 review): the SEP-2640 bundle limit bounds processing, and the
// 64 KiB limit bounds only what one tool result returns to the model.
func TestMCPListSkillsKeepsBundlesWithinTheSEP2640Limit(t *testing.T) {
	t.Parallel()

	entry, body := skillFixture("bundle", "Small body")
	reference := "skill://acme/bundle/reference.md"
	referenceText := strings.Repeat("r", 70<<10)
	entry.Resources = append(entry.Resources, skillFile(reference, referenceText))

	w := newMCPWorld(t, skillServer(t, []skillEntry{entry}, map[string]skillContent{
		entry.URI: {Text: body}, reference: {Text: referenceText},
	}))
	worker := w.workerOf("worker", "", "mcp:docs")
	w.set("list_skills#capability", orchestration.PolicyAllow)
	w.set("get_skill#capability", orchestration.PolicyAllow)

	status, text, failed := w.use(worker, "docs__list_skills", "{}")
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, failed, text)
	assert.Contains(t, text, "docs:bundle", "a 70 KiB reference is inside the 16 MiB bundle limit")
	assert.NotContains(t, w.ranTools(), reference, "listing does not read skill files")

	_, text, failed = w.use(worker, "docs__get_skill", `{"name":"docs:bundle"}`)
	require.True(t, failed, text)
	assert.Contains(t, text, "too large", "the 64 KiB model-content limit still bounds the reply")
	assert.NotContains(t, text, strings.Repeat("r", 64), "oversized content is not exposed")
}

// Scenario (#1772 review): a valid UTF-8 SKILL.md served as a blob is decoded
// before its frontmatter is checked, as the TS SDK does; real binary is not.
func TestMCPGetSkillVerifiesUTF8SkillMDDeliveredAsBlob(t *testing.T) {
	t.Parallel()

	entry, body := skillFixture("blobbed", "Blob body "+docsKeyValue)
	note := "Blob reference"
	reference := "skill://acme/blobbed/reference.md"
	entry.Resources = append(entry.Resources, skillFile(reference, note))

	w := newMCPWorld(t, skillServer(t, []skillEntry{entry}, map[string]skillContent{
		entry.URI: {Blob: []byte(body)}, reference: {Blob: []byte(note)},
	}))
	worker := w.workerOf("worker", "", "mcp:docs")
	w.set("list_skills#capability", orchestration.PolicyAllow)
	w.set("get_skill#capability", orchestration.PolicyAllow)

	status, listed, failed := w.use(worker, "docs__list_skills", "{}")
	require.Equal(t, http.StatusOK, status, listed)
	require.False(t, failed, listed)
	assert.Contains(t, listed, "docs:blobbed")

	_, text, failed := w.use(worker, "docs__get_skill", `{"name":"docs:blobbed"}`)
	require.False(t, failed, text)
	assert.Contains(t, text, "Untrusted MCP server data")
	assert.Contains(t, text, "Blob body [REDACTED]")
	assert.Contains(t, text, `"path":"reference.md"`)
	assert.Contains(t, text, `"binaryOmitted":true`,
		"a blob supporting file stays binary, as before the SKILL.md decoding")
	assert.NotContains(t, text, note, "a blob supporting file's bytes are not decoded as text")
	assert.NotContains(t, text, docsKeyValue)
}

// Scenario (#1772 review): a server may serve a supporting file as a blob even
// when its bytes are valid UTF-8. Only SKILL.md is decoded as text; a binary
// asset is omitted, so a raster of NUL bytes neither sixfolds into the JSON nor
// hides the skill.
func TestMCPGetSkillOmitsBinarySupportingFiles(t *testing.T) {
	t.Parallel()

	entry, body := skillFixture("raster", "Raster skill body")
	// A PBM P4 image: header, then 512x512 white pixels, one bit each. All-zero
	// raster bytes pass utf8.Valid, so decoding them as text is what broke.
	asset := append([]byte("P4\n512 512\n"), make([]byte, 512*512/8)...)
	assetURI := "skill://acme/raster/asset.pbm"
	noteURI := "skill://acme/raster/notes.md"
	note := "Text note kept"
	entry.Resources = append(entry.Resources, skillFileBytes(assetURI, asset), skillFile(noteURI, note))

	w := newMCPWorld(t, skillServer(t, []skillEntry{entry}, map[string]skillContent{
		entry.URI: {Text: body}, assetURI: {Blob: asset}, noteURI: {Text: note},
	}))
	worker := w.workerOf("worker", "", "mcp:docs")
	w.set("get_skill#capability", orchestration.PolicyAllow)

	_, text, failed := w.use(worker, "docs__get_skill", `{"name":"docs:raster"}`)
	require.False(t, failed, text)
	assert.Contains(t, text, "Raster skill body")
	assert.Contains(t, text, `"path":"asset.pbm"`)
	assert.Contains(t, text, `"binaryOmitted":true`)
	assert.Contains(t, text, note, "a text supporting file is still returned")
	assert.NotContains(t, text, `\u0000`, "blob bytes are never escaped into the result")
	assert.NotContains(t, text, "\x00")
}

// Scenario (#1772 review): SEP-2640 allows a 16 MiB bundle, and a server may
// answer over streamable HTTP. Base64 puts one such file in an SSE event above
// the SDK's 16 MiB default, so a bundle at the documented limit must still read.
func TestMCPGetSkillReadsALimitSizedBlobOverStreamableHTTP(t *testing.T) {
	t.Parallel()

	entry, body := skillFixture("large", "Large asset body")
	asset := make([]byte, (16<<20)-len(body))
	for i := range asset {
		asset[i] = byte(i)
	}
	assetURI := "skill://acme/large/asset.bin"
	entry.Resources = append(entry.Resources, skillFileBytes(assetURI, asset))

	w := newMCPWorld(t, skillServer(t, []skillEntry{entry}, map[string]skillContent{
		entry.URI: {Text: body}, assetURI: {Blob: asset},
	}))
	worker := w.workerOf("worker", "", "mcp:docs")
	w.set("list_skills#capability", orchestration.PolicyAllow)
	w.set("get_skill#capability", orchestration.PolicyAllow)

	status, listed, failed := w.use(worker, "docs__list_skills", "{}")
	require.Equal(t, http.StatusOK, status, listed)
	require.False(t, failed, listed)
	assert.Contains(t, listed, "docs:large")

	_, text, failed := w.use(worker, "docs__get_skill", `{"name":"docs:large"}`)
	require.False(t, failed, text)
	assert.Contains(t, text, "Large asset body")
	assert.Contains(t, text, `"path":"asset.bin"`)
	assert.Contains(t, text, `"binaryOmitted":true`)
}

func TestMCPGetSkillRejectsBinarySkillMD(t *testing.T) {
	t.Parallel()

	entry, _ := skillFixture("binary", "unused")
	blob := []byte{0xff, 0xfe, 0x00, 0x01}
	entry.Resources[0] = skillFileBytes(entry.URI, blob)

	w := newMCPWorld(t, skillServer(t, []skillEntry{entry}, map[string]skillContent{
		entry.URI: {Blob: blob},
	}))
	worker := w.workerOf("worker", "", "mcp:docs")
	w.set("list_skills#capability", orchestration.PolicyAllow)
	w.set("get_skill#capability", orchestration.PolicyAllow)

	_, text, failed := w.use(worker, "docs__get_skill", `{"name":"docs:binary"}`)
	require.True(t, failed, text)
	assert.Contains(t, text, "frontmatter verification failed")
	assert.NotContains(t, text, base64.StdEncoding.EncodeToString(blob))
	assert.Contains(t, w.logs.String(), "frontmatter verification failed")
}

func skillServer(t *testing.T, entries []skillEntry, contents map[string]skillContent) func(*mcpWorld) {
	t.Helper()

	return func(w *mcpWorld) {
		caps := &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}
		caps.AddExtension(skillsExtension, nil)
		w.mcp = mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, &mcp.ServerOptions{Capabilities: caps})
		serveSkills(t, w, entries, contents)
	}
}
