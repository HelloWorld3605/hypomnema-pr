package modelgateway

import (
	"compress/flate"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// decodeClaudeResponse decompresses an Anthropic answer. Claude requests carry
// the full Accept-Encoding set Claude Code sends ("gzip, deflate, br, zstd");
// Go's transport only decompresses when it added the header itself, so the
// gateway decodes here.
func decodeClaudeResponse(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}

	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if encoding == "" || encoding == "identity" {
		return
	}

	var (
		body    io.Reader
		closers = []io.Closer{resp.Body}
	)

	switch encoding {
	case "gzip":
		decoded, err := gzip.NewReader(resp.Body)
		if err != nil {
			return
		}

		body = decoded
		closers = append(closers, decoded)
	case "deflate":
		decoded := flate.NewReader(resp.Body)
		body = decoded
		closers = append(closers, decoded)
	case "br":
		body = brotli.NewReader(resp.Body)
	case "zstd":
		decoded, err := zstd.NewReader(resp.Body)
		if err != nil {
			return
		}

		body = decoded
		closers = append(closers, zstdCloser{Decoder: decoded})
	default:
		return
	}

	resp.Body = &decodedResponse{Reader: body, closers: closers}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Uncompressed = true
}

type decodedResponse struct {
	io.Reader
	closers []io.Closer
}

func (b *decodedResponse) Close() error {
	var err error

	for _, closer := range b.closers {
		err = errors.Join(err, closer.Close())
	}

	return err
}

type zstdCloser struct{ *zstd.Decoder }

func (z zstdCloser) Close() error {
	z.Decoder.Close()

	return nil
}
