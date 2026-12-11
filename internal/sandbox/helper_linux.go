//go:build linux

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func runHelper(specFD, errFD int) error {
	spec, err := readHelperSpec(specFD)
	if err != nil {
		return err
	}
	if err := validateHelperSpec(spec); err != nil {
		return err
	}
	if err := applyLimits(spec.Limits); err != nil {
		return err
	}
	// no_new_privs makes setuid/setgid binaries unable to gain privileges and
	// is a prerequisite for landlock_restrict_self.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", err)
	}
	if spec.Landlock == "auto" || spec.Landlock == "require" {
		if err := applyLandlock(spec.WorkspaceRoot, spec.Argv[0]); err != nil {
			if spec.Landlock == "require" {
				return fmt.Errorf("landlock: %w", err)
			}
			// auto: keep running without landlock, but still behind the
			// allowlist, process group and rlimits.
		}
	}
	if err := os.Chdir(spec.Dir); err != nil {
		return fmt.Errorf("chdir %s: %w", spec.Dir, err)
	}
	syscall.Umask(0o077)
	unix.CloseOnExec(errFD)
	if err := syscall.Exec(spec.Argv[0], spec.Argv, spec.Env); err != nil {
		return fmt.Errorf("exec %s: %w", spec.Argv[0], err)
	}
	return nil
}

func applyLimits(l Limits) error {
	type limit struct {
		resource int
		value    uint64
		name     string
	}
	limits := []limit{
		{unix.RLIMIT_CPU, uint64(l.CPUSeconds), "cpu"},
		{unix.RLIMIT_AS, uint64(l.MemoryBytes), "memory"},
		{unix.RLIMIT_NPROC, uint64(l.MaxProcesses), "processes"},
		{unix.RLIMIT_NOFILE, l.MaxOpenFiles, "open files"},
		{unix.RLIMIT_FSIZE, uint64(l.MaxFileBytes), "file size"},
	}
	for _, lim := range limits {
		if lim.value == 0 {
			continue
		}
		rlim := &unix.Rlimit{Cur: lim.value, Max: lim.value}
		if err := unix.Setrlimit(lim.resource, rlim); err != nil {
			return fmt.Errorf("setrlimit(%s): %w", lim.name, err)
		}
	}
	// Never write core dumps from sandboxed commands.
	_ = unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0})
	return nil
}

// applyLandlock installs a best-effort filesystem ruleset: the session
// workspace is writable, system paths are read/execute only, and common
// devices stay usable.
func applyLandlock(workspace, execPath string) error {
	abi, err := landlockABI()
	if err != nil {
		return err
	}
	if abi < 1 {
		return fmt.Errorf("landlock ABI unavailable")
	}

	handled := uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE |
		unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		handled |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		handled |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}

	attr := unix.LandlockRulesetAttr{Access_fs: handled}
	attrSize := unsafe.Sizeof(attr.Access_fs)
	if abi >= 4 {
		attrSize = unsafe.Sizeof(attr)
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)), attrSize, 0)
	if errno != 0 {
		return fmt.Errorf("create ruleset: %w", errno)
	}
	defer unix.Close(int(fd))

	readOnly := uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR)
	for _, dir := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/proc", "/sys"} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		if err := addLandlockPath(int(fd), dir, readOnly); err != nil {
			return err
		}
	}
	// The executable may live outside the system directories above.
	if dir := filepath.Dir(execPath); dir != "" {
		if err := addLandlockPath(int(fd), dir, readOnly); err != nil {
			return err
		}
	}
	if err := addLandlockPath(int(fd), workspace, handled); err != nil {
		return err
	}
	readWrite := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE)
	if abi >= 3 {
		readWrite |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	for _, dev := range []string{"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty"} {
		if _, err := os.Stat(dev); err != nil {
			continue
		}
		if err := addLandlockPath(int(fd), dev, readWrite); err != nil {
			return err
		}
	}

	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return fmt.Errorf("restrict self: %w", errno)
	}
	return nil
}

func addLandlockPath(rulesetFD int, path string, access uint64) error {
	pfd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open %s for landlock: %w", path, err)
	}
	defer unix.Close(pfd)
	rule := unix.LandlockPathBeneathAttr{
		Allowed_access: access,
		Parent_fd:      int32(pfd),
	}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(rulesetFD),
		unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("add landlock rule for %s: %w", path, errno)
	}
	return nil
}

func landlockABI() (int, error) {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0,
		unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, errno
	}
	return int(v), nil
}
