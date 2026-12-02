// Package qodertest is a stand-in for Qoder's servers, for tests: it exchanges a PAT, names the user, lists models,
// reads the quota and answers a chat, checking each call is signed and encoded as qodercli's are. Nothing in it
// reaches Qoder.
package qodertest

import (
	"crypto/md5" //nolint:gosec // COSY's signature is MD5, as the stand-in checks it
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
)

// Server is the stand-in. Set its fields before the first call; read the counts and the last chat after.
type Server struct {
	*httptest.Server

	// PAT is the token the exchange takes, JobToken what it gives, ExpiresIn its expires_in (nil: none), UserID
	// whose it is.
	PAT, JobToken, UserID string
	ExpiresIn             any
	// Models are the rows of the model list, as Qoder's "chat" array.
	Models []map[string]any
	// Quota is the quota's answer.
	Quota string
	// Answer is the chat's event stream; Answers, when set, gives one per chat in turn, the last again after.
	Answer  string
	Answers []string
	// ChatStatus, when set, is the HTTP status of a chat (Qoder answers 200 even to a refusal).
	ChatStatus int
	// UploadStatus, when set, is the HTTP status an image upload is refused with.
	UploadStatus int

	mu      sync.Mutex
	counts  map[string]int
	chats   []map[string]any
	headers []http.Header
	errors  []string
}

// The paths the stand-in answers.
const (
	Exchange  = "/api/v1/jobToken/exchange"
	UserInfo  = "/api/v1/userinfo"
	QuotaPath = "/api/v2/quota/usage"
	ModelList = "/algo/api/v2/model/list"
	ChatPath  = "/algo" + qoder.ChatSigPath
	Upload    = "/algo/api/v2/image/upload"
	// UploadedURL is where the stand-in says an uploaded image is.
	UploadedURL = "https://oss.example/image.png"
)

// New starts a stand-in with a PAT, its job token, a user, two models and a text answer.
func New(t *testing.T) *Server {
	t.Helper()

	s := &Server{
		PAT: "pt-test-pat", JobToken: "jt-test-job", UserID: "user-1736", ExpiresIn: float64(3600),
		Models: []map[string]any{
			{"key": "qmodel_latest", "display_name": "Qwen3.7-Max", "max_input_tokens": float64(180000),
				"max_output_tokens": float64(65536), "source": "system", "is_reasoning": false, "enable": true},
			{"key": "dfmodel", "display_name": "DeepSeek-V4-Flash", "max_input_tokens": float64(128000),
				"max_output_tokens": float64(32768), "source": "system", "is_reasoning": true, "enable": true},
		},
		Quota: `{"userQuota":{"total":2000,"used":500,"remaining":1500,"unit":"credits"},` +
			`"expiresAt":1767225600000,"isQuotaExceeded":false,"totalUsagePercentage":25}`,
		Answer: Text("pong"),
		counts: map[string]int{},
	}

	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		s.Close()

		s.mu.Lock()
		defer s.mu.Unlock()

		for _, e := range s.errors {
			t.Errorf("qoder stand-in: %s", e)
		}
	})

	return s
}

// Endpoints are the stand-in's, for qoder.New.
func (s *Server) Endpoints() qoder.Endpoints {
	return qoder.Endpoints{OpenAPI: s.URL, Jobs: s.URL, Devices: s.URL}
}

// Count is how many times a path was called.
func (s *Server) Count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.counts[path]
}

// Chats are the chats' payloads, decoded, in order.
func (s *Server) Chats() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]map[string]any(nil), s.chats...)
}

// Headers are the headers of every call, in order.
func (s *Server) Headers() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]http.Header(nil), s.headers...)
}

func (s *Server) fail(format string, args ...any) {
	s.errors = append(s.errors, fmt.Sprintf(format, args...))
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	s.mu.Lock()
	s.counts[r.URL.Path]++
	s.headers = append(s.headers, r.Header.Clone())
	s.mu.Unlock()

	if r.Header.Get("User-Agent") != "qodercli/1.0.0" {
		s.locked(func() { s.fail("%s without qodercli's User-Agent: %q", r.URL.Path, r.Header.Get("User-Agent")) })
	}

	switch r.URL.Path {
	case Exchange:
		var asked struct {
			PAT string `json:"personal_token"`
		}

		if json.Unmarshal(body, &asked) != nil || asked.PAT != s.PAT {
			// The token is said back, so a test sees it never goes further.
			http.Error(w, `{"code":"401","message":"invalid personal token `+asked.PAT+`"}`, http.StatusUnauthorized)

			return
		}

		answer := map[string]any{"token": s.JobToken}
		if s.ExpiresIn != nil {
			answer["expires_in"] = s.ExpiresIn
		}

		writeJSON(w, answer)
	case UserInfo, QuotaPath:
		if r.Header.Get("Authorization") != "Bearer "+s.JobToken {
			http.Error(w, `{"message":"Login expired"}`, http.StatusUnauthorized)

			return
		}

		if r.URL.Path == UserInfo {
			writeJSON(w, map[string]any{"id": s.UserID, "name": "Test"})
		} else {
			_, _ = io.WriteString(w, s.Quota)
		}
	case Upload:
		if r.Method != http.MethodPut || !s.signed(w, r, body, []byte(fmt.Sprint(len(body)))) {
			return
		}

		s.mu.Lock()
		refused := s.UploadStatus
		s.mu.Unlock()

		if refused != 0 {
			http.Error(w, `{"code":"500","message":"upload refused"}`, refused)

			return
		}

		writeJSON(w, map[string]any{"result": map[string]any{"imageUrls": []string{UploadedURL}}})
	case ModelList:
		if !s.signed(w, r, nil, nil) {
			return
		}

		writeJSON(w, map[string]any{"chat": s.Models})
	case ChatPath:
		s.chat(w, r, body)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) locked(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	f()
}

// signed checks a call's COSY signature over its body, as Qoder would: the user, the body's hash and length, and
// the MD5 over the payload, the wrapped key, the time, what is signed (the body, or sigBody when given) and the
// path.
func (s *Server) signed(w http.ResponseWriter, r *http.Request, body, sigBody []byte) bool {
	if sigBody == nil {
		sigBody = body
	}

	h := r.Header
	payload, sig, ok := strings.Cut(strings.TrimPrefix(h.Get("Authorization"), "Bearer COSY."), ".")

	signedText := payload + "\n" + h.Get("Cosy-Key") + "\n" + h.Get("Cosy-Date") + "\n" + string(sigBody) + "\n" +
		h.Get("Cosy-Sigpath")
	sum := md5.Sum([]byte(signedText)) //nolint:gosec // COSY's signature

	bodySum := md5.Sum(body) //nolint:gosec // COSY's body hash

	switch {
	case !ok || h.Get("Cosy-User") != s.UserID || sig != hex.EncodeToString(sum[:]) ||
		h.Get("Cosy-Bodyhash") != hex.EncodeToString(bodySum[:]) ||
		h.Get("Cosy-Bodylength") != fmt.Sprint(len(body)) ||
		h.Get("Cosy-Sigpath") != strings.TrimPrefix(r.URL.Path, "/algo"):
		s.locked(func() { s.fail("%s is not signed for %s", r.URL.Path, s.UserID) })
		writeEnvelope(w, http.StatusForbidden, `{"code":"105","message":"Login expired"}`)

		return false
	}

	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || !strings.Contains(string(raw), `"version":"v1"`) {
		s.locked(func() { s.fail("%s carries no COSY payload", r.URL.Path) })

		return false
	}

	return true
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.URL.Query().Get("Encode") != "1" || !s.signed(w, r, body, nil) {
		return
	}

	var payload map[string]any
	if err := json.Unmarshal(Decode(body), &payload); err != nil {
		s.locked(func() { s.fail("the chat's body does not decode: %v", err) })
		http.Error(w, "bad body", http.StatusBadRequest)

		return
	}

	s.mu.Lock()
	s.chats = append(s.chats, payload)
	answer := s.Answer

	if n := len(s.chats); len(s.Answers) > 0 {
		answer = s.Answers[min(n, len(s.Answers))-1]
	}

	status := s.ChatStatus
	s.mu.Unlock()

	if status == 0 {
		status = http.StatusOK
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answer)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v) //nolint:errchkjson // a test's answer
}

func writeEnvelope(w http.ResponseWriter, status int, inner string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, Envelope(status, inner))
}

// Envelope is one event of Qoder's stream: the inner JSON as a string in an envelope with its status.
func Envelope(status int, inner string) string {
	raw, _ := json.Marshal(map[string]any{ //nolint:errchkjson // strings and numbers encode
		"headers": map[string]any{"Content-Type": []string{"application/json"}}, "body": inner,
		"statusCodeValue": status, "statusCode": http.StatusText(status),
	})

	return "data: " + string(raw) + "\n\n"
}

// chunk is an OpenAI chunk's JSON, as Qoder sends it inside an envelope.
func chunk(delta map[string]any, finish any) string {
	raw, _ := json.Marshal(map[string]any{ //nolint:errchkjson // maps of strings encode
		"id": "chatcmpl-stand-in", "object": "chat.completion.chunk", "created": 1764633600, "model": "auto",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	})

	return string(raw)
}

func usage() string {
	return `{"id":"chatcmpl-stand-in","object":"chat.completion.chunk","created":1764633600,"model":"auto",` +
		`"choices":[],"usage":{"prompt_tokens":21,"completion_tokens":5,"total_tokens":26}}`
}

// Text is an answer of text.
func Text(text string) string {
	return Envelope(http.StatusOK, chunk(map[string]any{"role": "assistant", "content": ""}, nil)) +
		Envelope(http.StatusOK, chunk(map[string]any{"content": text}, nil)) +
		Envelope(http.StatusOK, chunk(map[string]any{}, "stop")) +
		Envelope(http.StatusOK, usage()) + "data: [DONE]\n\n"
}

// ToolCall is an answer that calls a tool with arguments, given in two deltas.
func ToolCall(id, name, arguments string) string {
	half := len(arguments) / 2
	call := func(fields map[string]any) map[string]any {
		return map[string]any{"tool_calls": []any{fields}}
	}

	return Envelope(http.StatusOK, chunk(map[string]any{"role": "assistant", "content": ""}, nil)) +
		Envelope(http.StatusOK, chunk(call(map[string]any{"index": 0, "id": id, "type": "function",
			"function": map[string]any{"name": name, "arguments": arguments[:half]}}), nil)) +
		Envelope(http.StatusOK, chunk(call(map[string]any{"index": 0,
			"function": map[string]any{"arguments": arguments[half:]}}), nil)) +
		Envelope(http.StatusOK, chunk(map[string]any{}, "tool_calls")) +
		Envelope(http.StatusOK, usage()) + "data: [DONE]\n\n"
}

// Queued is Qoder's 10605 refusal of a model briefly out of capacity, on its first frame.
func Queued(retryAfter int) string {
	queue := fmt.Sprintf(`{\"isQueued\":true,\"modelKey\":\"auto\",\"queueType\":\"p3\",`+
		`\"retryAfterSeconds\":%d,\"serviceAvailable\":false,\"subCode\":\"RESOURCE_LIMIT\"}`, retryAfter)

	return Envelope(http.StatusForbidden, `{"code":"10605","message":"`+queue+`","subCode":"RESOURCE_LIMIT"}`)
}

// Decode reverses qoder.Encode: the alphabet back, the thirds back in order, base64.
func Decode(encoded []byte) []byte {
	const (
		std    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		custom = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
	)

	back := map[byte]byte{'$': '='}
	for i := range len(custom) {
		back[custom[i]] = std[i]
	}

	mapped := make([]byte, len(encoded))
	for i, c := range encoded {
		if b, ok := back[c]; ok {
			mapped[i] = b
		} else {
			mapped[i] = c
		}
	}

	n := len(mapped)
	third := n / 3
	ordered := append(append(append([]byte{}, mapped[n-third:]...), mapped[third:n-third]...), mapped[:third]...)

	plain, err := base64.StdEncoding.DecodeString(string(ordered))
	if err != nil {
		return nil
	}

	return plain
}
