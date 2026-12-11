package id

import (
	"strings"
	"testing"
)

func TestCryptoNew(t *testing.T) {
	gen := New()
	seen := make(map[string]bool)
	for i := 0; i < 1000; i++ {
		got, err := gen.New("ses_")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if !strings.HasPrefix(got, "ses_") {
			t.Fatalf("New = %q, want ses_ prefix", got)
		}
		if len(got) != len("ses_")+32 {
			t.Fatalf("New = %q, want 32 hex chars after prefix", got)
		}
		if seen[got] {
			t.Fatalf("duplicate id %q", got)
		}
		seen[got] = true
	}
}

func TestCryptoNewNormalizesPrefix(t *testing.T) {
	gen := New()
	for _, prefix := range []string{"ses", "ses_", "turn-", ""} {
		got, err := gen.New(prefix)
		if err != nil {
			t.Fatalf("New(%q): %v", prefix, err)
		}
		if prefix == "" {
			if len(got) != 32 {
				t.Fatalf("New(%q) = %q, want bare 32 hex chars", prefix, got)
			}
			continue
		}
		want := prefix
		if !strings.HasSuffix(want, "_") && !strings.HasSuffix(want, "-") {
			want += "_"
		}
		if !strings.HasPrefix(got, want) {
			t.Fatalf("New(%q) = %q, want prefix %q", prefix, got, want)
		}
	}
}

func TestCryptoNewRejectsInvalidPrefix(t *testing.T) {
	if _, err := New().New("bad prefix!"); err == nil {
		t.Fatal("expected error for invalid prefix")
	}
}
