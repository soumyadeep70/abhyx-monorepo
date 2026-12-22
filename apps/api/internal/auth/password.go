package auth

import "golang.org/x/crypto/bcrypt"

// bcrypt only reads the first 72 bytes. bcryptjs (the original) silently
// truncated; Go's bcrypt errors. Truncating here keeps every existing hash
// verifiable and new hashes interoperable.
const bcryptMaxBytes = 72

func clip(p string) []byte {
	b := []byte(p)
	if len(b) > bcryptMaxBytes {
		b = b[:bcryptMaxBytes]
	}
	return b
}

// HashPassword returns a $2a/$2b bcrypt hash at the given cost.
func HashPassword(plain string, cost int) (string, error) {
	h, err := bcrypt.GenerateFromPassword(clip(plain), cost)
	return string(h), err
}

// VerifyPassword reports whether plain matches hash.
func VerifyPassword(plain, hash string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), clip(plain)) == nil
}
