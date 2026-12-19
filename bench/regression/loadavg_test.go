package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseLoadAvg(t *testing.T) {
	got, ok := parseLoadAvg([]byte("4.30 2.54 2.54 9/5236 3655348\n"))
	if !ok {
		t.Fatal("parseLoadAvg rejected a valid /proc/loadavg line")
	}
	want := [3]float64{4.30, 2.54, 2.54}
	if got != want {
		t.Fatalf("parseLoadAvg = %v, want %v", got, want)
	}

	for _, bad := range []string{"", "1.0", "1.0 2.0", "1.0 nope 3.0\n", "\n1 2 3"} {
		if _, ok := parseLoadAvg([]byte(bad)); ok {
			t.Errorf("parseLoadAvg(%q) succeeded, want failure", bad)
		}
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "loadavg")
	if err := os.WriteFile(path, []byte("0.75 0.50 0.25 1/100 1234\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok = readLoadAvg(path)
	if !ok || got != [3]float64{0.75, 0.50, 0.25} {
		t.Fatalf("readLoadAvg = %v, %v; want [0.75 0.50 0.25], true", got, ok)
	}
	if _, ok := readLoadAvg(filepath.Join(dir, "missing")); ok {
		t.Fatal("readLoadAvg on missing file succeeded, want false")
	}
}
