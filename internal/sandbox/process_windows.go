//go:build windows

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows replaces the Linux rlimit/Landlock stack with:
//
//   - a Job Object for process-tree containment plus memory, CPU and active
//     process limits;
//   - a restricted primary token (CreateRestrictedToken with
//     DISABLE_MAX_PRIVILEGE) so the child runs with all privileges disabled.
//
// MaxOpenFiles and MaxFileBytes have no Job Object equivalent; they are
// reported as unavailable by Capabilities and must be enforced by the outer
// deployment (or by keeping the allowlist narrow).
type windowsProcessTree struct {
	job   windows.Handle
	token syscall.Token
	cmd   *exec.Cmd
}

const disableMaxPrivilege = 0x00000001

var (
	modadvapi32               = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = modadvapi32.NewProc("CreateRestrictedToken")
)

func newProcessTree(limits Limits) (processTree, error) {
	job, err := newJobObject(limits)
	if err != nil {
		return nil, err
	}
	token, err := newRestrictedToken()
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	return &windowsProcessTree{job: job, token: token}, nil
}

func newJobObject(l Limits) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	flags := uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE |
		windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION)
	if l.MemoryBytes > 0 {
		info.ProcessMemoryLimit = uintptr(l.MemoryBytes)
		flags |= windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	}
	if l.MaxProcesses > 0 {
		info.BasicLimitInformation.ActiveProcessLimit = uint32(l.MaxProcesses)
		flags |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	}
	if l.CPUSeconds > 0 {
		// PerJobUserTimeLimit is expressed in 100ns units.
		info.BasicLimitInformation.PerJobUserTimeLimit = l.CPUSeconds * 10_000_000
		flags |= windows.JOB_OBJECT_LIMIT_JOB_TIME
	}
	info.BasicLimitInformation.LimitFlags = flags
	if _, err := windows.SetInformationJobObject(job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("configure job object: %w", err)
	}
	return job, nil
}

// newRestrictedToken strips every privilege from the current primary token.
// The child keeps the caller's user identity, so it can still access the
// workspace, but cannot use administrator privileges.
func newRestrictedToken() (syscall.Token, error) {
	proc, err := windows.GetCurrentProcess()
	if err != nil {
		return 0, fmt.Errorf("get current process: %w", err)
	}
	var base windows.Token
	access := uint32(windows.TOKEN_DUPLICATE | windows.TOKEN_QUERY |
		windows.TOKEN_ASSIGN_PRIMARY | windows.TOKEN_ADJUST_DEFAULT |
		windows.TOKEN_ADJUST_SESSIONID)
	if err := windows.OpenProcessToken(proc, access, &base); err != nil {
		return 0, fmt.Errorf("open process token: %w", err)
	}
	defer base.Close()

	var restricted windows.Token
	r1, _, callErr := procCreateRestrictedToken.Call(
		uintptr(base),
		uintptr(disableMaxPrivilege),
		0, 0, // SidsToDisable
		0, 0, // PrivilegesToDelete
		0, 0, // SidsToRestrict
		uintptr(unsafe.Pointer(&restricted)),
	)
	if r1 == 0 {
		if callErr != nil {
			return 0, fmt.Errorf("CreateRestrictedToken: %w", callErr)
		}
		return 0, fmt.Errorf("CreateRestrictedToken failed")
	}
	return syscall.Token(restricted), nil
}

func (t *windowsProcessTree) configure(cmd *exec.Cmd) {
	t.cmd = cmd
	// CREATE_SUSPENDED closes the assignment race: the child cannot spawn
	// anything until attach has put it into the Job Object.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Token:         t.token,
		CreationFlags: windows.CREATE_SUSPENDED,
	}
}

func (t *windowsProcessTree) attach(proc *os.Process) error {
	h, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION,
		false, uint32(proc.Pid))
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(t.job, h); err != nil {
		return fmt.Errorf("assign to job object: %w", err)
	}
	if err := resumeProcess(uint32(proc.Pid)); err != nil {
		return fmt.Errorf("resume process: %w", err)
	}
	return nil
}

// resumeProcess finds the suspended primary thread created by
// CREATE_SUSPENDED and resumes it.
func resumeProcess(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)

	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	resumed := 0
	for err := windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			// The thread may have exited between snapshot and open.
			continue
		}
		_, resumeErr := windows.ResumeThread(th)
		_ = windows.CloseHandle(th)
		if resumeErr != nil {
			return resumeErr
		}
		resumed++
	}
	if resumed == 0 {
		return fmt.Errorf("no thread found for pid %d", pid)
	}
	return nil
}

func (t *windowsProcessTree) stop(grace time.Duration, done <-chan struct{}) {
	// Windows has no SIGTERM; terminate the whole job, then give the parent
	// wait goroutine a bounded amount of time to observe the exit.
	if t.job != 0 {
		_ = windows.TerminateJobObject(t.job, 1)
	}
	// Fallback for the (unexpected) case where job termination is refused.
	if t.cmd != nil && t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
	if grace <= 0 {
		grace = time.Second
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (t *windowsProcessTree) cleanup() {
	if t.job != 0 {
		_ = windows.TerminateJobObject(t.job, 0)
	}
}

func (t *windowsProcessTree) close() {
	if t.job != 0 {
		_ = windows.CloseHandle(t.job)
		t.job = 0
	}
	if t.token != 0 {
		_ = t.token.Close()
		t.token = 0
	}
}

func supportsProcessGroup() bool { return true }
