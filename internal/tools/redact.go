package tools

import "regexp"

// Redactor removes secret-shaped substrings before a tool result is returned
// to the model or persisted. W-14 replaces this with the full audit redactor;
// the interface is identical.
type Redactor interface {
	Redact(in []byte) []byte
}

// BasicRedactor is a conservative default covering the shapes listed in
// DESIGN §7.6. It is not a security boundary.
type BasicRedactor struct{}

var (
	privateKeyPattern = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	bearerPattern     = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	skPattern         = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{6,}`)
	githubPattern     = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{6,}`)
	awsPattern        = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	assignPattern     = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key)\s*=\s*[^\s&"',;]+`)
)

// Redact replaces recognized secret shapes with a fixed marker.
func (BasicRedactor) Redact(in []byte) []byte {
	if len(in) == 0 {
		return in
	}
	s := string(in)
	s = privateKeyPattern.ReplaceAllString(s, "[redacted-private-key]")
	s = bearerPattern.ReplaceAllString(s, "Bearer [redacted]")
	s = skPattern.ReplaceAllString(s, "[redacted]")
	s = githubPattern.ReplaceAllString(s, "[redacted]")
	s = awsPattern.ReplaceAllString(s, "[redacted]")
	s = assignPattern.ReplaceAllString(s, "${1}=[redacted]")
	return []byte(s)
}
