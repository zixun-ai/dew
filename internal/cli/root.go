package cli

import (
	"context"
	"fmt"
	"io"
	"os"
)

// Version is overridden at release time with -ldflags "-X dew/internal/cli.Version=<tag>".
var Version = "0.1.0-dev"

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
		return runDoctor(ctx, args[1:], "", stdout, stderr)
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
	fmt.Fprint(w, `dew — local-first, zero-telemetry macOS update checker and manager

Usage:
  dew <command> [flags]

Commands:
  check    Scan installed macOS apps and CLI tools for updates (read-only)
  up       Preview and run upgrades for managed packages or open release links
  pin      Freeze software so 'dew up' skips it (list pins when called with no name)
  unpin    Remove a software entry from the pinned list
  doctor   Inspect local tools, GitHub rate limit, and /Applications coverage
  version  Print dew version

Run 'dew <command> --help' for command-specific flags and examples.
`)
}

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}
