// Package id generates prefixed identifiers such as ses_... and turn_....
package id

import "github.com/medivhc/agent-runtime/internal/errs"

// Generator is injectable so tests can produce deterministic IDs.
type Generator interface {
	New(prefix string) (string, error)
}

// Crypto is the production generator backed by crypto/rand.
type Crypto struct{}

// New returns the production ID generator.
func New() Generator { return Crypto{} }

// New returns a new prefixed identifier.
func (Crypto) New(prefix string) (string, error) {
	return "", errs.ErrNotImplemented
}
