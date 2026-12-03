package qoder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Image attachments, ported from 9router-go qoder_attachments.go (RewriteQoderMessageAttachments and its helpers),
// itself a port of 9Router's open-sse/shared/qoder/attachments.js. qodercli does not put an image's bytes into the
// chat: it uploads them to /algo/api/v2/image/upload, COSY-signed multipart, and sends the URL it gets back. A client
// that inlines images as data URIs has them uploaded the same way; a non-image file becomes a short stub; a data URI
// left over is kept only while small, so the chat's JSON stays under Qoder's size.

const (
	// maxImageBytes is the largest image uploaded (MAX_IMAGE_BYTES).
	maxImageBytes = 10 << 20
	// maxPayloadBytes is the size past which the inlined bytes left are dropped (QODER_MAX_PAYLOAD_BYTES).
	maxPayloadBytes = 6 << 20
	// inlineFallbackBytes is the largest image kept inline when its upload failed (QODER_INLINE_FALLBACK_MAX_BYTES).
	inlineFallbackBytes = 512 << 10
)

var (
	imageMime = regexp.MustCompile(`(?i)^image/`)
	dataURIRe = regexp.MustCompile(`(?i)data:[^;]+;base64,[A-Za-z0-9+/=\s]+`)
)

// uploader uploads an image's bytes and returns its URL.
type uploader func(ctx context.Context, data []byte, mime string) (string, error)

// Upload is one image upload's outcome, without the image or the URL's path: what a debug log may show
// (issue #1752).
type Upload struct {
	// Host is the host of the URL Qoder answered, empty when the upload failed.
	Host string
	// Err is why the upload failed, nil when Qoder answered a URL.
	Err error
}

// rewriteAttachments rewrites the messages' attachments in place (RewriteQoderMessageAttachments) and returns each
// upload tried, in order; an upload that fails leaves a small image inline and stubs a large one, for the caller to
// say so as 9Router warns "image upload failed" (open-sse/shared/qoder/attachments.js uploadImageData).
func (c *Client) rewriteAttachments(ctx context.Context, messages []any, creds Creds) []Upload {
	return c.rewriteWith(ctx, messages, func(ctx context.Context, data []byte, mime string) (string, error) {
		return c.uploadImage(ctx, creds, data, mime)
	})
}

func (c *Client) rewriteWith(ctx context.Context, messages []any, upload uploader) []Upload {
	u := &uploads{ctx: ctx, upload: upload, cache: map[string]string{}}

	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}

		// An Ollama-style sidecar of images joins the content.
		if images, ok := msg["images"].([]any); ok && len(images) > 0 {
			var extra []any

			for _, img := range images {
				if s, ok := img.(string); ok && s != "" {
					extra = append(extra, imageBlock(s))
				}
			}

			switch content := msg["content"].(type) {
			case []any:
				msg["content"] = append(content, extra...)
			case string:
				msg["content"] = append([]any{map[string]any{"type": blockText, "text": content}}, extra...)
			default:
				msg["content"] = extra
			}

			delete(msg, "images")
		}

		msg["content"] = u.content(msg["content"])
	}

	if raw, err := json.Marshal(messages); err == nil && len(raw) > maxPayloadBytes {
		stripDataURIs(messages)
	}

	return u.tried
}

type uploads struct {
	ctx    context.Context //nolint:containedctx // one rewrite's uploads, as 9router-go's qoderUploadCtx
	upload uploader
	// cache is each image's URL by its bytes' hash, within one request.
	cache map[string]string
	// tried are the uploads tried, in order.
	tried []Upload
}

type uploaded struct {
	url        string
	keep, stub bool
	bytes      int
}

// image uploads an image's base64 (qoderUploadImageData).
func (u *uploads) image(b64, mime string) uploaded {
	compact := compactB64(b64)
	if compact == "" {
		return uploaded{stub: true}
	}

	size := len(compact) * 3 / 4
	if size > maxImageBytes {
		return uploaded{stub: true, bytes: size}
	}

	raw, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		return uploaded{stub: true, bytes: size}
	}

	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])

	if url, ok := u.cache[digest]; ok {
		return uploaded{url: url, bytes: size}
	}

	if u.upload != nil {
		url, err := u.upload(u.ctx, raw, mime)
		if err == nil && url != "" {
			u.cache[digest] = url
			u.tried = append(u.tried, Upload{Host: hostOf(url)})

			return uploaded{url: url, bytes: size}
		}

		if err == nil {
			err = errors.New("qoder: the image upload answered no URL")
		}

		u.tried = append(u.tried, Upload{Err: err})
	}

	if size <= inlineFallbackBytes {
		return uploaded{keep: true, bytes: size}
	}

	return uploaded{stub: true, bytes: size}
}

// hostOf is a URL's scheme and host, or its scheme alone for a data URI: never its path or bytes.
func hostOf(raw string) string {
	if strings.HasPrefix(strings.ToLower(raw), "data:") {
		mime, _, _ := strings.Cut(raw[5:], ";")

		return "data:" + mime
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "unreadable"
	}

	return parsed.Scheme + "://" + parsed.Host
}

func compactB64(b64 string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}

		return r
	}, b64)
}

func decodedBytes(b64 string) int { return len(compactB64(b64)) * 3 / 4 }

func stubText(name, mime string, size int, reason string) string {
	label := name
	if label == "" {
		label = mime
	}

	if label == "" {
		label = "attachment"
	}

	sized := ""
	if size > 0 {
		sized = fmt.Sprintf(", %d bytes", size)
	}

	return fmt.Sprintf("[file omitted: %s%s — %s]", label, sized, reason)
}

func stub(text string) map[string]any { return map[string]any{"type": blockText, "text": text} }

// parseDataURI is a data:…;base64, URI's type and base64 (qoderParseDataURI).
func parseDataURI(uri string) (string, string, bool) {
	if !strings.HasPrefix(strings.ToLower(uri), "data:") {
		return "", "", false
	}

	mime, after, ok := strings.Cut(uri[5:], ";")
	if !ok || !strings.HasPrefix(strings.ToLower(after), "base64,") {
		return "", "", false
	}

	return mime, after[7:], true
}

// content rewrites one message's content (qoderRewriteContent).
func (u *uploads) content(content any) any {
	switch value := content.(type) {
	case string:
		return capDataURIs(value)
	case []any:
		var out []any

		for _, item := range value {
			block, ok := item.(map[string]any)
			if !ok {
				out = append(out, item)

				continue
			}

			if next := u.block(block); next != nil {
				out = append(out, next)
			}
		}

		if len(out) == 0 {
			return ""
		}

		return out
	default:
		return content
	}
}

// capDataURIs strips the large data URIs of a long text (qoderRewriteBlock's text branch).
func capDataURIs(text string) string {
	if !strings.Contains(text, "data:") || len(text) <= 8192 {
		return text
	}

	return dataURIRe.ReplaceAllStringFunc(text, func(m string) string {
		mime, b64, ok := parseDataURI(strings.TrimSpace(m))

		size := len(m)
		if ok {
			size = decodedBytes(b64)
		}

		if size <= inlineFallbackBytes {
			return m
		}

		return stubText("", mime, size, "inlined data URI stripped from Qoder context")
	})
}

// block rewrites one content block (qoderRewriteBlock); nil drops it.
func (u *uploads) block(block map[string]any) any {
	kind, _ := block["type"].(string)

	switch kind {
	case blockImageURL:
		return u.imageURLBlock(block)
	case blockImage:
		if out := u.claudeImageBlock(block); out != nil {
			return out
		}
	case blockFile:
		return u.fileBlock(block)
	case blockDocument:
		if out := u.documentBlock(block); out != nil {
			return out
		}
	}

	if text, ok := block["text"].(string); ok {
		if capped := capDataURIs(text); capped != text {
			out := maps.Clone(block)
			out["text"] = capped

			return out
		}
	}

	return block
}

func (u *uploads) imageURLBlock(block map[string]any) any {
	raw := imageURLOf(block)
	if raw == "" {
		return nil
	}

	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return imageBlock(raw)
	}

	mime, b64, ok := parseDataURI(raw)

	switch {
	case !ok:
		return stub(stubText("attachment", "", 0, "unreadable data URI"))
	case !imageMime.MatchString(mime):
		return stub(stubText("file", mime, decodedBytes(b64), "non-image bytes are not inlined into Qoder context"))
	}

	up := u.image(b64, mime)

	switch {
	case up.url != "":
		return imageBlock(up.url)
	case up.keep:
		return imageBlock(raw)
	default:
		return stub(stubText("image", mime, up.bytes, "upload failed; not inlined"))
	}
}

func (u *uploads) claudeImageBlock(block map[string]any) any {
	src, _ := block["source"].(map[string]any)

	switch src["type"] {
	case "url":
		if url, ok := src["url"].(string); ok && url != "" {
			return imageBlock(url)
		}
	case "base64":
		data, _ := src["data"].(string)
		mime, _ := src["media_type"].(string)
		if mime == "" {
			mime = "image/png"
		}

		up := u.image(data, mime)

		switch {
		case up.url != "":
			return imageBlock(up.url)
		case up.keep:
			return imageBlock("data:" + mime + ";base64," + data)
		default:
			return stub(stubText("image", mime, up.bytes, "upload failed; not inlined"))
		}
	}

	return nil
}

func (u *uploads) fileBlock(block map[string]any) any {
	file, _ := block["file"].(map[string]any)
	data, _ := file["file_data"].(string)

	var b64, mime string

	if data != "" {
		if m, b, ok := parseDataURI(data); ok {
			mime, b64 = m, b
		} else if !strings.HasPrefix(data, "data:") {
			b64 = data
		}
	}

	if format, ok := file["format"].(string); ok && mime == "" {
		mime = format
	}

	if mime == "" {
		mime = "application/octet-stream"
	}

	if b64 != "" && imageMime.MatchString(mime) {
		if up := u.image(b64, mime); up.url != "" {
			return imageBlock(up.url)
		}
	}

	return stub(stubText(fileName(block), mime, decodedBytes(b64), "Qoder reads documents via its file API, "+
		"not inlined bytes"))
}

func (u *uploads) documentBlock(block map[string]any) any {
	src, _ := block["source"].(map[string]any)
	data, _ := src["data"].(string)

	if src["type"] != "base64" || data == "" {
		return nil
	}

	name, _ := block["title"].(string)
	if name == "" {
		name = "document"
	}

	mime, _ := src["media_type"].(string)
	if mime == "" {
		mime = "application/pdf"
	}

	if imageMime.MatchString(mime) {
		if up := u.image(data, mime); up.url != "" {
			return imageBlock(up.url)
		}
	}

	return stub(stubText(name, mime, decodedBytes(data), "Qoder reads documents via its file API, not inlined bytes"))
}

// stripDataURIs drops every inlined byte left once the payload is still too large (qoderStripRemainingDataURIs).
func stripDataURIs(messages []any) {
	over := func(m string) string { return stubText("", "", len(m), "payload over Qoder size budget") }

	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}

		switch content := msg["content"].(type) {
		case string:
			msg["content"] = dataURIRe.ReplaceAllStringFunc(content, over)
		case []any:
			next := make([]any, 0, len(content))

			for _, b := range content {
				block, ok := b.(map[string]any)

				switch {
				case !ok:
					next = append(next, b)
				case block["type"] == blockImageURL && strings.HasPrefix(imageURLOf(block), "data:"):
					next = append(next, stub(stubText("image", "", 0, "payload over Qoder size budget")))
				default:
					if text, ok := block["text"].(string); ok && strings.Contains(text, "data:") {
						block = maps.Clone(block)
						block["text"] = dataURIRe.ReplaceAllStringFunc(text, over)
					}

					next = append(next, block)
				}
			}

			msg["content"] = next
		}
	}
}

// uploadImage PUTs an image to Qoder's file API as qodercli 1.1.86 does, and returns its URL (9Router PR #5476 at
// 19a7d87, attachments.js defaultUploadImage; decolua/9router#5567): on the center host, not the model service's,
// which answers 403 "Signature invalid"; with a request id of 32 hex in the query and as X-Request-Id; multipart, its
// one field "file"; COSY-signed over the body's length written out, not its bytes, while Cosy-Bodylength is the
// body's real length.
func (c *Client) uploadImage(ctx context.Context, creds Creds, data []byte, mime string) (string, error) {
	id, err := newHexID()
	if err != nil {
		return "", err
	}

	address := c.endpoints.Center + "/algo" + imageUploadSigPath + "?request_id=" + id

	boundary, body, err := multipartFile(data, "image."+mimeExt(mime), mime)
	if err != nil {
		return "", err
	}

	headers, err := Sign(body, address, creds, c.now(), []byte(strconv.Itoa(len(body))))
	if err != nil {
		return "", err
	}

	headers["Accept"] = "application/json"
	headers["Content-Type"] = "multipart/form-data; boundary=" + boundary
	headers["Ai-Client-Timestamp"] = strconv.FormatInt(c.now().Unix(), 10)
	headers["Accept-Encoding"] = "identity"
	headers["User-Agent"] = userAgent
	headers["X-Request-Id"] = id

	answer, err := c.call(ctx, http.MethodPut, address, headers, body)
	if err != nil {
		return "", fmt.Errorf("qoder: uploading an image: %w", err)
	}

	url := uploadedURL(answer)
	if url == "" {
		return "", fmt.Errorf("qoder: the image upload answered no URL")
	}

	return url, nil
}

func mimeExt(mime string) string {
	m := strings.ToLower(mime)

	for _, ext := range []struct{ has, ext string }{
		{"png", "png"}, {"jpeg", "jpg"}, {"jpg", "jpg"}, {"gif", "gif"}, {"webp", "webp"}, {"bmp", "bmp"},
		{"pdf", "pdf"},
	} {
		if strings.Contains(m, ext.has) {
			return ext.ext
		}
	}

	return "bin"
}

// multipartFile is one file in a multipart body, its field "file" and its boundary qodercli's own,
// "----qodercli-<hex>" (attachments.js buildMultipartFile).
func multipartFile(data []byte, name, mime string) (string, []byte, error) {
	id, err := newHexID()
	if err != nil {
		return "", nil, err
	}

	boundary := "----qodercli-" + id

	var buf bytes.Buffer

	fmt.Fprintf(&buf, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"+
		"Content-Type: %s\r\n\r\n", boundary, name, mime)
	buf.Write(data)
	fmt.Fprintf(&buf, "\r\n--%s--\r\n", boundary)

	return boundary, buf.Bytes(), nil
}

// uploadedURL finds the image's URL in the upload's answer, wherever Qoder put it (qoderExtractURLFromUploadResponse).
func uploadedURL(body []byte) string {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return ""
	}

	result := root
	if inner, ok := root["result"].(map[string]any); ok {
		result = inner
	}

	for _, list := range []any{result["imageUrls"], result["image_urls"], root["imageUrls"], root["image_urls"]} {
		if items, ok := list.([]any); ok && len(items) > 0 {
			if s, ok := items[0].(string); ok && s != "" {
				return s
			}
		}
	}

	for _, key := range []string{
		"imageUrl", "image_url", "url", "ossUrl", "oss_url", "originalUrl", "originUrl", "link", "image",
	} {
		for _, from := range []map[string]any{result, root} {
			if s, ok := from[key].(string); ok && s != "" {
				return s
			}
		}
	}

	if inner, ok := root["body"].(string); ok && inner != "" {
		return uploadedURL([]byte(inner))
	}

	return ""
}
