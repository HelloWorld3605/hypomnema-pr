package qoder

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5" //nolint:gosec // COSY's signature and body hash are MD5, as qodercli makes them (qoder.go md5Hex)
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// COSY signing, ported from 9router-go qoder.go (buildQoderCosyHeaders, aesEncryptCBCBase64, rsaEncryptBase64,
// qoderCosySigPath) and qoder_queue.go (QoderDeriveMachineID), themselves ports of 9Router's
// open-sse/shared/qoder/cosy.js. The user's identity is AES-128-CBC encrypted under a fresh 16-character key, which
// is also the IV; the key is wrapped with Qoder's RSA public key; the signature is an MD5 over the payload, the
// wrapped key, the time, the body and the path.

// publicKeyPEM is Qoder's RSA public key, as qodercli carries it (qoder.go qoderRSAPublicKeyPEM).
const publicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

// cosyVersion is the COSY version qodercli announces.
const cosyVersion = "1.0.0"

// Creds is the identity a COSY signature is bound to (qoder.go QoderCosyCreds): the account's user id and a token
// that signs, a job token for a PAT's account. Qoder refuses a signature made for another account.
type Creds struct {
	UserID    string
	AuthToken string
	Name      string
	Email     string
	// MachineID is the machine the calls come from; empty derives a stable one from the user id.
	MachineID string
}

// ErrNoIdentity says a signature was asked for without a user id or a token (qoder.go buildQoderCosyHeaders: a
// signature over a made-up account reads as an expired login instead of the real problem).
var ErrNoIdentity = errors.New("qoder: COSY signing needs the account's user id and token")

// signing is what one signature draws: the AES key (also the IV), the request id and the time. Sign draws them;
// a test fixes them (signWith).
type signing struct {
	key       string
	requestID string
	at        time.Time
	// wrap wraps the AES key with Qoder's public key.
	wrap func(key []byte) (string, error)
}

// Sign returns the COSY headers of a call to requestURL whose body is body (the encoded bytes for the chat), as
// 9router-go's buildQoderCosyHeaders makes them, at now. sigBody, when not nil, is what the signature and
// Cosy-Bodyhash cover in the body's place, while Cosy-Bodylength stays the body's length: the image upload signs its
// length written out (9Router PR #5476, attachments.js defaultUploadImage).
func Sign(body []byte, requestURL string, creds Creds, now time.Time, sigBody []byte) (map[string]string, error) {
	// The AES key is drawn first, then the RSA padding, then the request id: the order 9router-go draws them in, so a
	// test that fixes crypto/rand's stream gets its bytes (testing/cryptotest).
	key, err := newUUID()
	if err != nil {
		return nil, err
	}

	wrapped, err := wrapKey([]byte(key[:16]))
	if err != nil {
		return nil, err
	}

	requestID, err := newUUID()
	if err != nil {
		return nil, err
	}

	return signWith(body, requestURL, creds, sigBody, signing{
		key: key[:16], requestID: requestID, at: now,
		wrap: func([]byte) (string, error) { return wrapped, nil },
	})
}

func signWith(body []byte, requestURL string, creds Creds, sigBody []byte, s signing) (map[string]string, error) {
	if creds.UserID == "" || creds.AuthToken == "" {
		return nil, ErrNoIdentity
	}

	info, err := marshal(struct {
		UID   string `json:"uid"`
		Token string `json:"security_oauth_token"`
		Name  string `json:"name"`
		AID   string `json:"aid"`
		Email string `json:"email"`
	}{creds.UserID, creds.AuthToken, creds.Name, "", creds.Email})
	if err != nil {
		return nil, err
	}

	sealed, err := encryptCBC(info, []byte(s.key))
	if err != nil {
		return nil, err
	}

	wrapped, err := s.wrap([]byte(s.key))
	if err != nil {
		return nil, err
	}

	payload, err := marshal(struct {
		Version     string `json:"version"`
		RequestID   string `json:"requestId"`
		Info        string `json:"info"`
		CosyVersion string `json:"cosyVersion"`
		IDEVersion  string `json:"ideVersion"`
	}{"v1", s.requestID, sealed, cosyVersion, ""})
	if err != nil {
		return nil, err
	}

	payloadB64 := base64.StdEncoding.EncodeToString(payload)
	timestamp := strconv.FormatInt(s.at.Unix(), 10)
	path := sigPath(requestURL)

	if sigBody == nil {
		sigBody = body
	}

	machine := creds.MachineID
	if machine == "" {
		machine = MachineID(creds.UserID)
	}

	return map[string]string{
		"Authorization":          "Bearer COSY." + payloadB64 + "." + signature(payloadB64, wrapped, timestamp, sigBody, path),
		"Cosy-Key":               wrapped,
		"Cosy-User":              creds.UserID,
		"Cosy-Date":              timestamp,
		"Cosy-Version":           cosyVersion,
		"Cosy-Machineid":         machine,
		"Cosy-Machinetoken":      machine,
		"Cosy-Machinetype":       "5",
		"Cosy-Machineos":         "x86_64_windows",
		"Cosy-Clienttype":        "5",
		"Cosy-Clientip":          "127.0.0.1",
		"Cosy-Bodyhash":          md5Hex(sigBody),
		"Cosy-Bodylength":        strconv.Itoa(len(body)),
		"Cosy-Sigpath":           path,
		"Cosy-Data-Policy":       "disagree",
		"Cosy-Organization-Id":   "",
		"Cosy-Organization-Tags": "",
		"Login-Version":          "v2",
		"X-Request-Id":           s.requestID,
	}, nil
}

// signature is COSY's MD5 over the payload, the wrapped key, the time, the body and the path, a line each
// (qoder.go buildQoderCosyHeaders sigInput).
func signature(payloadB64, wrapped, timestamp string, body []byte, path string) string {
	return md5Hex([]byte(payloadB64 + "\n" + wrapped + "\n" + timestamp + "\n" + string(body) + "\n" + path))
}

// sigPath is the request's path with its leading /algo taken off (qoder.go qoderCosySigPath).
func sigPath(requestURL string) string {
	u, err := url.Parse(requestURL)
	if err != nil {
		return requestURL
	}

	path := u.Path
	if path == "" {
		path = requestURL
	}

	return strings.TrimPrefix(path, "/algo")
}

// MachineID is the stable machine id of a user, formatted as a UUID, so every call of one account presents the
// same machine and keeps its place in Qoder's queue (qoder_queue.go QoderDeriveMachineID).
func MachineID(seed string) string {
	sum := sha256.Sum256([]byte("qoder-machine\x00" + seed))
	h := hex.EncodeToString(sum[:])

	return strings.Join([]string{h[0:8], h[8:12], "5" + h[13:16], "a" + h[17:20], h[20:32]}, "-")
}

// encryptCBC is AES-128-CBC with PKCS#7 padding and the key as its IV, in base64 (qoder.go aesEncryptCBCBase64).
func encryptCBC(plain, key []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("qoder: the AES key: %w", err)
	}

	padding := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(bytes.Clone(plain), bytes.Repeat([]byte{byte(padding)}, padding)...)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, key).CryptBlocks(out, padded)

	return base64.StdEncoding.EncodeToString(out), nil
}

// wrapKey encrypts the AES key with Qoder's public key, PKCS#1 v1.5, in base64 (qoder.go rsaEncryptBase64).
func wrapKey(key []byte) (string, error) {
	block, _ := pem.Decode([]byte(publicKeyPEM))
	if block == nil {
		return "", errors.New("qoder: the public key is not PEM")
	}

	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("qoder: the public key: %w", err)
	}

	pub, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("qoder: the public key is not RSA")
	}

	//nolint:staticcheck // COSY wraps its key with PKCS#1 v1.5, as qodercli does (qoder.go rsaEncryptBase64).
	sealed, err := rsa.EncryptPKCS1v15(rand.Reader, pub, key)
	if err != nil {
		return "", fmt.Errorf("qoder: wrapping the key: %w", err)
	}

	return base64.StdEncoding.EncodeToString(sealed), nil
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec // COSY's hashes are MD5 (qoder.go md5Hex)

	return hex.EncodeToString(sum[:])
}

// newHexID is a random UUID's 32 hex digits, without its dashes (attachments.js uuidv4().replace(/-/g, "")).
func newHexID() (string, error) {
	id, err := newUUID()

	return strings.ReplaceAll(id, "-", ""), err
}

// newUUID is a random version 4 UUID, drawn as github.com/google/uuid's New draws one (16 bytes of crypto/rand).
func newUUID() (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", fmt.Errorf("qoder: drawing an id: %w", err)
	}

	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80

	h := hex.EncodeToString(b[:])

	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

// marshal is JSON with no HTML escaping, as JavaScript's JSON.stringify writes it (9Router cosy.js).
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("qoder: encoding: %w", err)
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// The body's encoding, ported from 9router-go qoder_encoding.go (QoderEncodeBody), itself a port of qoder2api's
// QoderEncoding.java: base64, the thirds reordered tail, middle, head, and each character put through Qoder's
// alphabet. Qoder sits behind a WAF that matches plain bodies; the chat endpoint decodes it because its URL says
// Encode=1, and the signature covers the encoded bytes.

const (
	stdAlphabet    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	customAlphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
)

var charMap = func() [128]byte {
	var table [128]byte
	for i := range table {
		table[i] = '-'
	}

	for i := range len(stdAlphabet) {
		table[stdAlphabet[i]] = customAlphabet[i]
	}

	table['='] = '$'

	return table
}()

// Encode encodes a chat body for the wire; what it returns is what is hashed and signed.
func Encode(plain []byte) []byte {
	std := []byte(base64.StdEncoding.EncodeToString(plain))

	n := len(std)
	if n == 0 {
		return []byte{}
	}

	third := n / 3
	out := make([]byte, 0, n)
	out = append(out, std[n-third:]...)
	out = append(out, std[third:n-third]...)
	out = append(out, std[:third]...)

	for i, c := range out {
		if c < 128 && charMap[c] != '-' {
			out[i] = charMap[c]
		}
	}

	return out
}
