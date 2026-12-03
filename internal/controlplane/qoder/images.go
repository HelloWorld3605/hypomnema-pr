package qoder

import (
	"fmt"
	"strings"
)

// ImageReport is what a chat with an image sent Qoder, without the image's bytes, a URL's path or a secret: the
// uploads tried, the blocks of the last user turn, and the payload's image_urls and chat_context.imageUrls. It is
// logged at debug level to tell, on a live server, whether an image was uploaded and in which field its URL went
// (issue #1752: images that reached no model and left no failed upload in the log).
type ImageReport struct {
	// Uploads are the uploads tried: "ok <host>" or "failed: <error>".
	Uploads []string
	// Content is the shape of the last user turn's content: "string", or its blocks' types, an image_url block with
	// its URL's host or data type, such as "text, image_url(https://oss.example)".
	Content string
	// ImageURLs and ContextImageURLs are the payload's image_urls and chat_context.imageUrls: "null", or how many
	// URLs and their hosts.
	ImageURLs, ContextImageURLs string
	// ModelConfigSource is the payload's model_config.source, "none" when it has none: Qoder reads an image only
	// with one (decolua/9router#5567).
	ModelConfigSource string
}

// ImageReport reports the chat's images; false when it has none, uploaded or in its last user turn.
func (c Chat) ImageReport() (ImageReport, bool) {
	report := ImageReport{Content: "none"}

	for _, up := range c.Uploads {
		if up.Err != nil {
			report.Uploads = append(report.Uploads, "failed: "+up.Err.Error())
		} else {
			report.Uploads = append(report.Uploads, "ok "+up.Host)
		}
	}

	messages, _ := c.Payload["messages"].([]any)

	hasImage := false

	for i := len(messages) - 1; i >= 0; i-- {
		if msg, ok := messages[i].(map[string]any); ok && msg["role"] == "user" {
			report.Content, hasImage = contentShape(msg["content"])

			break
		}
	}

	chatContext, _ := c.Payload["chat_context"].(map[string]any)
	report.ImageURLs = urlsShape(c.Payload["image_urls"])
	report.ContextImageURLs = urlsShape(chatContext["imageUrls"])

	report.ModelConfigSource = "none"
	if config, ok := c.Payload["model_config"].(map[string]any); ok {
		if source, ok := config["source"].(string); ok && source != "" {
			report.ModelConfigSource = source
		}
	}

	return report, hasImage || len(report.Uploads) > 0 || report.ImageURLs != "null" ||
		report.ContextImageURLs != "null"
}

// contentShape is a content's shape, and whether an image block is in it.
func contentShape(content any) (string, bool) {
	blocks, ok := content.([]any)
	if !ok {
		return fmt.Sprintf("%T", content), false
	}

	parts := make([]string, 0, len(blocks))
	hasImage := false

	for _, item := range blocks {
		block, _ := item.(map[string]any)
		kind, _ := block["type"].(string)

		if url := imageURLOf(block); url != "" {
			kind, hasImage = blockImageURL+"("+hostOf(url)+")", true
		}

		parts = append(parts, kind)
	}

	return strings.Join(parts, ", "), hasImage
}

// urlsShape is an image URL list's shape: "null", or its length and hosts.
func urlsShape(value any) string {
	switch list := value.(type) {
	case nil:
		return "null"
	case []any:
		hosts := make([]string, 0, len(list))

		for _, item := range list {
			s, _ := item.(string)
			hosts = append(hosts, hostOf(s))
		}

		return fmt.Sprintf("%d [%s]", len(list), strings.Join(hosts, ", "))
	default:
		return fmt.Sprintf("%T", value)
	}
}
