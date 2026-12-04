package execx

import (
	"context"
	"errors"
	"strconv"
	"strings"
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

	// Spawn a nested subshell that spawns a background sleep grandchild and prints its PID.
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	res, err := Run(ctx, Options{Timeout: 5 * time.Second},
		"sh", "-c", `sh -c 'sleep 30 & echo $!; wait'`,
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	pidStr := strings.TrimSpace(string(res.Stdout))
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
