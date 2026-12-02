package qoder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// The PAT's exchange for a job token, ported from 9router-go qoder_credentials.go (ExchangeQoderJobToken,
// FetchQoderUserID) and qoder.go (qoderResolveCredential): a PAT cannot sign, so it is traded for a job token at
// openapi's jobToken/exchange, a plain JSON POST, and the job token's user id is read from /userinfo. 9router-go
// exchanges on every request; the job token is kept here until it ends, as 9Router (qoderModels.js
// resolvePatCredential: a day by default, again 5 minutes before the end) and OmniRoute (qoderCli.ts
// resolveQoderJobToken, parseQoderJobTokenResponse: expires_in in seconds or milliseconds, between a minute and a
// day; invalidateQoderJobToken after a refusal) keep it.

const (
	// jobTokenLife is a job token's life when the exchange names none, and its longest (OmniRoute
	// QODER_JOB_TOKEN_DEFAULT_TTL_MS, QODER_JOB_TOKEN_MAX_TTL_MS: "never trust the upstream TTL beyond the documented
	// ~24h job-token life", 9router#4516).
	jobTokenLife    = 23 * time.Hour
	jobTokenLongest = 24 * time.Hour
	// jobTokenShortest is the shortest life believed (QODER_JOB_TOKEN_MIN_TTL_MS).
	jobTokenShortest = time.Minute
	// jobTokenMillis is above any expires_in in seconds: a larger one is in milliseconds
	// (QODER_JOB_TOKEN_MS_THRESHOLD).
	jobTokenMillis = 1e7
	// jobTokenEarly is how long before its end a job token is exchanged again (9Router PAT_REFRESH_BUFFER_MS).
	jobTokenEarly = 5 * time.Minute
)

// RefusedError is Qoder's 401 or 403 to the exchange or the user info: the PAT (or the token) is not accepted.
type RefusedError struct {
	Status int
	// Message is Qoder's own words, cut short.
	Message string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("qoder refused the token (%d): %s", e.Status, e.Message)
}

// jobTokens are the job tokens of the PATs, by the PAT's hash, while the process runs.
type jobTokens struct {
	mu     sync.Mutex
	tokens map[string]heldToken
	flight singleflight.Group
}

type heldToken struct {
	creds Creds
	until time.Time
}

func newJobTokens() *jobTokens { return &jobTokens{tokens: map[string]heldToken{}} }

func secretKey(secret string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(secret)))

	return hex.EncodeToString(sum[:])
}

// Credentials are what a pasted token signs with: for a PAT, its job token and the user id /userinfo names, kept
// until the job token is near its end; any other token signs as it is, with its user id.
func (c *Client) Credentials(ctx context.Context, secret string) (Creds, error) {
	secret = strings.TrimSpace(secret)
	key := secretKey(secret)

	c.jobs.mu.Lock()
	held, ok := c.jobs.tokens[key]
	c.jobs.mu.Unlock()

	if ok && c.now().Add(jobTokenEarly).Before(held.until) {
		return held.creds, nil
	}

	// One exchange answers every request that waits for it, as OmniRoute's qoderJobTokenPending does.
	got, err, _ := c.jobs.flight.Do(key, func() (any, error) {
		return c.resolve(context.WithoutCancel(ctx), secret)
	})
	if err != nil {
		return Creds{}, err
	}

	fresh, _ := got.(heldToken)

	c.jobs.mu.Lock()
	c.jobs.tokens[key] = fresh
	c.jobs.mu.Unlock()

	return fresh.creds, nil
}

// Forget drops the job token of a secret, after Qoder refused it, so the next call exchanges the PAT again
// (OmniRoute invalidateQoderJobToken, 9router#4516).
func (c *Client) Forget(secret string) {
	c.jobs.mu.Lock()
	defer c.jobs.mu.Unlock()

	delete(c.jobs.tokens, secretKey(secret))
}

func (c *Client) resolve(ctx context.Context, secret string) (heldToken, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	token, life := secret, jobTokenLife

	if IsPAT(secret) {
		var err error
		if token, life, err = c.exchange(ctx, secret); err != nil {
			return heldToken{}, err
		}
	}

	user, err := c.userID(ctx, token)
	if err != nil {
		return heldToken{}, err
	}

	return heldToken{creds: Creds{UserID: user, AuthToken: token}, until: c.now().Add(life)}, nil
}

// exchange trades a PAT for a job token and its life (qoder_credentials.go ExchangeQoderJobToken, with OmniRoute's
// reading of the answer).
func (c *Client) exchange(ctx context.Context, pat string) (string, time.Duration, error) {
	body, err := json.Marshal(map[string]string{"personal_token": pat})
	if err != nil {
		return "", 0, fmt.Errorf("qoder: the exchange's body: %w", err)
	}

	answer, err := c.call(ctx, http.MethodPost, c.endpoints.OpenAPI+exchangePath, map[string]string{
		"Content-Type": "application/json", "Accept": "application/json", "User-Agent": userAgent,
		"Cosy-Version": cosyVersion, "Cosy-Clienttype": "5",
	}, body)
	if err != nil {
		return "", 0, fmt.Errorf("qoder: exchanging the PAT: %w", withoutSecret(err, pat))
	}

	return readJobToken(answer)
}

// readJobToken reads the exchange's answer as OmniRoute does (parseQoderJobTokenResponse): the first jt- token of
// job_token, jobToken, jt or token, at the top or under data, and its expires_in.
func readJobToken(answer []byte) (string, time.Duration, error) {
	var root map[string]any
	if err := json.Unmarshal(answer, &root); err != nil {
		return "", 0, errors.New("qoder: the PAT's exchange answered no JSON")
	}

	data, _ := root["data"].(map[string]any)

	var token string

	for _, from := range []map[string]any{root, data} {
		for _, name := range []string{"job_token", "jobToken", "jt", "token"} {
			if s, ok := from[name].(string); ok && token == "" && strings.HasPrefix(strings.TrimSpace(s), jobPrefix) {
				token = strings.TrimSpace(s)
			}
		}
	}

	if token == "" {
		return "", 0, errors.New("qoder: the PAT's exchange returned no job token")
	}

	life := jobTokenLife

	for _, from := range []map[string]any{root, data} {
		for _, name := range []string{"expires_in", "expiresIn"} {
			if n, ok := from[name].(float64); ok && n > 0 && life == jobTokenLife {
				if n > jobTokenMillis {
					life = time.Duration(n) * time.Millisecond
				} else {
					life = time.Duration(n * float64(time.Second))
				}

				life = min(max(life, jobTokenShortest), jobTokenLongest)
			}
		}
	}

	return token, life, nil
}

// userID is the user a token belongs to, from /userinfo, which has spelled it id, userId and user_id
// (qoder_credentials.go FetchQoderUserID).
func (c *Client) userID(ctx context.Context, token string) (string, error) {
	answer, err := c.call(ctx, http.MethodGet, c.endpoints.OpenAPI+userInfoPath, map[string]string{
		"Authorization": "Bearer " + token, "Accept": "application/json", "User-Agent": userAgent,
	}, nil)
	if err != nil {
		return "", fmt.Errorf("qoder: reading whose the token is: %w", withoutSecret(err, token))
	}

	var who struct {
		ID     string `json:"id"`
		UserID string `json:"userId"`
		Alt    string `json:"user_id"`
	}

	if err := json.Unmarshal(answer, &who); err != nil {
		return "", errors.New("qoder: the user info answered no JSON")
	}

	for _, id := range []string{who.ID, who.UserID, who.Alt} {
		if id = strings.TrimSpace(id); id != "" {
			return id, nil
		}
	}

	return "", errors.New("qoder: the user info named no user")
}

// call sends one call that is not the chat's stream and reads its answer; a 401 or 403 is a *RefusedError, another
// status that is not 2xx an error with Qoder's words.
func (c *Client) call(
	ctx context.Context, method, address string, headers map[string]string, body []byte,
) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return nil, err
	}

	for name, value := range headers {
		req.Header.Set(name, value)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return nil, err
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, &RefusedError{Status: resp.StatusCode, Message: clip(string(answer))}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, &StatusError{Status: resp.StatusCode, Message: clip(string(answer))}
	}

	return answer, nil
}

// withoutSecret is err with a secret Qoder said back taken out of its words, which are kept as an account's reason.
func withoutSecret(err error, secret string) error {
	var refused *RefusedError
	if errors.As(err, &refused) {
		refused.Message = strings.ReplaceAll(refused.Message, secret, "[token]")
	}

	var status *StatusError
	if errors.As(err, &status) {
		status.Message = strings.ReplaceAll(status.Message, secret, "[token]")
	}

	return err
}

// StatusError is a status other than 2xx, 401 and 403 to a call that is not the chat's stream.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("qoder answered %d: %s", e.Status, e.Message)
}

// clip cuts Qoder's words short for an error, as 9router-go keeps 200 characters (qoderTruncate).
func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 200 {
		return s
	}

	return s[:200] + "..."
}
