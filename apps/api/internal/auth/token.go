package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math/big"
	"net/url"
	"strings"
)

const tokenAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// newToken returns a 32-char random session token (same shape as better-auth's).
func newToken() (string, error) {
	out := make([]byte, 32)
	max := big.NewInt(int64(len(tokenAlphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = tokenAlphabet[n.Int64()]
	}
	return string(out), nil
}

// Signer produces and verifies better-auth style signed tokens: "<token>.<base64 hmac-sha256>".
type Signer struct{ secret []byte }

func NewSigner(secret string) Signer { return Signer{[]byte(secret)} }

func (s Signer) sign(token string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(token))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// Sign returns the signed form of token.
func (s Signer) Sign(token string) string { return token + "." + s.sign(token) }

// Open extracts the raw session token from a bearer/cookie value. A value with
// a "." must carry a valid signature; an unsigned value is accepted as-is
// (the better-auth bearer plugin does the same when requireSignature is off).
func (s Signer) Open(value string) (string, bool) {
	if strings.Contains(value, "%") { // cookie values arrive URL-encoded; base64 '+' must survive otherwise
		if v, err := url.PathUnescape(value); err == nil {
			value = v
		}
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	i := strings.LastIndex(value, ".")
	if i < 0 {
		return value, true
	}
	tok, sig := value[:i], value[i+1:]
	if hmac.Equal([]byte(sig), []byte(s.sign(tok))) {
		return tok, true
	}
	return "", false
}
