package execx

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestRunSuccess(t *testing.T) {
	res, err := Run(context.Background(), Options{Timeout: 5 * time.Second}, "echo", "hello dew")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := strings.TrimSpace(string(res.Stdout)); got != "hello dew" {
		t.Fatalf("stdout = %q, want %q", got, "hello dew")
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", res.ExitCode)
	}
}

func TestRunRequiresTimeout(t *testing.T) {
	_, err := Run(context.Background(), Options{}, "echo", "never runs")
	if !errors.Is(err, ErrNoTimeout) {
		t.Fatalf("Run without a timeout: err = %v, want ErrNoTimeout", err)
	}
}

func TestRunTimeoutKillsProcessGroup(t *testing.T) {
	// Spawn a shell that spawns a background sleep child and prints child PID.
	// When the timeout triggers, both the shell and its child must be terminated.
	res, err := Run(context.Background(), Options{Timeout: 250 * time.Millisecond},
		"sh", "-c", "sleep 30 & echo $!; wait",
	)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	pidStr := strings.TrimSpace(string(res.Stdout))
	if pidStr == "" {
		t.Fatal("expected child pid on stdout")
	}
	childPID, parseErr := strconv.Atoi(pidStr)
	if parseErr != nil {
		t.Fatalf("parse child pid %q: %v", pidStr, parseErr)
	}
	// Give OS a brief moment to reap the killed process.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(childPID, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(childPID, 0); err == nil {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("orphan child process %d survived timeout", childPID)
	}
}

func TestRunPreCanceledContextDoesNotSpawn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	marker := t.TempDir() + "/should-not-exist"
	_, err := Run(ctx, Options{Timeout: 2 * time.Second}, "touch", marker)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	// If touch ran despite canceled context, stat would succeed.
	if statErr := syscall.Stat(marker, &syscall.Stat_t{}); statErr == nil {
		t.Fatal("subprocess was spawned despite pre-canceled context")
	}
}

func TestRunCancelKillsNestedGrandchildProcessGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Cancel only once the grandchild PID is printed: a fixed delay raced slow CI runners,
	// where the nested shells had not started yet.
	out := &lineSignal{line: make(chan struct{})}
	go func() {
		select {
		case <-out.line:
		case <-time.After(5 * time.Second):
		}
		cancel()
	}()
	_, err := Run(ctx, Options{Timeout: 10 * time.Second, Stdout: out},
		"sh", "-c", `sh -c 'sleep 30 & echo $!; wait'`,
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	pidStr := strings.TrimSpace(out.String())
	if pidStr == "" {
		t.Fatal("expected grandchild pid on stdout")
	}
	pid, parseErr := strconv.Atoi(pidStr)
	if parseErr != nil {
		t.Fatalf("parse grandchild pid %q: %v", pidStr, parseErr)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild process %d survived context cancellation", pid)
	}
}

// lineSignal records written output and closes line after the first newline.
type lineSignal struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	line chan struct{}
	once sync.Once
}

func (w *lineSignal) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if bytes.IndexByte(w.buf.Bytes(), '\n') >= 0 {
		w.once.Do(func() { close(w.line) })
	}
	return n, err
}

func (w *lineSignal) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// escapedDaemon forks a child that calls setsid() (leaving the process group
// Run kills), prints its PID and keeps the inherited stdout open for 8 seconds.
const escapedDaemon = `$| = 1; if (fork) { exit 0 } POSIX::setsid(); print "$$\n"; sleep 8`

func killDaemon(t *testing.T, stdout []byte) {
	t.Helper()
	if pid, err := strconv.Atoi(strings.TrimSpace(string(stdout))); err == nil && pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func TestRunTimeoutNotBlockedByEscapedDaemon(t *testing.T) {
	if _, ok := LookPath("perl"); !ok {
		t.Skip("perl not available")
	}
	start := time.Now()
	res, err := Run(context.Background(), Options{Timeout: time.Second},
		"sh", "-c", `perl -MPOSIX -e '`+escapedDaemon+`'; sleep 30`,
	)
	elapsed := time.Since(start)
	killDaemon(t, res.Stdout)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("Run returned after %v; an escaped daemon holding stdout must not outlast the 1s timeout", elapsed)
	}
}

func TestRunReturnsWhenOnlyEscapedDaemonHoldsPipe(t *testing.T) {
	if _, ok := LookPath("perl"); !ok {
		t.Skip("perl not available")
	}
	start := time.Now()
	res, err := Run(context.Background(), Options{Timeout: 30 * time.Second},
		"perl", "-MPOSIX", "-e", escapedDaemon,
	)
	elapsed := time.Since(start)
	killDaemon(t, res.Stdout)

	if err != nil {
		t.Fatalf("command exited 0, so Run should succeed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", res.ExitCode)
	}
	if strings.TrimSpace(string(res.Stdout)) == "" {
		t.Fatal("expected the daemon's output written before the pipe was closed")
	}
	if elapsed > 4*time.Second {
		t.Fatalf("Run returned after %v; it waited on the escaped daemon", elapsed)
	}
}
