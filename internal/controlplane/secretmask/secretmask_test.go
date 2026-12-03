package secretmask_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

// Made-up values only: none is a real credential.
const fakeKey = "sk-test-0123456789abcdef"

func TestAReadValueIsMaskedAsGitHubActionsMasksASecret(t *testing.T) {
	m := secretmask.New()
	m.Add(fakeKey)

	assert.Equal(t, "Authorization: Bearer ***", m.String("Authorization: Bearer "+fakeKey))
	assert.Equal(t, "*** and ***", m.String(fakeKey+" and "+fakeKey))
	assert.Equal(t, "nothing here", m.String("nothing here"))
}

func TestOverlappingValuesBecomeOneMask(t *testing.T) {
	m := secretmask.New()
	m.Add("abcdef12")
	m.Add("ef12gh34")

	assert.Equal(t, "x *** y", m.String("x abcdef12gh34 y"))
}

func TestAMultiLineValueIsMaskedWholeAndLineByLine(t *testing.T) {
	m := secretmask.New()
	m.Add("-----BEGIN FAKE KEY-----\r\nAAAAfakekeyline1\nBBBBfakekeyline2\n-----END FAKE KEY-----\n")

	assert.Equal(t, "line: ***", m.String("line: BBBBfakekeyline2"))
	assert.Equal(t, "***\n***", m.String("AAAAfakekeyline1\nBBBBfakekeyline2"))
}

// GitHub Actions' runner masks any non-empty value and each non-empty line of one, however short
// (SecretMasker.cs:78-84, Worker.cs:159-172); its documentation only warns against short ones (toolkit
// docs/commands.md:66). Review round 1 of PR #1789 found a 3-byte value and a 3-byte line kept whole.
func TestShortValuesAndShortLinesAreMaskedAsTheRunnerMasksThem(t *testing.T) {
	m := secretmask.New()
	m.Add("abc")
	m.Add("x\nlonger-line")

	assert.Equal(t, "*** *** ***", m.String("abc x longer-line"))
}

// A JSON document keeps its keys and structure whatever is masked: only its string values are, so a short value
// that is also a key or a word of the protocol (review round 1 of PR #1789: a value "started") breaks nothing.
func TestJSONMasksOnlyStringValues(t *testing.T) {
	m := secretmask.New()
	m.Add("kind")
	m.Add("1")

	out := m.JSON([]byte(`{"kind":"kind of 1","n":1}`))
	require.True(t, json.Valid(out), string(out))
	assert.JSONEq(t, `{"kind":"*** of ***","n":1}`, string(out))
}

func TestJSONStaysValidAndHidesTheEscapedForm(t *testing.T) {
	m := secretmask.New()
	m.Add(`pa"ss\word-fake`)
	m.Add(fakeKey)

	raw := []byte(`{"text":"key ` + fakeKey + `","pw":"pa\"ss\\word-fake","n":12345678901234567890}`)
	out := m.JSON(raw)

	require.True(t, json.Valid(out), string(out))
	assert.NotContains(t, string(out), fakeKey)
	assert.NotContains(t, string(out), `ss\\word`)
	assert.Contains(t, string(out), `"key ***"`)
	assert.Contains(t, string(out), "12345678901234567890", "a large number is kept as written")
}

func TestJSONThatMaskingWouldBreakIsMaskedStringByString(t *testing.T) {
	m := secretmask.New()
	// A value that spans a JSON document's structure: masking its text would cut a quote and a comma away.
	m.Add(`a","b`)

	out := m.JSON([]byte(`{"x":"a","y":"b"}`))
	require.True(t, json.Valid(out), string(out))
}

func TestNothingRegisteredChangesNothing(t *testing.T) {
	var m *secretmask.Masker

	assert.Equal(t, "x", m.String("x"))
	assert.Equal(t, []byte(`{}`), m.JSON([]byte(`{}`)))
	assert.Equal(t, "x", secretmask.New().String("x"))
}

func TestALogLineNeverHoldsAReadValue(t *testing.T) {
	var buf bytes.Buffer

	m := secretmask.New()
	logger := slog.New(m.Handler(slog.NewJSONHandler(&buf, nil)))

	m.Add(fakeKey)
	logger.With(slog.String("early", fakeKey)).Error("calling with "+fakeKey,
		slog.String("header", "Bearer "+fakeKey), slog.Any("error", errors.New("refused "+fakeKey)),
		slog.Group("g", slog.String("inner", fakeKey)), slog.Int("n", 3))

	assert.NotContains(t, buf.String(), fakeKey)
	assert.Contains(t, buf.String(), `"msg":"calling with ***"`)
	assert.Contains(t, buf.String(), `"n":3`)
}
