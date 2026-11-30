package modelgateway

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
)

// chatTransportError marks a network failure of the provider HTTP exchange.
// The reason can be returned without exposing the upstream address or URL.
type chatTransportError struct {
	error
	reason string
}

func (e *chatTransportError) Unwrap() error { return e.error }

// doChatHTTP classifies errors at the provider HTTP boundary, where request
// building, credential lookup and response conversion cannot produce them.
func doChatHTTP(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err == nil || resp != nil || req.Context().Err() != nil {
		return resp, err
	}

	if call, ok := errors.AsType[*url.Error](err); ok {
		if reason := chatNetworkReason(call.Err); reason != "" {
			err = &chatTransportError{error: err, reason: reason}
		}
	}

	return resp, err
}

func chatNetworkReason(err error) string {
	// net/http's private errors, from transport.go and internal/http2/transport.go.
	switch err.Error() {
	case "net/http: timeout awaiting response headers", "http2: timeout awaiting response headers":
		return "timeout awaiting response headers"
	case "http: server closed idle connection", "http2: client connection lost":
		return "connection closed"
	}

	if network, ok := errors.AsType[net.Error](err); ok && network.Timeout() {
		return "network timeout"
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "DNS lookup failed"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return "connection closed"
	}
	for _, code := range [...]syscall.Errno{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE,
		syscall.ENETDOWN, syscall.ENETRESET, syscall.ENETUNREACH, syscall.EHOSTDOWN, syscall.EHOSTUNREACH,
		syscall.ETIMEDOUT,
	} {
		if errors.Is(err, code) {
			return code.Error()
		}
	}

	return ""
}
