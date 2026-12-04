// Package qoder is how the control plane reaches Qoder (issue #1736): a Personal Access Token the owner pastes is
// exchanged for a job token, every call to Qoder's model service is COSY-signed as `qodercli` signs it, the chat body
// is Qoder's own payload encoded for its WAF, and Qoder's event stream, whose every frame wraps an OpenAI chunk in an
// envelope, is read back as OpenAI's chat chunks. The model gateway's adapter and the subscription's model list and
// quota both use it.
//
// It is ported from 9router-go (https://github.com/luqman-v1/9router-go at 1ff84c8b, MIT),
// internal/proxy/executor/qoder*.go, with the job token's cache of 9Router (https://github.com/decolua/9router at
// 5ae63d2, MIT; open-sse/services/qoderModels.js) and OmniRoute (https://github.com/diegosouzapw/OmniRoute at
// fbeedfab0f, MIT; open-sse/services/qoderCli.ts), OmniRoute's mapping of the 10605 envelope
// (open-sse/executors/qoder.ts unwrapQoderEnvelope, #3510), and the image upload's shape and the image chat's
// model_config source of 9Router's pull request #5476 (at 19a7d87, open; decolua/9router#5567). See third_party/9router-go/NOTICE,
// third_party/9router/NOTICE and third_party/omniroute/NOTICE for the files and their notices.
//
// Only Qoder's international deployment (qoder.sh) is reached; the CN region, the OAuth device login and the daily
// check-in are left out (issue #1736).
package qoder

import (
	"net/http"
	"strings"
	"time"
)

// Endpoints are the origins of Qoder's international deployment (9router-go qoder_endpoints.go QoderEndpointsFor,
// qoderInferenceHost); a test names its own.
type Endpoints struct {
	// OpenAPI serves the PAT exchange, the user info and the quota.
	OpenAPI string
	// Jobs serves the model service to a job token (jt-…): api3 refuses one with "Login expired" (403), and
	// qodercli is served from api2 (qoder_endpoints.go qoderJobTokenPrefix).
	Jobs string
	// Devices serves the model service to any other token, a device token (dt-…).
	Devices string
	// Center takes the image upload, as qodercli sends it; the model service's hosts answer it 403 "Signature
	// invalid" (9Router PR #5476, constants.js QODER_REGION_BASES center; decolua/9router#5567).
	Center string
}

// International is Qoder's international deployment, the only one reached (issue #1736).
var International = Endpoints{
	OpenAPI: "https://openapi.qoder.sh",
	Jobs:    "https://api2.qoder.sh",
	Devices: "https://api3.qoder.sh",
	Center:  "https://center.qoder.sh",
}

// The paths, under their origins (qoder_endpoints.go; 9router-go internal/handlers/dashboard/usage_providers.go:1239
// for the quota; 9Router PR #5476 constants.js for the image upload).
const (
	exchangePath  = "/api/v1/jobToken/exchange"
	userInfoPath  = "/api/v1/userinfo"
	quotaPath     = "/api/v2/quota/usage"
	modelListPath = "/algo/api/v2/model/list"
	// ChatSigPath is the COSY-signed inference path, under /algo (QoderChatSigPath).
	ChatSigPath = "/api/v2/service/pro/sse/agent_chat_generation"
	// imageUploadSigPath is the COSY-signed image upload path, under /algo on the center host
	// (QODER_IMAGE_UPLOAD_SIG_PATH).
	imageUploadSigPath = "/api/v2/image/upload"
	// chatQuery is the query the chat endpoint is called with: Encode=1 tells it the body is encoded
	// (qoder.go qoderChatURL).
	chatQuery = "?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
)

const (
	// userAgent is what qodercli announces; Qoder's WAF answers a default Go User-Agent with a bare 403
	// (qoder_credentials.go qoderProbeUserAgent).
	userAgent = "qodercli/1.0.0"
	// patPrefix marks a Personal Access Token and jobPrefix a job token (qoder_catalog.go qoderPatPrefix,
	// qoder_endpoints.go qoderJobTokenPrefix).
	patPrefix = "pt-"
	jobPrefix = "jt-"
	// callTimeout bounds one call that is not the chat's stream (qoder_catalog.go qoderCatalogTimeout).
	callTimeout = 30 * time.Second
	// maxAnswerBytes bounds the answer of a call that is not the chat's stream (qoderMaxCatalogBytes).
	maxAnswerBytes = 2 << 20
)

// IsPAT reports whether a token is a Personal Access Token, which must be exchanged before it signs anything
// (qoder_catalog.go IsQoderPAT).
func IsPAT(token string) bool { return strings.HasPrefix(strings.TrimSpace(token), patPrefix) }

// Client calls Qoder. Its zero value is not usable: make one with New.
type Client struct {
	http      *http.Client
	endpoints Endpoints
	now       func() time.Time
	jobs      *jobTokens
	catalogs  *catalogs
}

// New returns a client of Qoder at endpoints (International unless a test names its own), sending its calls with
// client and reading the time from now.
func New(client *http.Client, endpoints Endpoints, now func() time.Time) *Client {
	if client == nil {
		client = &http.Client{Timeout: callTimeout}
	}

	trim := func(s string) string { return strings.TrimRight(s, "/") }

	return &Client{
		http: client, now: now,
		endpoints: Endpoints{
			OpenAPI: trim(endpoints.OpenAPI), Jobs: trim(endpoints.Jobs), Devices: trim(endpoints.Devices),
			Center: trim(endpoints.Center),
		},
		jobs: newJobTokens(), catalogs: newCatalogs(),
	}
}

// inference is the origin of the model service for a token (qoder.go qoderInferenceHost).
func (c *Client) inference(token string) string {
	if strings.HasPrefix(token, jobPrefix) {
		return c.endpoints.Jobs
	}

	return c.endpoints.Devices
}

// ChatURL is the address of the chat endpoint for a token.
func (c *Client) ChatURL(token string) string {
	return c.inference(token) + "/algo" + ChatSigPath + chatQuery
}

// SetTransport puts every call of the client behind rt (issue #1825): the subscription's account egress.
func (c *Client) SetTransport(rt http.RoundTripper) {
	if c.http == nil {
		c.http = &http.Client{Timeout: callTimeout}
	}

	c.http.Transport = rt
}
