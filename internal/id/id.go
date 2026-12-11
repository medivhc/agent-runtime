// Package id generates prefixed identifiers such as ses_... and turn_....
package id

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

const randomBytes = 16

// Generator is injectable so tests can produce deterministic IDs.
type Generator interface {
	New(prefix string) (string, error)
}

// Crypto is the production generator backed by crypto/rand.
type Crypto struct{}

// New returns the production ID generator.
func New() Generator { return Crypto{} }

// New returns a new prefixed identifier. A missing trailing underscore is
// inserted, so both "ses_" and "ses" produce "ses_<32 hex chars>".
func (Crypto) New(prefix string) (string, error) {
	p, err := normalizePrefix(prefix)
	if err != nil {
		return "", err
	}
	var b [randomBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("id: read random bytes: %w", err)
	}
	return p + hex.EncodeToString(b[:]), nil
}

func normalizePrefix(prefix string) (string, error) {
	if prefix == "" {
		return "", nil
	}
	for _, r := range prefix {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return "", fmt.Errorf("id: invalid prefix %q", prefix)
		}
	}
	if strings.HasSuffix(prefix, "_") || strings.HasSuffix(prefix, "-") {
		return prefix, nil
	}
	return prefix + "_", nil
}
