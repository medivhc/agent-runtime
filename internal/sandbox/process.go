package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultProcessTimeout = 30 * time.Second
	defaultProcessGrace   = 2 * time.Second
	defaultOutputLimit    = 1 << 20
)

// processTree is the platform-specific containment boundary for one command.
// Linux/Unix use a process group; Windows uses a Job Object plus a restricted
// token (see process_windows.go).
type processTree interface {
	// configure applies platform attributes to cmd before Start.
	configure(cmd *exec.Cmd)
	// attach finishes containment after Start and before the command runs
	// freely (on Windows it assigns the Job Object and resumes a suspended
	// primary thread).
	attach(proc *os.Process) error
	// stop terminates the process tree on timeout or cancellation.
	stop(grace time.Duration, done <-chan struct{})
	// cleanup kills background children after the leader exits.
	cleanup()
	// close releases platform handles.
	close()
}

// Run executes one command under the process policy.
func (r *ProcessRunner) Run(ctx context.Context, spec Spec) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := r.policy.CheckArgv(spec.Argv); err != nil {
		return Result{}, err
	}
	resolved, err := r.policy.ResolveCommand(spec.Argv[0])
	if err != nil {
		return Result{}, err
	}

	root, err := r.resolveWorkspace(spec)
	if err != nil {
		return Result{}, err
	}
	dir, err := resolveDir(root, spec.Dir)
	if err != nil {
		return Result{}, err
	}
	if r.policy.Landlock == "require" && !landlockAvailable() {
		return Result{}, errors.New("sandbox: landlock is required but unavailable on this host")
	}

	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = r.opts.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = defaultProcessTimeout
	}
	grace := r.opts.GracePeriod
	if grace <= 0 {
		grace = defaultProcessGrace
	}
	maxOutput := spec.Limits.MaxOutputBytes
	if r.opts.MaxOutputBytes > 0 {
		maxOutput = r.opts.MaxOutputBytes
	}
	if maxOutput <= 0 {
		maxOutput = defaultOutputLimit
	}

	env := r.policy.buildEnv(dir, spec.Env)
	argv := append([]string(nil), spec.Argv...)
	argv[0] = resolved

	tree, err := newProcessTree(spec.Limits)
	if err != nil {
		return Result{}, fmt.Errorf("sandbox: prepare process containment: %w", err)
	}
	defer tree.close()

	var (
		cmd       *exec.Cmd
		specRead  *os.File
		specWrite *os.File
		errRead   *os.File
		errWrite  *os.File
	)
	if runtime.GOOS == "linux" && r.opts.HelperPath != "" {
		hs := helperSpec{
			Argv:          argv,
			Dir:           dir,
			Env:           env,
			Limits:        spec.Limits,
			WorkspaceRoot: root,
			Landlock:      r.policy.Landlock,
			Allowed:       r.policy.resolvedAllowlist(),
		}
		payload, err := json.Marshal(hs)
		if err != nil {
			return Result{}, fmt.Errorf("sandbox: encode helper spec: %w", err)
		}
		specRead, specWrite, err = os.Pipe()
		if err != nil {
			return Result{}, fmt.Errorf("sandbox: create spec pipe: %w", err)
		}
		errRead, errWrite, err = os.Pipe()
		if err != nil {
			_ = specRead.Close()
			_ = specWrite.Close()
			return Result{}, fmt.Errorf("sandbox: create error pipe: %w", err)
		}
		go func() {
			_, _ = specWrite.Write(payload)
			_ = specWrite.Close()
		}()
		cmd = exec.Command(r.opts.HelperPath, helperCommand, "--spec-fd=3", "--error-fd=4")
		// The helper reads the spec from fd 3 and reports setup failures on
		// fd 4. Both pipes are CLOEXEC on the target after exec.
		cmd.ExtraFiles = []*os.File{specRead, errWrite}
		cmd.Env = []string{"PATH=" + pathEnvValue()}
	} else {
		cmd = exec.Command(resolved, argv[1:]...)
		cmd.Env = env
	}

	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(spec.Stdin)
	stdout := newCappedBuffer(maxOutput)
	stderr := newCappedBuffer(maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	tree.configure(cmd)

	started := time.Now()
	if err := cmd.Start(); err != nil {
		closeIfSet(specRead)
		closeIfSet(errRead)
		closeIfSet(errWrite)
		return Result{}, fmt.Errorf("sandbox: start %s: %w", argv[0], err)
	}
	if err := tree.attach(cmd.Process); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		closeIfSet(specRead)
		closeIfSet(errRead)
		closeIfSet(errWrite)
		return Result{}, fmt.Errorf("sandbox: contain %s: %w", argv[0], err)
	}
	closeIfSet(specRead)
	closeIfSet(errWrite)

	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var timedOut, killed bool
	select {
	case <-done:
	case <-ctx.Done():
		killed = true
		tree.stop(grace, done)
		<-done
	case <-timer.C:
		timedOut = true
		killed = true
		tree.stop(grace, done)
		<-done
	}
	tree.cleanup()

	helperMessage := readHelperError(errRead)
	if helperMessage != "" {
		return Result{}, fmt.Errorf("sandbox: %s", helperMessage)
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return Result{}, fmt.Errorf("sandbox: wait %s: %w", argv[0], waitErr)
		}
	}

	res := Result{
		ExitCode:  exitCode,
		Stdout:    stdout.Bytes(),
		Stderr:    stderr.Bytes(),
		Truncated: stdout.Truncated() || stderr.Truncated(),
		TimedOut:  timedOut,
		Killed:    killed,
		Duration:  time.Since(started),
	}
	return res, nil
}

func closeIfSet(f *os.File) {
	if f != nil {
		_ = f.Close()
	}
}

func readHelperError(f *os.File) string {
	if f == nil {
		return ""
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 4096))
	return strings.TrimSpace(string(data))
}

func (r *ProcessRunner) resolveWorkspace(spec Spec) (string, error) {
	root := strings.TrimSpace(spec.WorkspaceRoot)
	if root == "" {
		root = strings.TrimSpace(r.policy.WorkspaceRoot)
	}
	p := Policy{WorkspaceRoot: root}
	return p.workspaceRoot()
}

func resolveDir(root, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return root, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("sandbox: resolve dir: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("sandbox: dir unavailable: %w", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("sandbox: stat dir: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("sandbox: dir is not a directory")
	}
	if !withinRoot(root, real) {
		return "", fmt.Errorf("sandbox: dir %q is outside workspace", dir)
	}
	return real, nil
}

type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func newCappedBuffer(limit int64) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remain := b.limit - int64(b.buf.Len())
	if remain <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if int64(len(p)) > remain {
		_, _ = b.buf.Write(p[:remain])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, b.buf.Len())
	copy(out, b.buf.Bytes())
	return out
}

func (b *cappedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}
