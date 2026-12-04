package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"dew/internal/model"
	"dew/internal/provider"
)

func runUp(ctx context.Context, args []string, configPath string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: dew up [names...] [flags]

Preview an upgrade plan, confirm, and run safe upgrades. Auto-upgrades only
managed packages (brew, mas, npm global). Standalone /Applications/*.app
bundles are never overwritten; dew opens their official download/release URL.

Flags:
  --all                 Select all outdated, non-pinned items
  --dry-run             Print the upgrade plan without making any changes
  --yes                 Skip the interactive confirmation prompt
  --include-prerelease  Include beta/rc/preview versions when scanning
  --no-cache            Bypass local caches (HTTP feeds, mas outdated)

Examples:
  dew up codexbar opencode --dry-run
  dew up --all --dry-run
  dew up btop --yes
`)
	}

	all := fs.Bool("all", false, "upgrade all outdated items")
	dryRun := fs.Bool("dry-run", false, "preview upgrade plan without executing")
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	includePre := fs.Bool("include-prerelease", false, "include prerelease versions when scanning")
	noCache := fs.Bool("no-cache", false, "bypass local HTTP and mas caches")

	if err := fs.Parse(reorderFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	targets := fs.Args()
	if !*all && len(targets) == 0 {
		fmt.Fprintln(stderr, "Usage: dew up [names...] [--all] [--dry-run] [--yes]")
		fmt.Fprintln(stderr, "Specify one or more software names, or pass --all.")
		return 2
	}

	eng, warn := newEngineWithConfig(configPath)
	if warn != "" {
		fmt.Fprintf(stderr, "warn: %s\n", warn)
	}

	report := eng.Check(ctx, *includePre, *noCache)
	if interrupted(ctx, stderr, "up") {
		return exitInterrupted
	}
	selected, skippedPinned, missing := selectUpgradeItems(report.Items, targets, *all)

	for _, m := range missing {
		fmt.Fprintf(stderr, "warn: %q not found or already up to date\n", m)
	}
	for _, p := range skippedPinned {
		fmt.Fprintf(stderr, "skip: %s is pinned (run 'dew unpin %s' to unpin)\n", p.Name, p.Name)
	}

	if len(selected) == 0 {
		if len(missing) > 0 && len(skippedPinned) == 0 {
			return 1
		}
		fmt.Fprintln(stdout, "Nothing to upgrade.")
		return 0
	}

	return executeUpgradePlan(ctx, eng, selected, *dryRun, *yes, stdin, stdout, stderr)
}

func executeUpgradePlan(
	ctx context.Context,
	eng *provider.Engine,
	selected []model.Item,
	dryRun, yes bool,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	c := ansi{enabled: isTTY(stdout)}
	printUpgradePlan(stdout, selected, c)

	if dryRun {
		fmt.Fprintf(stdout, "\n%s\n", c.dim("Dry run complete — no changes were made."))
		return 0
	}

	if !yes {
		if stdin == nil {
			stdin = os.Stdin
		}
		fmt.Fprintf(stdout, "\nProceed with %d action(s)? [y/N]: ", len(selected))
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && len(line) == 0 {
			fmt.Fprintln(stdout, "Aborted.")
			return 1
		}
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(stdout, "Aborted.")
			return 0
		}
	}

	failures := 0
	for i, it := range selected {
		if ctx.Err() != nil {
			fmt.Fprintf(stderr, "\ndew up: interrupted; %d of %d action(s) not started\n", len(selected)-i, len(selected))
			return exitInterrupted
		}
		prov := eng.FindProvider(it.Source)
		if prov == nil {
			fmt.Fprintf(stderr, "error: no provider registered for %s (%s)\n", it.Name, it.Source)
			failures++
			continue
		}
		fmt.Fprintf(stdout, "\n%s %s (%s → %s)...\n", c.bold("==>"), it.Name, it.CurrentVersion, it.LatestVersion)
		action, err := prov.Upgrade(ctx, it, false)
		if err != nil {
			fmt.Fprintf(stderr, "  %s %v\n", c.red("failed:"), err)
			failures++
			continue
		}
		if action.Message != "" {
			fmt.Fprintf(stdout, "  %s %s\n", c.green("ok:"), action.Message)
		}
	}

	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "\ndew up: interrupted")
		return exitInterrupted
	}
	if failures > 0 {
		fmt.Fprintf(stderr, "\nCompleted with %d failure(s).\n", failures)
		return 1
	}
	fmt.Fprintf(stdout, "\n%s\n", c.green(fmt.Sprintf("Completed %d action(s).", len(selected))))
	return 0
}

func printUpgradePlan(w io.Writer, items []model.Item, c ansi) {
	fmt.Fprintf(w, "%s\n", c.bold("Upgrade Plan"))

	rows := make([][]string, 0, len(items))
	hasManual := false
	for _, it := range items {
		modeStr := c.green("auto")
		if it.UpgradeMode == model.UpgradeManual {
			modeStr = c.yellow("manual")
			hasManual = true
		}
		rows = append(rows, []string{it.Name, string(it.Source), formatVersionTransition(it, c), modeStr, describePlannedAction(it)})
	}
	writeTable(w, "  ", []string{"NAME", "SOURCE", "VERSION", "MODE", "ACTION"}, rows, c)

	if hasManual {
		note := "Safety note: v0.1 never overwrites /Applications/*.app; " +
			"manual items only open official download/release links or print upgrade commands."
		fmt.Fprintf(w, "\n%s\n", c.dim(note))
	}
}

func describePlannedAction(it model.Item) string {
	switch it.Source {
	case model.SourceBrewCask:
		return "brew upgrade --cask " + cmp.Or(it.PackageID, it.Name)
	case model.SourceBrewFormula:
		return "brew upgrade " + cmp.Or(it.PackageID, it.Name)
	case model.SourceMAS:
		return "mas upgrade " + it.PackageID
	case model.SourceSparkle:
		if u := cmp.Or(it.DownloadURL, it.ReleaseURL); u != "" {
			return "open " + u
		}
		return "update inside app"
	case model.SourceRegistry:
		if it.UpgradeMode == model.UpgradeAuto && it.PackageID != "" {
			return "npm install -g " + it.PackageID + "@latest"
		}
		if it.UpgradeHint != "" {
			return "hint: " + it.UpgradeHint
		}
		if it.ReleaseURL != "" {
			return "open " + it.ReleaseURL
		}
	}
	return "manual"
}

func selectUpgradeItems(items []model.Item, targets []string, all bool) (selected, skippedPinned []model.Item, missing []string) {
	if all {
		for _, it := range items {
			if it.Status == model.StatusOutdated {
				selected = append(selected, it)
			}
		}
		return selected, nil, nil
	}

	seen := make(map[string]bool)
	for _, raw := range targets {
		q := strings.TrimSpace(raw)
		if q == "" {
			continue
		}
		matched := false
		for _, it := range items {
			if !matchesQuery(it, q) {
				continue
			}
			if it.Status == model.StatusPinned {
				if !seen[it.ID] {
					seen[it.ID] = true
					skippedPinned = append(skippedPinned, it)
				}
				matched = true
			} else if it.Status == model.StatusOutdated {
				if !seen[it.ID] {
					seen[it.ID] = true
					selected = append(selected, it)
				}
				matched = true
			}
		}
		if !matched {
			missing = append(missing, raw)
		}
	}
	return selected, skippedPinned, missing
}

func matchesQuery(it model.Item, q string) bool {
	return strings.EqualFold(it.ID, q) || strings.EqualFold(it.Name, q) ||
		strings.EqualFold(it.PackageID, q) || strings.EqualFold(it.BundleID, q)
}

// Move flags before positional args so `dew up codex --dry-run` works with stdlib flag.
func reorderFlags(args []string) []string {
	var flags, pos []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}
