package auth

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestEnsureCreatesRegularPlatformFile verifies that token creation yields a
// regular file on every platform. POSIX mode 0600 is asserted only where the
// mode bits are meaningful.
func TestEnsureCreatesRegularPlatformFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data dir 空格", "api-token")
	if _, err := Ensure(path); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("token file mode = %v, want regular file", info.Mode())
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("token file perm = %04o, want 0600", perm)
		}
	}
}

// TestValidateFileInfoIgnoresUnixBitsOnWindows documents the platform split:
// Windows ACLs, not POSIX mode bits, protect the token file.
func TestValidateFileInfoIgnoresUnixBitsOnWindows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-token")
	if _, err := Ensure(path); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS == "windows" {
		if err := validateFileInfo(path, info); err != nil {
			t.Fatalf("validateFileInfo on Windows = %v, want nil", err)
		}
	}
}
