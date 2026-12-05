package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Duration time.Duration
}

// pipeWaitDelay bounds how long Run waits for stdout/stderr to close after the
// child exits or is killed. A descendant that called setsid() escapes the
// process-group kill but can still hold the pipes open; without this bound such
// a daemon would block Run past its timeout for as long as it lives.
const pipeWaitDelay = time.Second

type Options struct {
	Env     []string
	Dir     string
	Timeout time.Duration
	// Stdin is nil (/dev/null) for read-only checks. Upgrades pass os.Stdin: when it is
	// the terminal, the command runs as the terminal's foreground process group so sudo
	// can prompt for a password (see tty.go).
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// ErrNoTimeout is returned when Options.Timeout is not set: every external command needs a bound.
var ErrNoTimeout = errors.New("execx: Options.Timeout must be > 0")

// Run executes name inside its own process group (Setpgid: true) and kills -pgid on cancel/timeout.
func Run(ctx context.Context, opts Options, name string, args ...string) (Result, error) {
	if opts.Timeout <= 0 {
		return Result{ExitCode: -1}, fmt.Errorf("run %s: %w", name, ErrNoTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Result{ExitCode: -1}, fmt.Errorf("command %s canceled: %w", name, err)
	}

	start := time.Now()
	cmd := exec.Command(name, args...)
	cmd.Dir = opts.Dir
	if len(opts.Env) > 0 {
		cmd.Env = append(os.Environ(), opts.Env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = pipeWaitDelay
	cmd.Stdin = opts.Stdin
	ttyFd := foregroundTTY(opts.Stdin)
	if ttyFd >= 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Foreground: true, Ctty: ttyFd}
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf
	if opts.Stdout != nil {
		cmd.Stdout = opts.Stdout
	}
	if opts.Stderr != nil {
		cmd.Stderr = opts.Stderr
	}

	if err := cmd.Start(); err != nil {
		if ttyFd >= 0 {
			reclaimTerminal(ttyFd)
		}
		return Result{Duration: time.Since(start)}, fmt.Errorf("start %s: %w", name, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		killProcessGroup(cmd)
		waitErr = <-done
		if ctx.Err() != nil {
			waitErr = fmt.Errorf("command %s canceled: %w", name, ctx.Err())
		}
	}

	if ttyFd >= 0 {
		reclaimTerminal(ttyFd)
		if waitErr != nil && ctx.Err() == nil && interruptedFromTerminal(cmd.ProcessState) {
			// Background jobs in the group may have ignored the SIGINT.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			waitErr = fmt.Errorf("command %s: %w", name, ErrInterrupted)
		}
	}

	// The command itself exited cleanly; only a lingering descendant kept the
	// pipes open, so what was captured is the command's complete output.
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil
	}

	res := Result{Stdout: stdoutBuf.Bytes(), Stderr: stderrBuf.Bytes(), Duration: time.Since(start)}
	if waitErr != nil {
		var exitErr *exec.ExitError
		res.ExitCode = -1
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		}
		return res, waitErr
	}
	return res, nil
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if pgid, err := syscall.Getpgid(cmd.Process.Pid); err == nil && pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

func LookPath(name string) (string, bool) {
	p, err := exec.LookPath(name)
	return p, err == nil
}
