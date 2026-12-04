package claude

// Ported from CLIProxyAPI (https://github.com/router-for-me/CLIProxyAPI),
// internal/runtime/executor/claude_signing.go, at commit c5e4a6d6 (2026-12-04).
// MIT License, Copyright (c) 2025 Luis Pater, Router-For.ME.
//
// Claude Code 2.1.220's final-body CCH: a five-hex xxHash64 of the request body
// with the model's string values emptied and three dispatch-only members
// removed, written into the billing block's `cch=` field. A real Claude OAuth
// credential always signs, on every upstream (config.example.yaml:963-969): a
// downstream Claude Code pointed at a gateway sees a non-first-party base URL
// and omits cch itself, so the gateway regenerates it.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
	cchSeed   uint64 = 0x4D659218E32A3268
	cchLength        = 5
	cchZero          = "00000"
)

// FinalizeCCH inserts a CCH placeholder into the billing block — prepending
// fallbackBilling as system[0] when the body has no billing block and a
// fallback is given — and signs the final body. It changes only the five CCH
// digits.
func FinalizeCCH(body []byte, fallbackBilling string) ([]byte, error) {
	withPlaceholder, err := ensureCCHPlaceholder(body, fallbackBilling)
	if err != nil {
		return nil, err
	}

	return signBody(withPlaceholder)
}

func ensureCCHPlaceholder(body []byte, fallbackBilling string) ([]byte, error) {
	billing, offset, ok := billingText(body)
	if !ok || !strings.HasPrefix(billing, "x-anthropic-billing-header:") {
		if fallbackBilling == "" {
			return body, nil
		}

		var err error
		body, err = prependBillingBlock(body, fallbackBilling)
		if err != nil {
			return nil, err
		}

		billing, offset, ok = billingText(body)
		if !ok {
			return body, nil
		}
	}

	if _, found := cchDigitsOffset(body); found {
		return body, nil
	}

	entrypoint := strings.Index(billing, "cc_entrypoint=")
	if entrypoint < 0 {
		return body, nil
	}

	end := strings.IndexByte(billing[entrypoint:], ';')
	if end < 0 {
		return body, nil
	}

	insertAt := offset + entrypoint + end + 1
	updated := make([]byte, 0, len(body)+len(" cch=00000;"))
	updated = append(updated, body[:insertAt]...)
	updated = append(updated, " cch=00000;"...)
	updated = append(updated, body[insertAt:]...)

	return updated, nil
}

// billingText returns system[0].text and the byte offset of its content
// (inside the quotes, escapes not resolved).
func billingText(body []byte) (string, int, bool) {
	var root item

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()

	if decoder.Decode(&root) != nil {
		return "", 0, false
	}

	system, _ := root["system"].([]any)
	if len(system) == 0 {
		return "", 0, false
	}

	first, _ := system[0].(item)
	text, ok := first["text"].(string)
	if !ok {
		return "", 0, false
	}

	offset, found := rawStringOffset(body, text)
	if !found {
		return "", 0, false
	}

	return text, offset, true
}

// prependBillingBlock puts the fallback billing block before the caller's
// system, as CLIProxyAPI prepends it (prependClaudeBillingSystemBlock).
func prependBillingBlock(body []byte, billingText string) ([]byte, error) {
	var root item

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()

	if decoder.Decode(&root) != nil {
		return nil, fmt.Errorf("reading the body to prepend the billing block")
	}

	block := item{"type": "text", "text": billingText}

	switch system := root["system"].(type) {
	case string:
		root["system"] = []any{block, item{"type": "text", "text": system}}
	case []any:
		root["system"] = append([]any{block}, system...)
	default:
		root["system"] = []any{block}
	}

	return json.Marshal(root)
}

// signBody reproduces Claude Code 2.1.220's final-body CCH.
func signBody(body []byte) ([]byte, error) {
	offset, ok := cchDigitsOffset(body)
	if !ok {
		return body, nil
	}

	unsigned := bytes.Clone(body)
	copy(unsigned[offset:offset+cchLength], cchZero)

	normalized, err := normalizeCCHInput(unsigned)
	if err != nil {
		return nil, fmt.Errorf("normalize Claude CCH input: %w", err)
	}

	cch := fmt.Sprintf("%05x", xxh64(cchSeed, normalized)&0xFFFFF)
	copy(unsigned[offset:offset+cchLength], cch)

	return unsigned, nil
}

// CCH is the five-hex signature of a body, for tests and checks.
func CCH(body []byte) (string, bool) {
	offset, ok := cchDigitsOffset(body)
	if !ok {
		return "", false
	}

	return string(body[offset : offset+cchLength]), true
}

// cchDigitsOffset finds the byte offset of the five CCH digits in the billing
// block, escaping-aware: it walks the JSON string rather than the decoded text.
func cchDigitsOffset(body []byte) (int, bool) {
	var root item

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()

	if decoder.Decode(&root) != nil {
		return 0, false
	}

	system, _ := root["system"].([]any)
	if len(system) == 0 {
		return 0, false
	}

	first, _ := system[0].(item)
	text, ok := first["text"].(string)
	if !ok || !strings.HasPrefix(text, "x-anthropic-billing-header:") {
		return 0, false
	}

	searchFrom := 0
	for {
		relative := strings.Index(text[searchFrom:], "cch=")
		if relative < 0 {
			return 0, false
		}

		prefix := searchFrom + relative
		digits := prefix + len("cch=")
		end := digits + cchLength
		if end < len(text) && text[end] == ';' && isLowerHex([]byte(text[digits:end])) {
			// Locate the same digits in the raw body. The billing text is the
			// first string in the body, and its content is JSON-escaped; walk
			// the raw bytes to the matching opening quote.
			if offset, found := rawStringOffset(body, text); found {
				return offset + digits, true
			}

			return 0, false
		}

		searchFrom = prefix + len("cch=")
	}
}

// rawStringOffset finds the raw byte offset of a decoded JSON string's content
// in the body. The billing header contains none of the characters JSON escapes.
func rawStringOffset(body []byte, text string) (int, bool) {
	if strings.ContainsAny(text, "\"\\\n\r\t") {
		return 0, false
	}

	needle := []byte(`"` + text + `"`)
	at := bytes.Index(body, needle)
	if at < 0 {
		return 0, false
	}

	return at + 1, true
}

func isLowerHex(value []byte) bool {
	if len(value) != cchLength {
		return false
	}

	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}

	return true
}

// normalizeCCHInput builds the hash view without reserializing JSON. Model
// string values are emptied, while dispatch-only members are omitted.
func normalizeCCHInput(body []byte) ([]byte, error) {
	if !json.Valid(body) {
		return nil, fmt.Errorf("invalid JSON body")
	}

	scanner := cchJSONScanner{body: body, edits: make([]cchNormalizationEdit, 0)}
	if err := scanner.parseValue(true); err != nil {
		return nil, err
	}

	scanner.skipWhitespace()
	if scanner.pos != len(body) {
		return nil, fmt.Errorf("unexpected JSON data at byte %d", scanner.pos)
	}

	sort.Slice(scanner.edits, func(i, j int) bool {
		return scanner.edits[i].start < scanner.edits[j].start
	})

	normalized := make([]byte, 0, len(body))

	last := 0
	for _, edit := range scanner.edits {
		if edit.start < last || edit.end > len(body) {
			return nil, fmt.Errorf("overlapping CCH normalization edit at byte %d", edit.start)
		}

		normalized = append(normalized, body[last:edit.start]...)
		last = edit.end
	}

	normalized = append(normalized, body[last:]...)

	return normalized, nil
}

type cchNormalizationEdit struct {
	start int
	end   int
}

type cchJSONMember struct {
	start       int
	end         int
	commaBefore int
	commaAfter  int
	excluded    bool
}

type cchJSONScanner struct {
	body  []byte
	pos   int
	edits []cchNormalizationEdit
}

func (scanner *cchJSONScanner) parseValue(collect bool) error {
	scanner.skipWhitespace()
	if scanner.pos >= len(scanner.body) {
		return fmt.Errorf("missing JSON value at byte %d", scanner.pos)
	}

	switch scanner.body[scanner.pos] {
	case '{':
		return scanner.parseObject(collect)
	case '[':
		return scanner.parseArray(collect)
	case '"':
		_, _, err := scanner.parseString()

		return err
	default:
		start := scanner.pos
		for scanner.pos < len(scanner.body) {
			switch scanner.body[scanner.pos] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				if scanner.pos == start {
					return fmt.Errorf("missing JSON value at byte %d", start)
				}

				return nil
			default:
				scanner.pos++
			}
		}

		if scanner.pos == start {
			return fmt.Errorf("missing JSON value at byte %d", start)
		}

		return nil
	}
}

func (scanner *cchJSONScanner) parseObject(collect bool) error {
	scanner.pos++
	scanner.skipWhitespace()

	if scanner.consume('}') {
		return nil
	}

	members := make([]cchJSONMember, 0)
	commaBefore := -1

	for {
		scanner.skipWhitespace()

		memberStart := scanner.pos
		keyStart, keyEnd, err := scanner.parseString()
		if err != nil {
			return err
		}

		scanner.skipWhitespace()
		if !scanner.consume(':') {
			return fmt.Errorf("missing object colon at byte %d", scanner.pos)
		}

		scanner.skipWhitespace()

		key := scanner.body[keyStart:keyEnd]
		excluded := collect && isCCHExcludedKey(key)

		isModel := collect && bytes.Equal(key, []byte(`"model"`))
		if isModel && scanner.pos < len(scanner.body) && scanner.body[scanner.pos] == '"' {
			valueStart, valueEnd, errString := scanner.parseString()
			if errString != nil {
				return errString
			}

			scanner.addEdit(valueStart+1, valueEnd-1)
		} else if err = scanner.parseValue(collect && !excluded); err != nil {
			return err
		}

		memberEnd := scanner.pos
		scanner.skipWhitespace()

		commaAfter := -1
		if scanner.consume(',') {
			commaAfter = scanner.pos - 1
		}

		members = append(members, cchJSONMember{
			start: memberStart, end: memberEnd, commaBefore: commaBefore, commaAfter: commaAfter, excluded: excluded,
		})

		if commaAfter >= 0 {
			commaBefore = commaAfter

			continue
		}

		if !scanner.consume('}') {
			return fmt.Errorf("missing object end at byte %d", scanner.pos)
		}

		break
	}

	if collect {
		scanner.addExcludedMemberEdits(members)
	}

	return nil
}

func (scanner *cchJSONScanner) parseArray(collect bool) error {
	scanner.pos++
	scanner.skipWhitespace()

	if scanner.consume(']') {
		return nil
	}

	for {
		if err := scanner.parseValue(collect); err != nil {
			return err
		}

		scanner.skipWhitespace()
		if scanner.consume(',') {
			continue
		}

		if !scanner.consume(']') {
			return fmt.Errorf("missing array end at byte %d", scanner.pos)
		}

		return nil
	}
}

func (scanner *cchJSONScanner) parseString() (start, end int, err error) {
	if scanner.pos >= len(scanner.body) || scanner.body[scanner.pos] != '"' {
		return 0, 0, fmt.Errorf("missing JSON string at byte %d", scanner.pos)
	}

	start = scanner.pos
	scanner.pos++

	for scanner.pos < len(scanner.body) {
		switch scanner.body[scanner.pos] {
		case '\\':
			scanner.pos += 2
		case '"':
			scanner.pos++

			return start, scanner.pos, nil
		default:
			scanner.pos++
		}
	}

	return 0, 0, fmt.Errorf("unterminated JSON string at byte %d", start)
}

func (scanner *cchJSONScanner) addExcludedMemberEdits(members []cchJSONMember) {
	for start := 0; start < len(members); {
		if !members[start].excluded {
			start++

			continue
		}

		end := start
		for end+1 < len(members) && members[end+1].excluded {
			end++
		}

		switch {
		case end+1 < len(members):
			scanner.addEdit(members[start].start, members[end].commaAfter+1)
		case start > 0 && end > start:
			// Claude Code 2.1.220 leaves the preceding comma in its hash view
			// when an object ends with multiple consecutive dispatch members.
			scanner.addEdit(members[start].start, members[end].end)
		case start > 0:
			scanner.addEdit(members[start].commaBefore, members[end].end)
		default:
			scanner.addEdit(members[start].start, members[end].end)
		}

		start = end + 1
	}
}

func (scanner *cchJSONScanner) addEdit(start, end int) {
	if start >= end {
		return
	}

	scanner.edits = append(scanner.edits, cchNormalizationEdit{start: start, end: end})
}

func (scanner *cchJSONScanner) skipWhitespace() {
	for scanner.pos < len(scanner.body) {
		switch scanner.body[scanner.pos] {
		case ' ', '\t', '\r', '\n':
			scanner.pos++
		default:
			return
		}
	}
}

func (scanner *cchJSONScanner) consume(character byte) bool {
	if scanner.pos >= len(scanner.body) || scanner.body[scanner.pos] != character {
		return false
	}

	scanner.pos++

	return true
}

func isCCHExcludedKey(key []byte) bool {
	switch string(key) {
	case `"max_tokens"`, `"fallbacks"`, `"fallback_credit_token"`:
		return true
	default:
		return false
	}
}
