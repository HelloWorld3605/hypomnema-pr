// Package policyrefusal tells a provider's refusal of a request for its safety policy (issue #1413), the one reading
// the node's Codex runtime and the model gateway share. Such a refusal is the request's, not the account's or the
// model's: it is never retried, rests no account and moves the request nowhere, as Codex never retries its typed
// CyberPolicy and BioPolicy errors (codex-rs/protocol/src/error.rs, RetryPolicy::Never).
//
// The provider's typed code is read first: OpenAI's cyber_policy and bio_policy, as Codex maps them
// (codex-rs/codex-api/src/error.rs and api_bridge.rs). Without one, the provider's own refusal words are: Codex's
// fallback messages for those codes (api_bridge.rs CYBER_POLICY_FALLBACK_MESSAGE and BIO_POLICY_FALLBACK_MESSAGE,
// error.rs, core/tests/suite/safety_check_downgrade.rs) and the phrases Hermes matches in OpenAI's message
// (agent/error_classifier.py _CONTENT_POLICY_BLOCKED_PATTERNS, "flagged for possible cybersecurity risk" and
// "trusted access for cyber"). The code's bare name in other words, such as an issue that mentions it, is no refusal.
package policyrefusal

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Class is the failure class of a Dispatch the provider refused, and the refusal a gateway usage row records.
const Class = "policy_refusal"

// Kind is which safety policy refused a request.
type Kind string

// The kinds, empty for no refusal.
const (
	None  Kind = ""
	Cyber Kind = "cyber"
	Bio   Kind = "bio"
)

// codes are the provider's typed codes, lowercased.
var codes = map[string]Kind{"cyber_policy": Cyber, "bio_policy": Bio}

// words are the provider's refusal sentences, matched whole.
var words = regexp.MustCompile(`(?i)flagged for (?:possible cybersecurity risk|potentially high-risk cyber activity|` +
	`possible biological risk)|trusted access for cyber program`)

// OfCode is the kind a provider's typed code names; None for any other code.
func OfCode(code string) Kind {
	return codes[strings.ToLower(strings.TrimSpace(code))]
}

// OfCodes is the kind the first refusal code among codes names.
func OfCodes(list ...string) Kind {
	for _, c := range list {
		if k := OfCode(c); k != None {
			return k
		}
	}

	return None
}

// OfWords is the kind the provider's refusal sentences in text name.
func OfWords(text string) Kind {
	m := words.FindString(text)

	switch {
	case m == "":
		return None
	case strings.Contains(strings.ToLower(m), "biological"):
		return Bio
	default:
		return Cyber
	}
}

// OfText is the kind of refusal a client's error text names: a typed code in an error body it quotes, as Codex prints
// an answer it did not map ("unexpected status 400 Bad Request: {…}", codex-rs/protocol/src/error.rs
// UnexpectedResponseError), else the provider's refusal words.
func OfText(text string) Kind {
	if k := quotedCode(text); k != None {
		return k
	}

	return OfWords(text)
}

// maxBodies is how many JSON objects OfText reads in one text.
const maxBodies = 8

// quotedCode is the refusal code of the first error body in text that names one.
func quotedCode(text string) Kind {
	rest := text

	for range maxBodies {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			return None
		}

		var body struct {
			Code  any `json:"code"`
			Type  any `json:"type"`
			Error any `json:"error"`
		}

		dec := json.NewDecoder(strings.NewReader(rest[i:]))
		if dec.Decode(&body) == nil {
			if k := OfCodes(str(body.Code), str(body.Type)); k != None {
				return k
			}

			if inner, ok := body.Error.(map[string]any); ok {
				if k := OfCodes(str(inner["code"]), str(inner["type"])); k != None {
					return k
				}
			}
		}

		rest = rest[i+1:]
	}

	return None
}

func str(v any) string {
	s, _ := v.(string)

	return s
}

// AccessURL is where the owner may ask the provider for access to the work it refused, as Codex shows it beside the
// refusal: the Trusted Access for Cyber program (codex-rs/tui/src/chatwidget.rs, "join the Trusted Access for Cyber
// program: https://chatgpt.com/cyber"), and for a biological refusal the page Codex links to learn more
// (codex-rs/tui/src/history_cell/notices.rs, SAFETY_ACCESS_BLOCK_LEARN_MORE_URL).
func AccessURL(k Kind) string {
	switch k {
	case Cyber:
		return "https://chatgpt.com/cyber"
	case Bio:
		return "https://help.openai.com/en/articles/20001326"
	default:
		return ""
	}
}
