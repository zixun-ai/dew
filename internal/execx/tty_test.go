package execx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests need a real terminal. script(1) runs the test binary on a fresh pty, so
// the helper below plays dew: a process in the terminal's foreground group whose stdin
// is that terminal.
const ttyHelperEnv = "DEW_EXECX_TTY_HELPER"

func TestTTYHelper(t *testing.T) {
	switch os.Getenv(ttyHelperEnv) {
	case "":
		t.Skip("helper process for the pty tests")
	case "read":
		// sudo reads its password from /dev/tty, not from stdin.
		_, err := Run(context.Background(), Options{Stdin: os.Stdin, Stdout: os.Stdout, Timeout: 5 * time.Second},
			"sh", "-c", `read x </dev/tty; echo "got:$x"`)
		fmt.Printf("child-err:%v\n", err)
		// dew must own the terminal again: reading it from the background would stop us.
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		fmt.Printf("dew-read:%s\n", strings.TrimSpace(line))
	case "interrupt":
		var out bytes.Buffer
		_, err := Run(context.Background(), Options{Stdin: os.Stdin, Stdout: &out, Timeout: 20 * time.Second},
			// The background sleep ignores SIGINT, as async jobs of a non-interactive shell do.
			"sh", "-c", `sleep 30 & echo "bg:$!"; exec sleep 30`)
		fmt.Printf("%s\ninterrupted:%v err:%v\n", strings.TrimSpace(out.String()), errors.Is(err, ErrInterrupted), err)
	}
	os.Exit(0)
}

// runOnPTY runs the helper scenario under script(1), feeding input to the terminal.
func runOnPTY(t *testing.T, scenario string, input io.Reader) string {
	t.Helper()
	if _, ok := LookPath("script"); !ok {
		t.Skip("script(1) not available")
	}
	res, err := Run(context.Background(), Options{
		Env:     []string{ttyHelperEnv + "=" + scenario},
		Stdin:   input,
		Timeout: 30 * time.Second,
	}, "script", "-q", "/dev/null", os.Args[0], "-test.run=^TestTTYHelper$")
	if err != nil {
		t.Fatalf("script: %v\n%s", err, res.Stdout)
	}
	return strings.ReplaceAll(string(res.Stdout), "\r", "")
}

func TestRunGivesTheTerminalToInteractiveCommands(t *testing.T) {
	out := runOnPTY(t, "read", &delayedInput{delay: 1500 * time.Millisecond, data: []byte("hunter2\nagain\n")})
	for _, want := range []string{"got:hunter2", "child-err:<nil>", "dew-read:again"} {
		if !strings.Contains(out, want) {
			t.Fatalf("pty output lacks %q:\n%s", want, out)
		}
	}
}

// delayedInput writes nothing until after delay, then data, like a user pressing a key.
type delayedInput struct {
	delay time.Duration
	data  []byte
	sent  bool
}

func (d *delayedInput) Read(p []byte) (int, error) {
	if d.sent {
		time.Sleep(2 * time.Second) // keep the terminal open while the helper finishes
		return 0, io.EOF
	}
	time.Sleep(d.delay)
	d.sent = true
	return copy(p, d.data), nil
}

func TestCtrlCInInteractiveCommandIsReportedAndLeavesNoOrphans(t *testing.T) {
	out := runOnPTY(t, "interrupt", &delayedInput{delay: 1500 * time.Millisecond, data: []byte{0x03}})
	if !strings.Contains(out, "interrupted:true") {
		t.Fatalf("Ctrl-C was not reported as ErrInterrupted:\n%s", out)
	}
	i := strings.Index(out, "bg:")
	if i < 0 {
		t.Fatalf("no background pid in output:\n%s", out)
	}
	pid, err := strconv.Atoi(strings.Fields(out[i+3:])[0])
	if err != nil {
		t.Fatalf("parse pid: %v\n%s", err, out)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("background job %d survived Ctrl-C", pid)
	}
}
