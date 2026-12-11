package tools

import (
	"strings"
	"testing"
)

func TestBasicRedactor(t *testing.T) {
	secrets := []string{
		"sk-abcdef123456",
		"ghp_abcdef123456",
		"AKIA1234567890ABCDEF",
		"Bearer abcdefghijklmnop",
		"password=hunter2",
		"token=abc123",
	}
	for _, secret := range secrets {
		out := string(BasicRedactor{}.Redact([]byte("prefix " + secret + " suffix")))
		if strings.Contains(out, secret) {
			t.Fatalf("redactor leaked %q: %q", secret, out)
		}
		if !strings.Contains(out, "redacted") {
			t.Fatalf("redactor did not mark %q: %q", secret, out)
		}
		if !strings.HasPrefix(out, "prefix ") || !strings.HasSuffix(out, " suffix") {
			t.Fatalf("redactor damaged surrounding text: %q", out)
		}
	}

	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----"
	out := string(BasicRedactor{}.Redact([]byte(pem)))
	if strings.Contains(out, "MIIE") || !strings.Contains(out, "[redacted-private-key]") {
		t.Fatalf("pem redaction = %q", out)
	}
}

func TestBasicRedactorLeavesPlainText(t *testing.T) {
	in := "just some ordinary text with numbers 12345"
	out := string(BasicRedactor{}.Redact([]byte(in)))
	if out != in {
		t.Fatalf("plain text changed: %q", out)
	}
}
