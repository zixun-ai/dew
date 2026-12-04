package cli

import (
	"context"
	"fmt"
	"io"
	"os"
)

const Version = "0.1.0-dev"

// Run dispatches CLI subcommands and returns a POSIX exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	switch args[0] {
	case "check":
		return runCheck(ctx, args[1:], "", stdout, stderr)
	case "up", "upgrade":
		return runUp(ctx, args[1:], "", os.Stdin, stdout, stderr)
	case "pin":
		return runPin(args[1:], "", stdout, stderr)
	case "unpin":
		return runUnpin(args[1:], "", stdout, stderr)
	case "doctor":
		return runDoctor(ctx, "", stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	case "-v", "--version", "version":
		fmt.Fprintf(stdout, "dew %s\n", Version)
		return 0
	default:
		fmt.Fprintf(stderr, "dew: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `dew — local-first, zero-telemetry macOS software update manager

Usage:
  dew check [--json] [--include-prerelease] [--no-cache]
  dew up [names...] [--all] [--dry-run] [--yes]
  dew pin <name>
  dew unpin <name>
  dew doctor
  dew version
`)
}

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
