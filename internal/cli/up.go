package cli

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"dew/internal/model"
	"dew/internal/provider"
)

func runUp(ctx context.Context, args []string, configPath string, stdin io.Reader, stdout, stderr io.Writer) int {
	reordered := reorderFlags(args)
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(stderr)

	all := fs.Bool("all", false, "upgrade all outdated items")
	dryRun := fs.Bool("dry-run", false, "preview upgrade plan without executing")
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	includePre := fs.Bool("include-prerelease", false, "include prerelease versions when scanning")
	noCache := fs.Bool("no-cache", false, "bypass local HTTP ETag cache")

	if err := fs.Parse(reordered); err != nil {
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
		reader := bufio.NewReader(stdin)
		line, err := reader.ReadString('\n')
		if err != nil && len(line) == 0 {
			fmt.Fprintln(stdout, "Aborted.")
			return 1
		}
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			fmt.Fprintln(stdout, "Aborted.")
			return 0
		}
	}

	failures := 0
	for _, it := range selected {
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
		rows = append(rows, []string{
			it.Name,
			string(it.Source),
			formatVersionTransition(it, c),
			modeStr,
			describePlannedAction(it),
		})
	}
	writeTable(w, "  ", []string{"NAME", "SOURCE", "VERSION", "MODE", "ACTION"}, rows, c)

	if hasManual {
		fmt.Fprintf(w, "\n%s\n",
			c.dim("Safety note: v0.1 never overwrites /Applications/*.app; manual items only open official download/release links or print upgrade commands."))
	}
}

func describePlannedAction(it model.Item) string {
	switch it.Source {
	case model.SourceBrewCask:
		pkg := it.PackageID
		if pkg == "" {
			pkg = it.Name
		}
		return "brew upgrade --cask " + pkg
	case model.SourceBrewFormula:
		pkg := it.PackageID
		if pkg == "" {
			pkg = it.Name
		}
		return "brew upgrade " + pkg
	case model.SourceMAS:
		return "mas upgrade " + it.PackageID
	case model.SourceSparkle:
		if it.DownloadURL != "" {
			return "open " + it.DownloadURL
		}
		if it.ReleaseURL != "" {
			return "open " + it.ReleaseURL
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
		return "manual"
	default:
		return "manual"
	}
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
		q := strings.ToLower(strings.TrimSpace(raw))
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
				continue
			}
			if it.Status != model.StatusOutdated {
				continue
			}
			if !seen[it.ID] {
				seen[it.ID] = true
				selected = append(selected, it)
			}
			matched = true
		}
		if !matched {
			missing = append(missing, raw)
		}
	}
	return selected, skippedPinned, missing
}

func matchesQuery(it model.Item, q string) bool {
	return strings.ToLower(it.ID) == q ||
		strings.ToLower(it.Name) == q ||
		strings.ToLower(it.PackageID) == q ||
		strings.ToLower(it.BundleID) == q
}

// reorderFlags moves boolean/value flags before positional arguments so
// `dew up codex --dry-run` works identically to `dew up --dry-run codex`.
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
