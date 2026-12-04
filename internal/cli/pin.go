package cli

import (
	"cmp"
	"fmt"
	"io"
	"strings"

	"dew/internal/config"
)

func runPin(args []string, configPath string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stderr, `Usage: dew pin [name]

Freeze a software entry in ~/.config/dew/config.toml so 'dew up' skips it.
Matches by display name, package ID, bundle ID, or item ID (case-insensitive).
When invoked with no arguments, prints all currently pinned entries.

Examples:
  dew pin
  dew pin CodexBar
`)
		return 0
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "dew pin: %v\n", err)
		return 1
	}

	if len(args) == 0 {
		if len(cfg.Pinned) == 0 {
			fmt.Fprintln(stdout, "No pinned software.")
			return 0
		}
		fmt.Fprintf(stdout, "Pinned (%d):\n", len(cfg.Pinned))
		for _, p := range cfg.Pinned {
			fmt.Fprintf(stdout, "  %s\n", p)
		}
		return 0
	}

	name := strings.TrimSpace(strings.Join(args, " "))
	if name == "" {
		fmt.Fprintln(stderr, "Usage: dew pin <name>")
		return 2
	}
	if !cfg.Pin(name) {
		fmt.Fprintf(stdout, "%q is already pinned.\n", name)
		return 0
	}
	if err := config.Save(configPath, cfg); err != nil {
		fmt.Fprintf(stderr, "dew pin: save config: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Pinned %q (%s)\n", name, cmp.Or(configPath, config.DefaultPath()))
	return 0
}

func runUnpin(args []string, configPath string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stderr, `Usage: dew unpin <name>

Remove a pinned software entry from ~/.config/dew/config.toml.

Example:
  dew unpin CodexBar
`)
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: dew unpin <name>")
		return 2
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "dew unpin: %v\n", err)
		return 1
	}

	name := strings.TrimSpace(strings.Join(args, " "))
	if !cfg.Unpin(name) {
		fmt.Fprintf(stderr, "dew unpin: %q is not pinned\n", name)
		return 1
	}
	if err := config.Save(configPath, cfg); err != nil {
		fmt.Fprintf(stderr, "dew unpin: save config: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Unpinned %q (%s)\n", name, cmp.Or(configPath, config.DefaultPath()))
	return 0
}
